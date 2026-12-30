package agentdriver

import (
	"context"
	"encoding/json"
	"strings"
)

type externalHiAgentEvent struct {
	Event    string          `json:"event"`
	TaskID   string          `json:"task_id"`
	ID       string          `json:"id"`
	Answer   string          `json:"answer"`
	Usage    json.RawMessage `json:"usage"`
	Metadata struct {
		Usage json.RawMessage `json:"usage"`
	} `json:"metadata"`
}

// stringInputs 按 HiAgent AppAPI 的公开契约拒绝非字符串值，不把对象静默变成另一种协议。
func (r *httpDriver) stringInputs(ctx context.Context, inputs map[string]any) (map[string]string, error) {
	values := make(map[string]string, len(inputs))
	for key, value := range inputs {
		text, ok := value.(string)
		if !ok {
			return nil, r.badRequest(ctx)
		}
		values[key] = text
	}
	return values, nil
}

// createHiAgentConversation 保留部署声明的 AppAPI 路径；按部署导出的公开契约只在认证头传 AppKey。
func (r *httpDriver) createHiAgentConversation(ctx context.Context, connection *Connection, secret, userID string, inputs map[string]any) (string, error) {
	values, err := r.stringInputs(ctx, inputs)
	if err != nil {
		return "", err
	}
	response, err := r.post(ctx, connection, "create_conversation", secret, map[string]any{"UserID": userID, "Inputs": values})
	if err != nil {
		return "", err
	}
	defer func() { _ = response.Body.Close() }()
	var reply struct {
		Conversation struct {
			ID string `json:"AppConversationID"`
		} `json:"Conversation"`
	}
	if err := r.decodeJSON(ctx, response.Body, &reply); err != nil {
		return "", err
	}
	if strings.TrimSpace(reply.Conversation.ID) == "" {
		return "", r.providerError(ctx)
	}
	return reply.Conversation.ID, nil
}

// chatHiAgent 使用官方 chat_query_v2 流协议，仅将 message 正文交付统一事件出口。
func (r *httpDriver) chatHiAgent(ctx context.Context, request *ChatRequest, secret string, emit func(*Event) error) (*Result, error) {
	payload := map[string]any{"UserID": request.UserID, "AppConversationID": request.ConversationID, "Query": request.Prompt, "ResponseMode": "streaming"}
	response, err := r.post(ctx, request.Connection, "chat_query_v2", secret, payload)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	result := &Result{ConversationID: request.ConversationID}
	var answer strings.Builder
	err = r.consumeSSE(ctx, response.Body, func(event string, body []byte) (bool, error) {
		return r.hiAgentStreamEvent(ctx, result, &answer, event, body, emit)
	})
	result.Text = answer.String()
	return result, err
}

// hiAgentStreamEvent 使用 task_id 作为可取消运行标识；flow 内部 run_id 不得覆盖 TaskID。
func (r *httpDriver) hiAgentStreamEvent(ctx context.Context, result *Result, answer *strings.Builder, event string, body []byte, emit func(*Event) error) (bool, error) {
	var data externalHiAgentEvent
	if externalAgentEnvelopeFailed(body) || json.Unmarshal(body, &data) != nil {
		return false, r.providerError(ctx)
	}
	// AppConversationID 与 runtime ConversationID 是两套标识；后续 Chat 必须继续使用请求中固定的应用会话 ID。
	if data.Event != "" {
		event = data.Event
	}
	// 工具和推理事件可能带内部节点 ID，只有公开消息生命周期可以更新用于取消的消息标识。
	if event == "message_start" || event == "message" || event == "message_end" || event == "message_failed" {
		if data.TaskID != "" {
			result.RunID = data.TaskID
		}
		if data.ID != "" {
			result.MessageID = data.ID
		}
	}
	switch event {
	case "message_start":
		return false, emitEvent(emit, EventTextDelta, result, "", "")
	case "message":
		if answer.Len()+len(data.Answer) > externalAgentTextLimit {
			return false, r.providerError(ctx)
		}
		answer.WriteString(data.Answer)
		return false, emitEvent(emit, EventTextDelta, result, data.Answer, "")
	case "message_end":
		applyVendorUsage(&result.Usage, data.Metadata.Usage, data.Usage)
		result.Text = answer.String()
		return true, emitEvent(emit, EventFinal, result, result.Text, "")
	case "message_failed", "agent_error":
		err := r.providerError(ctx)
		if emitErr := emitEvent(emit, EventFailed, result, "", ErrUpstream.Error()); emitErr != nil {
			return true, emitErr
		}
		return true, err
	}
	return false, nil
}

// cancelHiAgent 按实际公开契约优先使用 MessageID，TaskID 仅作为兼容后备，禁止同时传入两者。
func (r *httpDriver) cancelHiAgent(ctx context.Context, request *CancelRequest, secret string) error {
	payload := map[string]string{"UserID": request.UserID}
	if strings.TrimSpace(request.MessageID) != "" {
		payload["MessageID"] = request.MessageID
	} else {
		payload["TaskID"] = request.RunID
	}
	response, err := r.post(ctx, request.Connection, "stop_message", secret, payload)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	// 目标 AppAPI 的停止成功契约为 {}；失败由 HTTP 状态与 ResponseMetadata.Error 表达，继续使用同一有界错误解析。
	var reply map[string]any
	return r.decodeJSON(ctx, response.Body, &reply)
}
