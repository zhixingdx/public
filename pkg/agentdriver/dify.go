package agentdriver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
)

// externalDifyEvent 只读取 App Chat 的公共身份、可见回答与用量统计，不保存推理、工具参数或供应商错误正文。
type externalDifyEvent struct {
	Event          string          `json:"event"`
	ConversationID string          `json:"conversation_id"`
	TaskID         string          `json:"task_id"`
	MessageID      string          `json:"message_id"`
	Answer         string          `json:"answer"`
	Usage          json.RawMessage `json:"usage"`
	Metadata       struct {
		Usage json.RawMessage `json:"usage"`
	} `json:"metadata"`
}

// validateDifyApp 使用应用级 Key 核对已选模式；公开 info 没有稳定应用 ID，不把名称当作密钥轮换证明。
func (r *httpDriver) validateDifyApp(ctx context.Context, connection *Connection, secret string) error {
	response, err := r.request(ctx, connection, http.MethodGet, "info", secret, nil)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	var reply struct {
		Mode string `json:"mode"`
	}
	if err := r.decodeJSON(ctx, response.Body, &reply); err != nil {
		return err
	}
	if reply.Mode != connection.Config["mode"] {
		return r.providerError(ctx)
	}
	return nil
}

// chatDify 让真实首轮问题创建远端会话，统一消费流以兼容只支持 streaming 的 Legacy Agent。
func (r *httpDriver) chatDify(ctx context.Context, request *ChatRequest, secret string, emit func(*Event) error) (*Result, error) {
	inputs := request.Inputs
	if inputs == nil {
		inputs = map[string]any{}
	}
	payload := map[string]any{"query": request.Prompt, "inputs": inputs, "user": request.UserID, "response_mode": "streaming", "auto_generate_name": false}
	if request.ConversationID != "" {
		payload["conversation_id"] = request.ConversationID
	}
	response, err := r.post(ctx, request.Connection, "chat-messages", secret, payload)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	result := &Result{ConversationID: request.ConversationID}
	var answer strings.Builder
	err = r.consumeSSE(ctx, response.Body, func(_ string, body []byte) (bool, error) {
		return r.difyStreamEvent(ctx, result, &answer, body, emit)
	})
	// 未知提交结果不得重发；失败仍返回已知身份与部分正文，让会话和取消保持原任务绑定。
	result.Text = answer.String()
	return result, err
}

// difyStreamEvent 固定首次确认的会话和任务身份，审核替换使用独立事件而非把完整回答追加为增量。
func (r *httpDriver) difyStreamEvent(ctx context.Context, result *Result, answer *strings.Builder, body []byte, emit func(*Event) error) (bool, error) {
	var data externalDifyEvent
	if json.Unmarshal(body, &data) != nil {
		return false, r.providerError(ctx)
	}
	if data.Event == "error" {
		err := r.providerError(ctx)
		if emitErr := emitEvent(emit, EventFailed, result, "", ErrUpstream.Error()); emitErr != nil {
			return true, emitErr
		}
		return true, err
	}
	if externalAgentEnvelopeFailed(body) {
		return false, r.providerError(ctx)
	}
	changed := false
	for _, id := range []struct {
		incoming string
		fixed    *string
	}{{data.ConversationID, &result.ConversationID}, {data.TaskID, &result.RunID}, {data.MessageID, &result.MessageID}} {
		if id.incoming == "" {
			continue
		}
		if (*id.fixed != "" && *id.fixed != id.incoming) || strings.TrimSpace(id.incoming) != id.incoming || len(id.incoming) > 255 || strings.ContainsAny(id.incoming, "\r\n\x00") {
			return false, r.providerError(ctx)
		}
		changed = changed || *id.fixed == ""
		*id.fixed = id.incoming
	}
	switch data.Event {
	case "message", "agent_message", "message_replace", "message_end":
		// 正文前必须先把供应商真实会话及可取消任务交给私有 observer，不能只有文本而丢失收费运行的归属。
		if result.ConversationID == "" || result.RunID == "" || result.MessageID == "" {
			return false, r.providerError(ctx)
		}
		if data.Event == "message_end" {
			applyVendorUsage(&result.Usage, data.Metadata.Usage, data.Usage)
			result.Text = answer.String()
			return true, emitEvent(emit, EventFinal, result, result.Text, "")
		}
		if data.Event == "message_replace" {
			if len(data.Answer) > externalAgentTextLimit {
				return false, r.providerError(ctx)
			}
			answer.Reset()
			answer.WriteString(data.Answer)
			return false, emitEvent(emit, EventTextReplace, result, data.Answer, "")
		}
		if answer.Len()+len(data.Answer) > externalAgentTextLimit {
			return false, r.providerError(ctx)
		}
		answer.WriteString(data.Answer)
		return false, emitEvent(emit, EventTextDelta, result, data.Answer, "")
	default:
		if changed {
			// agent_thought 常早于正文且携带公共 task_id/message_id；只投影身份，不泄漏 thought/id/tool 等内部内容。
			return false, emitEvent(emit, EventTextDelta, result, "", "")
		}
		return false, nil
	}
}

// cancelDify 只使用可信私有记录的 task_id 和原 user；Dify 对错误 user 会静默返回成功，不能从当前请求重选身份。
func (r *httpDriver) cancelDify(ctx context.Context, request *CancelRequest, secret string) error {
	if strings.TrimSpace(request.RunID) == "" {
		return r.badRequest(ctx)
	}
	response, err := r.post(ctx, request.Connection, "chat-messages/"+url.PathEscape(request.RunID)+"/stop", secret, map[string]string{"user": request.UserID})
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	var reply struct {
		Result string `json:"result"`
	}
	if err := r.decodeJSON(ctx, response.Body, &reply); err != nil {
		return err
	}
	if reply.Result != "success" {
		return r.providerError(ctx)
	}
	return nil
}
