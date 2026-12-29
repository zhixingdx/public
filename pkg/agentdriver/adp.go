package agentdriver

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"

	"github.com/google/uuid"
)

// externalADPContent 只投影公开文本内容，图片、工具参数和规划内容不进入统一回答。
type externalADPContent struct {
	Type string `json:"Type"`
	Text string `json:"Text"`
}

// externalADPMessage 使用消息类型区分回答与思考，不能仅凭文本事件判断内容是否可见。
type externalADPMessage struct {
	Type      string               `json:"Type"`
	MessageID string               `json:"MessageId"`
	Status    string               `json:"Status"`
	Contents  []externalADPContent `json:"Contents"`
}

// externalADPRecord 固定应用会话和助手响应记录，用户确认记录不能冒充可恢复的助手运行。
type externalADPRecord struct {
	Role           string               `json:"Role"`
	RecordID       string               `json:"RecordId"`
	ConversationID string               `json:"ConversationId"`
	Status         string               `json:"Status"`
	Messages       []externalADPMessage `json:"Messages"`
	Usage          json.RawMessage      `json:"Usage"`
	TokenStat      json.RawMessage      `json:"TokenStat"`
}

// externalADPEvent 保留协议路由和公开身份，错误正文及处理过程均不向上层传播。
type externalADPEvent struct {
	Type         string              `json:"Type"`
	RequestAck   *externalADPRecord  `json:"RequestAck"`
	Response     *externalADPRecord  `json:"Response"`
	Message      *externalADPMessage `json:"Message"`
	MessageID    string              `json:"MessageId"`
	ContentIndex *int                `json:"ContentIndex"`
	Content      *externalADPContent `json:"Content"`
	Text         *string             `json:"Text"`
	Usage        json.RawMessage     `json:"Usage"`
	TokenStat    json.RawMessage     `json:"TokenStat"`
	Error        json.RawMessage     `json:"Error"`
}

// externalADPPart 保存独立内容块的增量缓冲，避免每个 token 都重建完整回答。
type externalADPPart struct {
	kind string
	text strings.Builder
}

// externalADPMessageState 只存可见回答的内容块，其他类型仅保存分类以拦截后续 text 事件。
type externalADPMessageState struct {
	kind  string
	parts map[int]*externalADPPart
}

// externalADPStream 按消息声明顺序及内容下标聚合，多消息事件不改变统一结果的首条可见消息身份。
type externalADPStream struct {
	result   *Result
	messages map[string]*externalADPMessageState
	order    []string
	answer   strings.Builder
	bytes    int
}

// adpConversationIDValid 沿用官方会话标识的字符和长度约束，不能把本地主键或任意业务输入发作厂商会话。
func adpConversationIDValid(value string) bool {
	if len(value) < 32 || len(value) > 64 {
		return false
	}
	for _, c := range value {
		if c != '-' && c != '_' && (c < '0' || c > '9') && (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') {
			return false
		}
	}
	return true
}

// chatADP 按应用 Key 协议提交一次真实问题，业务变量只占用独立内容块，不能覆盖身份和模型指令。
func (r *httpDriver) chatADP(ctx context.Context, request *ChatRequest, secret string, emit func(*Event) error) (*Result, error) {
	if !adpConversationIDValid(request.ConversationID) {
		return nil, r.badRequest(ctx)
	}
	variables, err := r.stringInputs(ctx, request.Inputs)
	if err != nil {
		return nil, err
	}
	contents := []map[string]any{{"Type": "text", "Text": request.Prompt}}
	if len(variables) > 0 {
		contents = append(contents, map[string]any{"Type": "custom_variables", "CustomVariables": variables})
	}
	payload := map[string]any{"RequestId": uuid.NewString(), "ConversationId": request.ConversationID, "AppKey": secret, "UserId": request.UserID, "VisitorId": request.UserID, "Contents": contents, "Incremental": true, "Stream": "enable"}
	response, err := r.requestWithHeaders(ctx, request.Connection, http.MethodPost, "chat", secret, payload, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	state := &externalADPStream{result: &Result{ConversationID: request.ConversationID}, messages: map[string]*externalADPMessageState{}}
	err = r.consumeSSE(ctx, response.Body, func(event string, body []byte) (bool, error) {
		return r.adpStreamEvent(ctx, state, event, body, emit)
	})
	state.result.Text = state.answer.String()
	return state.result, err
}

// adpFailure 只发布安全的失败或停止语义，供应商状态描述、错误正文和应用密钥不离开适配器。
func (r *httpDriver) adpFailure(ctx context.Context, state *externalADPStream, stopped bool, emit func(*Event) error) (bool, error) {
	kind, err := EventFailed, r.providerError(ctx)
	message := ErrUpstream.Error()
	if stopped {
		kind, err, message = EventStopped, context.Canceled, ""
	}
	if emitErr := emitEvent(emit, kind, state.result, "", message); emitErr != nil {
		return true, emitErr
	}
	return true, err
}

// adpStreamEvent 先固定响应身份再交付可见内容，只有明确成功的 response.completed 可以产生最终回答。
func (r *httpDriver) adpStreamEvent(ctx context.Context, state *externalADPStream, event string, body []byte, emit func(*Event) error) (bool, error) {
	if event == "done" || string(body) == "[DONE]" {
		// done 是传输尾标记；缺少业务成功终态时，consumeSSE 仍须把断流视为未知结果。
		return false, nil
	}
	var data externalADPEvent
	if json.Unmarshal(body, &data) != nil || data.Type == "" || event != "" && event != data.Type {
		return false, r.providerError(ctx)
	}
	if data.Type == "error" || len(data.Error) > 0 && string(data.Error) != "null" {
		return r.adpFailure(ctx, state, false, emit)
	}
	switch data.Type {
	case "request_ack":
		ack := data.RequestAck
		if ack == nil || ack.Role != "user" || ack.ConversationID != state.result.ConversationID || ack.RecordID == "" || len(ack.RecordID) > 255 || strings.TrimSpace(ack.RecordID) != ack.RecordID {
			return false, r.providerError(ctx)
		}
		if ack.Status != "success" {
			return r.adpFailure(ctx, state, ack.Status == "stop", emit)
		}
	case "response.created", "response.processing", "response.completed":
		record := data.Response
		if record == nil || record.Role != "assistant" || record.ConversationID != state.result.ConversationID || record.RecordID == "" || len(record.RecordID) > 255 || strings.TrimSpace(record.RecordID) != record.RecordID || state.result.RunID != "" && state.result.RunID != record.RecordID {
			return false, r.providerError(ctx)
		}
		first := state.result.RunID == ""
		state.result.RunID = record.RecordID
		if record.Status == "failed" || record.Status == "stop" {
			return r.adpFailure(ctx, state, record.Status == "stop", emit)
		}
		if first {
			if err := emitEvent(emit, EventTextDelta, state.result, "", ""); err != nil {
				return false, err
			}
		}
		if data.Type != "response.completed" {
			return false, nil
		}
		if record.Status != "success" {
			return r.adpFailure(ctx, state, false, emit)
		}
		if record.Messages != nil {
			// 完整终态响应是权威正文，重新投影列表能处理消息删除、顺序变化及此前增量的修订。
			final := &externalADPStream{result: state.result, messages: map[string]*externalADPMessageState{}}
			for _, message := range record.Messages {
				if _, exists := final.messages[message.MessageID]; exists {
					return false, r.providerError(ctx)
				}
				if previous := state.messages[message.MessageID]; previous != nil && previous.kind != message.Type {
					return false, r.providerError(ctx)
				}
				if err := r.adpMessage(ctx, final, &message); err != nil {
					return false, err
				}
				if message.Type == "reply" && message.Status != "success" {
					return r.adpFailure(ctx, state, message.Status == "stop", emit)
				}
			}
			state.messages, state.order, state.bytes = final.messages, final.order, final.bytes
			if err := state.publishText(emit, false); err != nil {
				return false, err
			}
		}
		applyVendorUsage(&state.result.Usage, record.Usage, record.TokenStat, data.Usage, data.TokenStat)
		state.result.Text = state.answer.String()
		return true, emitEvent(emit, EventFinal, state.result, state.result.Text, "")
	case "message.added", "message.processing", "message.done":
		message := data.Message
		if message == nil || data.MessageID != "" && data.MessageID != message.MessageID {
			return false, r.providerError(ctx)
		}
		if err := r.adpMessage(ctx, state, message); err != nil {
			return false, err
		}
		if message.Type != "reply" {
			return false, nil
		}
		if message.Status == "failed" || message.Status == "stop" {
			return r.adpFailure(ctx, state, message.Status == "stop", emit)
		}
		if err := state.publishText(emit, false); err != nil {
			return false, err
		}
		return false, emitEvent(emit, EventTextDelta, state.result, "", "")
	case "content.added", "text.delta", "text.replace":
		message := state.messages[data.MessageID]
		if message == nil || data.ContentIndex == nil || *data.ContentIndex < 0 {
			return false, r.providerError(ctx)
		}
		if message.kind != "reply" {
			return false, nil
		}
		if state.result.RunID == "" {
			return false, r.providerError(ctx)
		}
		index := *data.ContentIndex
		if data.Type == "content.added" {
			if data.Content == nil || data.Content.Type == "" {
				return false, r.providerError(ctx)
			}
			if err := r.adpPart(ctx, state, message, index, data.Content.Type, data.Content.Text, false); err != nil {
				return false, err
			}
			return false, state.publishText(emit, false)
		}
		if data.Text == nil {
			return false, r.providerError(ctx)
		}
		appendText := data.Type == "text.delta"
		if err := r.adpPart(ctx, state, message, index, "text", *data.Text, appendText); err != nil {
			return false, err
		}
		if appendText && state.isTail(data.MessageID, index) {
			state.answer.WriteString(*data.Text)
			return false, emitEvent(emit, EventTextDelta, state.result, *data.Text, "")
		}
		return false, state.publishText(emit, true)
	}
	return false, nil
}

// adpMessage 记录不可重指向的消息分类，并按可选完整内容快照替换该消息，隐藏类型不保存文本。
func (r *httpDriver) adpMessage(ctx context.Context, state *externalADPStream, message *externalADPMessage) error {
	if message.MessageID == "" || strings.TrimSpace(message.MessageID) != message.MessageID || message.Type == "" || len(message.MessageID) > 255 {
		return r.providerError(ctx)
	}
	stored := state.messages[message.MessageID]
	if stored != nil && stored.kind != message.Type {
		return r.providerError(ctx)
	}
	if stored == nil {
		stored = &externalADPMessageState{kind: message.Type, parts: map[int]*externalADPPart{}}
		state.messages[message.MessageID] = stored
		state.order = append(state.order, message.MessageID)
	}
	if message.Type != "reply" {
		return nil
	}
	if state.result.RunID == "" {
		return r.providerError(ctx)
	}
	if state.result.MessageID == "" {
		// 统一 checkpoint 只有一个消息字段，固定首条公开消息；其他气泡仍按真实 MessageId 单独聚合。
		state.result.MessageID = message.MessageID
	}
	if message.Contents == nil {
		return nil
	}
	for _, part := range stored.parts {
		state.bytes -= part.text.Len()
	}
	stored.parts = map[int]*externalADPPart{}
	for index, content := range message.Contents {
		if err := r.adpPart(ctx, state, stored, index, content.Type, content.Text, false); err != nil {
			return err
		}
	}
	return nil
}

// adpPart 在修改缓冲前检查总正文预算，非文本内容不保留任何可能属于工具或私有结构的 Text 字段。
func (r *httpDriver) adpPart(ctx context.Context, state *externalADPStream, message *externalADPMessageState, index int, kind, text string, appendText bool) error {
	part := message.parts[index]
	if part != nil && part.kind != kind {
		return r.providerError(ctx)
	}
	if part == nil {
		part = &externalADPPart{kind: kind}
		message.parts[index] = part
	}
	if kind != "text" {
		return nil
	}
	size := state.bytes + len(text)
	if !appendText {
		size -= part.text.Len()
	}
	if size > externalAgentTextLimit {
		return r.providerError(ctx)
	}
	state.bytes = size
	if !appendText {
		part.text.Reset()
	}
	part.text.WriteString(text)
	return nil
}

// isTail 识别可以直接追加的最后文本块，普通单气泡增量不需要逐 token 重建整段回答。
func (state *externalADPStream) isTail(messageID string, index int) bool {
	found := false
	for _, id := range state.order {
		message := state.messages[id]
		if id == messageID {
			found = true
		}
		if !found || message.kind != "reply" {
			continue
		}
		for partIndex, part := range message.parts {
			if part.kind == "text" && (id != messageID || partIndex > index) {
				return false
			}
		}
	}
	return found
}

// publishText 按声明顺序和内容下标输出全文修订，原生替换即使为空也必须传递给上层清除旧正文。
func (state *externalADPStream) publishText(emit func(*Event) error, forceReplace bool) error {
	var full strings.Builder
	for _, id := range state.order {
		message := state.messages[id]
		if message.kind != "reply" {
			continue
		}
		indices := make([]int, 0, len(message.parts))
		for index := range message.parts {
			indices = append(indices, index)
		}
		sort.Ints(indices)
		for _, index := range indices {
			full.WriteString(message.parts[index].text.String())
		}
	}
	before, after := state.answer.String(), full.String()
	if before == after && !forceReplace {
		return nil
	}
	kind, text := EventTextReplace, after
	if !forceReplace && strings.HasPrefix(after, before) {
		kind, text = EventTextDelta, strings.TrimPrefix(after, before)
	}
	state.answer.Reset()
	state.answer.WriteString(after)
	return emitEvent(emit, kind, state.result, text, "")
}
