package agentdriver

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
)

// externalAgentArtsEvent 只读取低码单体和多智能体的公开文本、身份及用量统计，不反序列化推理、工具参数和节点结果。
type externalAgentArtsEvent struct {
	Event          string          `json:"event"`
	Content        json.RawMessage `json:"content"`
	Role           string          `json:"role"`
	ConversationID string          `json:"conversation_id"`
	ExecutionID    string          `json:"executionId"`
	Usage          json.RawMessage `json:"usage"`
	Data           struct {
		Text        *string         `json:"text"`
		NodeType    string          `json:"node_type"`
		ExecutionID string          `json:"executionId"`
		Usage       json.RawMessage `json:"usage"`
	} `json:"data"`
}

// externalAgentArtsStream 保留单次调用的协议状态；内部 conversation_id 不覆盖由请求头控制的会话身份。
type externalAgentArtsStream struct {
	result         *Result
	answer         strings.Builder
	mode           string
	conversationID string
	finished       bool
}

// externalAgentArtsIdentifier 校验官方会话标识，避免会话输入进入请求头语法。
func externalAgentArtsIdentifier(value string) bool {
	if len(value) == 0 || len(value) > 64 {
		return false
	}
	for _, char := range value {
		if char != '-' && char != '_' && (char < '0' || char > '9') && (char < 'A' || char > 'Z') && (char < 'a' || char > 'z') {
			return false
		}
	}
	return true
}

// chatAgentArts 以原会话调用已发布低码智能体，复用公共出站与有界 SSE，非幂等提交只发送一次。
func (r *httpDriver) chatAgentArts(ctx context.Context, request *ChatRequest, secret string, emit func(*Event) error) (*Result, error) {
	runtimeName, _ := request.Connection.Config["runtimeName"].(string)
	if !externalAgentArtsIdentifier(request.ConversationID) {
		return nil, r.badRequest(ctx)
	}
	inputs := request.Inputs
	if inputs == nil {
		inputs = map[string]any{}
	}
	headers := http.Header{}
	headers.Set("X-Invoke-Mode", "published")
	headers.Set("x-hw-agentarts-session-id", request.ConversationID)
	response, err := r.requestWithHeaders(ctx, request.Connection, http.MethodPost, "runtimes/"+runtimeName+"/invocations", secret, map[string]any{"query": request.Prompt, "inputs": inputs}, headers)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	state := &externalAgentArtsStream{result: &Result{ConversationID: request.ConversationID}}
	err = r.consumeSSE(ctx, response.Body, func(_ string, body []byte) (bool, error) {
		return r.agentArtsStreamEvent(ctx, state, body, emit)
	})
	// 已提交但断流不能重发；仍返回本次已知身份与正文，供上层记录未知执行结果。
	state.result.Text = state.answer.String()
	return state.result, err
}

// agentArtsBindIdentity 固定本轮公开执行身份，内部会话与请求会话可以不同，但不能在同一响应内串线。
func (r *httpDriver) agentArtsBindIdentity(ctx context.Context, state *externalAgentArtsStream, event *externalAgentArtsEvent) error {
	for _, field := range []struct {
		incoming string
		fixed    *string
	}{{event.ConversationID, &state.conversationID}, {event.ExecutionID, &state.result.RunID}, {event.Data.ExecutionID, &state.result.RunID}} {
		if field.incoming == "" {
			continue
		}
		if len(field.incoming) > 255 || strings.TrimSpace(field.incoming) != field.incoming || strings.ContainsAny(field.incoming, "\r\n\x00") || (*field.fixed != "" && *field.fixed != field.incoming) {
			return r.providerError(ctx)
		}
		*field.fixed = field.incoming
	}
	return nil
}

// agentArtsStreamEvent 按官方单体和多智能体事件投影正文，汇总替换含空值，完整终态必须同时具备结果与 end。
func (r *httpDriver) agentArtsStreamEvent(ctx context.Context, state *externalAgentArtsStream, body []byte, emit func(*Event) error) (bool, error) {
	var event externalAgentArtsEvent
	if json.Unmarshal(body, &event) != nil || externalAgentEnvelopeFailed(body) {
		return false, r.providerError(ctx)
	}
	switch event.Event {
	case "error", "exception", "task_terminated", "workflow_blocked":
		if err := emitEvent(emit, EventFailed, state.result, "", ErrUpstream.Error()); err != nil {
			return true, err
		}
		return true, r.providerError(ctx)
	case "workflow_started", "workflow_finished", "node_wait":
		// 工作流顶层结果与交互暂停不是本适配器的文本对话契约，不能误报正常完成。
		return false, r.providerError(ctx)
	case "start", "task_start", "message", "summary_response", "task_end", "end":
		if err := r.agentArtsBindIdentity(ctx, state, &event); err != nil {
			return false, err
		}
		applyVendorUsage(&state.result.Usage, event.Data.Usage, event.Usage)
	default:
		// 工具、节点、统计等事件可能包含任意对象及子执行 ID，既不投影正文也不改变本轮身份。
		return false, nil
	}
	switch event.Event {
	case "start", "task_start":
		if state.mode != "" || (event.Event == "task_start" && state.result.RunID == "") {
			return false, r.providerError(ctx)
		}
		state.mode = event.Event
		return false, emitEvent(emit, EventTextDelta, state.result, "", "")
	case "message":
		if state.mode == "" || state.finished {
			return false, r.providerError(ctx)
		}
		var text string
		if state.mode == "task_start" {
			// 多智能体只公开 Agent 正文，LLM、工具与其他工作流节点的输出属于内部执行细节。
			if event.Data.NodeType != "Agent" || event.Data.Text == nil {
				return false, nil
			}
			text = *event.Data.Text
		} else {
			if (event.Role != "" && event.Role != "assistant") || len(event.Content) == 0 {
				return false, nil
			}
			if string(event.Content) == "null" || json.Unmarshal(event.Content, &text) != nil {
				return false, r.providerError(ctx)
			}
		}
		if state.answer.Len()+len(text) > externalAgentTextLimit {
			return false, r.providerError(ctx)
		}
		state.answer.WriteString(text)
		return false, emitEvent(emit, EventTextDelta, state.result, text, "")
	case "summary_response":
		var text string
		if state.mode != "start" || state.finished || event.Role != "assistant" || len(event.Content) == 0 || string(event.Content) == "null" || json.Unmarshal(event.Content, &text) != nil || len(text) > externalAgentTextLimit || state.result.RunID == "" {
			return false, r.providerError(ctx)
		}
		state.finished = true
		state.answer.Reset()
		state.answer.WriteString(text)
		return false, emitEvent(emit, EventTextReplace, state.result, text, "")
	case "task_end":
		if state.mode != "task_start" || state.finished || state.result.RunID == "" {
			return false, r.providerError(ctx)
		}
		state.finished = true
	case "end":
		if !state.finished || state.result.RunID == "" {
			return false, r.providerError(ctx)
		}
		state.result.Text = state.answer.String()
		return true, emitEvent(emit, EventFinal, state.result, state.result.Text, "")
	}
	return false, nil
}
