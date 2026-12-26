package agentdriver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
)

const (
	modelMultimodalInputLimit = 24 << 20
	maxStreamToolCallsPerTurn = 32
)

// Add 累加多轮工具调用中的上游 Token 用量，任一轮已知用量时标记 Known=true。
func (u Usage) Add(other Usage) Usage {
	return Usage{
		InputTokens:  u.InputTokens + other.InputTokens,
		OutputTokens: u.OutputTokens + other.OutputTokens,
		TotalTokens:  u.TotalTokens + other.TotalTokens,
		Known:        u.Known || other.Known,
	}
}

// ModelImageURL 描述 OpenAI 兼容视觉消息中的受控图片地址或有界 data URI。
type ModelImageURL struct {
	URL string `json:"url"`
}

// ModelContentPart 描述 OpenAI 兼容多模态消息片段（type="text" 或 type="image_url"）。
type ModelContentPart struct {
	Type     string         `json:"type"`
	Text     string         `json:"text,omitempty"`
	ImageURL *ModelImageURL `json:"image_url,omitempty"`
}

// ModelTool 描述 OpenAI 兼容 Function Calling 工具定义；序列化时自动包装为标准 {"type":"function","function":{...}} 结构。
type ModelTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

// MarshalJSON 将 ModelTool 编码为 OpenAI Chat Completions 所需的 type=function 包装格式。
func (t ModelTool) MarshalJSON() ([]byte, error) {
	params := bytes.TrimSpace(t.Parameters)
	if len(params) == 0 || bytes.Equal(params, []byte("null")) {
		params = []byte(`{"type":"object","properties":{}}`)
	}
	return json.Marshal(struct {
		Type     string `json:"type"`
		Function struct {
			Name        string          `json:"name"`
			Description string          `json:"description,omitempty"`
			Parameters  json.RawMessage `json:"parameters"`
		} `json:"function"`
	}{
		Type: "function",
		Function: struct {
			Name        string          `json:"name"`
			Description string          `json:"description,omitempty"`
			Parameters  json.RawMessage `json:"parameters"`
		}{
			Name:        t.Name,
			Description: t.Description,
			Parameters:  params,
		},
	})
}

// UnmarshalJSON 同时兼容标准 OpenAI function 包装与扁平工具描述的反序列化。
func (t *ModelTool) UnmarshalJSON(data []byte) error {
	var wrapped struct {
		Type     string          `json:"type"`
		Name     string          `json:"name"`
		Desc     string          `json:"description"`
		Params   json.RawMessage `json:"parameters"`
		Function *struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			Parameters  json.RawMessage `json:"parameters"`
		} `json:"function"`
	}
	if err := json.Unmarshal(data, &wrapped); err != nil {
		return err
	}
	if wrapped.Function != nil {
		t.Name = wrapped.Function.Name
		t.Description = wrapped.Function.Description
		t.Parameters = wrapped.Function.Parameters
		return nil
	}
	t.Name = wrapped.Name
	t.Description = wrapped.Desc
	t.Parameters = wrapped.Params
	return nil
}

// ModelToolCall 描述助手发起的单个函数调用及完整拼接后的 JSON 参数字符串。
type ModelToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type wireToolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type wireToolCall struct {
	ID       string               `json:"id"`
	Type     string               `json:"type"`
	Function wireToolCallFunction `json:"function"`
}

// ModelMessage 支持纯文本、多模态片段数组、助手 tool_calls 以及 role="tool" 工具执行回执。
type ModelMessage struct {
	Role       string             `json:"role"`
	Content    string             `json:"-"`
	Parts      []ModelContentPart `json:"-"`
	ToolCalls  []ModelToolCall    `json:"-"`
	ToolCallID string             `json:"-"`
}

// MarshalJSON 按消息角色与字段组合输出标准 OpenAI Chat Completions 消息结构，纯文本场景保持向后兼容。
func (m ModelMessage) MarshalJSON() ([]byte, error) {
	if m.Role == "tool" || m.ToolCallID != "" {
		role := m.Role
		if role == "" {
			role = "tool"
		}
		return json.Marshal(struct {
			Role       string `json:"role"`
			ToolCallID string `json:"tool_call_id"`
			Content    string `json:"content"`
		}{
			Role:       role,
			ToolCallID: m.ToolCallID,
			Content:    m.Content,
		})
	}
	if len(m.ToolCalls) > 0 {
		wireCalls := make([]wireToolCall, 0, len(m.ToolCalls))
		for i, tc := range m.ToolCalls {
			callID := tc.ID
			if callID == "" {
				callID = fmt.Sprintf("call_%d", i)
			}
			args := tc.Arguments
			if strings.TrimSpace(args) == "" {
				args = "{}"
			}
			wireCalls = append(wireCalls, wireToolCall{
				ID:   callID,
				Type: "function",
				Function: wireToolCallFunction{
					Name:      tc.Name,
					Arguments: args,
				},
			})
		}
		var contentPtr *string
		if m.Content != "" {
			c := m.Content
			contentPtr = &c
		}
		return json.Marshal(struct {
			Role      string         `json:"role"`
			Content   *string        `json:"content"`
			ToolCalls []wireToolCall `json:"tool_calls"`
		}{
			Role:      m.Role,
			Content:   contentPtr,
			ToolCalls: wireCalls,
		})
	}
	if len(m.Parts) > 0 {
		return json.Marshal(struct {
			Role    string             `json:"role"`
			Content []ModelContentPart `json:"content"`
		}{
			Role:    m.Role,
			Content: m.Parts,
		})
	}
	return json.Marshal(struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}{
		Role:    m.Role,
		Content: m.Content,
	})
}

// UnmarshalJSON 同时兼容字符串 content、null content、多模态片段数组、助手 tool_calls 与工具回执消息的反序列化。
func (m *ModelMessage) UnmarshalJSON(data []byte) error {
	var raw struct {
		Role       string          `json:"role"`
		Content    json.RawMessage `json:"content"`
		ToolCallID string          `json:"tool_call_id"`
		ToolCalls  []struct {
			ID        string                `json:"id"`
			Name      string                `json:"name"`
			Arguments string                `json:"arguments"`
			Function  *wireToolCallFunction `json:"function"`
		} `json:"tool_calls"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	m.Role = raw.Role
	m.Content = ""
	m.Parts = nil
	m.ToolCallID = raw.ToolCallID
	m.ToolCalls = nil
	if len(raw.ToolCalls) > 0 {
		m.ToolCalls = make([]ModelToolCall, 0, len(raw.ToolCalls))
		for _, tc := range raw.ToolCalls {
			call := ModelToolCall{ID: tc.ID, Name: tc.Name, Arguments: tc.Arguments}
			if tc.Function != nil {
				call.Name = tc.Function.Name
				call.Arguments = tc.Function.Arguments
			}
			m.ToolCalls = append(m.ToolCalls, call)
		}
	}
	trimmed := bytes.TrimSpace(raw.Content)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if trimmed[0] == '[' {
		var parts []ModelContentPart
		if err := json.Unmarshal(trimmed, &parts); err != nil {
			return err
		}
		m.Parts = parts
		var sb strings.Builder
		for _, p := range parts {
			if p.Type == "text" {
				sb.WriteString(p.Text)
			}
		}
		m.Content = sb.String()
		return nil
	}
	return json.Unmarshal(trimmed, &m.Content)
}

func (r ModelRequest) maxInputBodyBytes() int {
	for _, msg := range r.Messages {
		for _, p := range msg.Parts {
			if p.Type == "image_url" && p.ImageURL != nil && p.ImageURL.URL != "" {
				return modelMultimodalInputLimit
			}
		}
	}
	return externalAgentInputLimit
}

// ModelStreamOptions 控制 OpenAI 兼容流式接口在结束前返回 Token 用量统计帧。
type ModelStreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

// ModelTurnResult 汇总单轮模型回复正文、按 index 组装完毕的 tool_calls、结束原因与 Token 用量。
type ModelTurnResult struct {
	// 非流式执行仅保留上游报告的标识，缺失时由调用方决定是否可接受。
	RequestID         string
	ModelName         string
	DeploymentVersion string
	Content           string
	ToolCalls         []ModelToolCall
	FinishReason      string
	Usage             Usage
}

type ModelRequest struct {
	Model         string              `json:"model"`
	Messages      []ModelMessage      `json:"messages"`
	Tools         []ModelTool         `json:"tools,omitempty"`
	ToolChoice    any                 `json:"tool_choice,omitempty"`
	Temperature   float64             `json:"temperature"`
	MaxTokens     int32               `json:"max_tokens,omitempty"`
	Stream        bool                `json:"stream"`
	StreamOptions *ModelStreamOptions `json:"stream_options,omitempty"`
	// OnToolCalls 在流式或非流式响应解析到有效 tool_calls 时回调交付给调用方。
	OnToolCalls func([]ModelToolCall) `json:"-"`
}

type streamToolCallAcc struct {
	id        strings.Builder
	name      strings.Builder
	arguments strings.Builder
}

// StreamModel 直接消费兼容 Chat Completions 的 SSE，缺失终止信号的断流以失败结束。
func StreamModel(ctx context.Context, client *http.Client, endpoint, key string, request ModelRequest, emit func(string) error) error {
	_, err := StreamModelWithUsage(ctx, client, endpoint, key, request, emit)
	return err
}

// StreamModelWithUsage 消费兼容 Chat Completions 的 SSE 流并提取可选的 usage 帧与 tool_calls；旧实现若因 stream_options 返回 400 则在零输出前安全降级重试一次。
func StreamModelWithUsage(ctx context.Context, client *http.Client, endpoint, key string, request ModelRequest, emit func(string) error) (Usage, error) {
	res, err := StreamModelTurn(ctx, client, endpoint, key, request, emit)
	if err == nil && len(res.ToolCalls) > 0 && request.OnToolCalls != nil {
		request.OnToolCalls(res.ToolCalls)
	}
	return res.Usage, err
}

// StreamModelTurn 消费兼容 Chat Completions 的流式 SSE，按 delta.tool_calls[].index 安全重组分片参数并汇总单轮文本、工具调用与 Token 用量。
func StreamModelTurn(ctx context.Context, client *http.Client, endpoint, key string, request ModelRequest, emit func(string) error) (ModelTurnResult, error) {
	doPost := func(withUsageOpt bool) (*http.Response, error) {
		reqPayload := request
		reqPayload.Stream = true
		if withUsageOpt {
			reqPayload.StreamOptions = &ModelStreamOptions{IncludeUsage: true}
		} else {
			reqPayload.StreamOptions = nil
		}
		body, err := json.Marshal(reqPayload)
		if err != nil || len(body) > reqPayload.maxInputBodyBytes() {
			return nil, ErrConfiguration
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(endpoint, "/")+"/chat/completions", bytes.NewReader(body))
		if err != nil {
			return nil, ErrConfiguration
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "text/event-stream")
		req.Header.Set("Authorization", "Bearer "+key)
		guarded := *client
		guarded.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		resp, err := guarded.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, ErrUpstream
		}
		return resp, nil
	}

	resp, err := doPost(true)
	if err != nil {
		return ModelTurnResult{}, err
	}
	if resp.StatusCode == http.StatusBadRequest {
		_ = resp.Body.Close()
		resp, err = doPost(false)
		if err != nil {
			return ModelTurnResult{}, err
		}
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return ModelTurnResult{}, ErrUpstream
	}
	scan := bufio.NewScanner(io.LimitReader(resp.Body, externalAgentStreamLimit+1))
	scan.Buffer(make([]byte, 4096), externalAgentFrameLimit)
	textSize := 0
	toolArgsSize := 0
	var contentBuilder strings.Builder
	var usage Usage
	var finishReason string
	var toolAccs map[int]*streamToolCallAcc

	for scan.Scan() {
		line := scan.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(line[5:])
		if payload == "[DONE]" {
			var calls []ModelToolCall
			if len(toolAccs) > 0 {
				indices := make([]int, 0, len(toolAccs))
				for idx := range toolAccs {
					indices = append(indices, idx)
				}
				sort.Ints(indices)
				calls = make([]ModelToolCall, 0, len(indices))
				for _, idx := range indices {
					acc := toolAccs[idx]
					name := strings.TrimSpace(acc.name.String())
					if name == "" {
						return ModelTurnResult{Usage: usage}, ErrUpstream
					}
					id := strings.TrimSpace(acc.id.String())
					if id == "" {
						id = fmt.Sprintf("call_%d", idx)
					}
					args := acc.arguments.String()
					if strings.TrimSpace(args) == "" {
						args = "{}"
					}
					calls = append(calls, ModelToolCall{
						ID:        id,
						Name:      name,
						Arguments: args,
					})
				}
			}
			return ModelTurnResult{
				Content:      contentBuilder.String(),
				ToolCalls:    calls,
				FinishReason: finishReason,
				Usage:        usage,
			}, nil
		}
		var delta struct {
			Error   json.RawMessage `json:"error"`
			Usage   json.RawMessage `json:"usage"`
			Choices []struct {
				FinishReason string `json:"finish_reason"`
				Delta        struct {
					Content   string `json:"content"`
					ToolCalls []struct {
						Index    *int   `json:"index"`
						ID       string `json:"id"`
						Type     string `json:"type"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if json.Unmarshal([]byte(payload), &delta) != nil || (len(delta.Error) > 0 && strings.TrimSpace(string(delta.Error)) != "null") {
			return ModelTurnResult{Usage: usage}, ErrUpstream
		}
		applyVendorUsage(&usage, delta.Usage)
		if len(delta.Choices) > 0 {
			ch := delta.Choices[0]
			if ch.FinishReason != "" {
				finishReason = ch.FinishReason
			}
			v := ch.Delta.Content
			textSize += len(v)
			if textSize > externalAgentTextLimit {
				return ModelTurnResult{Usage: usage}, ErrUpstream
			}
			if v != "" {
				contentBuilder.WriteString(v)
				if emit != nil {
					if err := emit(v); err != nil {
						return ModelTurnResult{Usage: usage}, err
					}
				}
			}
			for pos, tc := range ch.Delta.ToolCalls {
				idx := pos
				if tc.Index != nil {
					idx = *tc.Index
				}
				if idx < 0 || idx >= maxStreamToolCallsPerTurn {
					return ModelTurnResult{Usage: usage}, ErrUpstream
				}
				if toolAccs == nil {
					toolAccs = make(map[int]*streamToolCallAcc, 4)
				}
				acc := toolAccs[idx]
				if acc == nil {
					acc = &streamToolCallAcc{}
					toolAccs[idx] = acc
				}
				if tc.ID != "" {
					if acc.id.Len()+len(tc.ID) > 256 {
						return ModelTurnResult{Usage: usage}, ErrUpstream
					}
					acc.id.WriteString(tc.ID)
				}
				if tc.Function.Name != "" {
					if acc.name.Len()+len(tc.Function.Name) > 256 {
						return ModelTurnResult{Usage: usage}, ErrUpstream
					}
					acc.name.WriteString(tc.Function.Name)
				}
				if tc.Function.Arguments != "" {
					toolArgsSize += len(tc.Function.Arguments)
					if toolArgsSize > externalAgentTextLimit {
						return ModelTurnResult{Usage: usage}, ErrUpstream
					}
					acc.arguments.WriteString(tc.Function.Arguments)
				}
			}
		}
	}
	if ctx.Err() != nil {
		return ModelTurnResult{Usage: usage}, ctx.Err()
	}
	return ModelTurnResult{Usage: usage}, ErrUpstream
}

// CompleteModel 以非流式 Chat Completions 执行单次确定性生成（如多语言表单翻译），拒绝截断输出并提取 Token 用量。
func CompleteModel(ctx context.Context, client *http.Client, endpoint, key string, request ModelRequest) (string, Usage, error) {
	res, err := CompleteModelTurn(ctx, client, endpoint, key, request)
	if err == nil && len(res.ToolCalls) > 0 && request.OnToolCalls != nil {
		request.OnToolCalls(res.ToolCalls)
	}
	return res.Content, res.Usage, err
}

// CompleteModelTurn 以非流式 Chat Completions 执行单轮推理，同时支持解析助手文本与 tool_calls。
func CompleteModelTurn(ctx context.Context, client *http.Client, endpoint, key string, request ModelRequest) (ModelTurnResult, error) {
	request.Stream = false
	request.StreamOptions = nil
	body, err := json.Marshal(request)
	if err != nil || len(body) > request.maxInputBodyBytes() {
		return ModelTurnResult{}, ErrConfiguration
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(endpoint, "/")+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return ModelTurnResult{}, ErrConfiguration
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	guarded := *client
	guarded.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := guarded.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ModelTurnResult{}, ctx.Err()
		}
		return ModelTurnResult{}, ErrUpstream
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return ModelTurnResult{}, ErrUpstream
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, externalAgentBodyLimit+1))
	if err != nil || len(raw) > externalAgentBodyLimit {
		return ModelTurnResult{}, ErrUpstream
	}
	var reply struct {
		ID                string          `json:"id"`
		Model             string          `json:"model"`
		DeploymentVersion string          `json:"deployment_version"`
		Error             json.RawMessage `json:"error"`
		Usage             json.RawMessage `json:"usage"`
		Choices           []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content   *string        `json:"content"`
				ToolCalls []wireToolCall `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(raw, &reply) != nil || (len(reply.Error) > 0 && strings.TrimSpace(string(reply.Error)) != "null") || len(reply.Choices) == 0 {
		return ModelTurnResult{}, ErrUpstream
	}
	var usage Usage
	applyVendorUsage(&usage, reply.Usage)
	choice := reply.Choices[0]
	var content string
	if choice.Message.Content != nil {
		content = *choice.Message.Content
	}
	if choice.FinishReason == "length" || len(content) > externalAgentTextLimit {
		return ModelTurnResult{Usage: usage}, ErrUpstream
	}
	var calls []ModelToolCall
	if len(choice.Message.ToolCalls) > 0 {
		if len(choice.Message.ToolCalls) > maxStreamToolCallsPerTurn {
			return ModelTurnResult{Usage: usage}, ErrUpstream
		}
		calls = make([]ModelToolCall, 0, len(choice.Message.ToolCalls))
		argsBytes := 0
		for i, tc := range choice.Message.ToolCalls {
			name := strings.TrimSpace(tc.Function.Name)
			if name == "" {
				return ModelTurnResult{Usage: usage}, ErrUpstream
			}
			id := strings.TrimSpace(tc.ID)
			if id == "" {
				id = fmt.Sprintf("call_%d", i)
			}
			args := tc.Function.Arguments
			if strings.TrimSpace(args) == "" {
				args = "{}"
			}
			argsBytes += len(args)
			if argsBytes > externalAgentTextLimit {
				return ModelTurnResult{Usage: usage}, ErrUpstream
			}
			calls = append(calls, ModelToolCall{
				ID:        id,
				Name:      name,
				Arguments: args,
			})
		}
	}
	return ModelTurnResult{
		RequestID: reply.ID, ModelName: reply.Model, DeploymentVersion: reply.DeploymentVersion,
		Content:      content,
		ToolCalls:    calls,
		FinishReason: choice.FinishReason,
		Usage:        usage,
	}, nil
}
