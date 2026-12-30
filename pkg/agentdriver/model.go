package agentdriver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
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

// ModelTool 描述可供 Agent 调用的函数及其参数约束。
type ModelTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

// MarshalJSON 将函数定义编码为 type=function 的工具描述。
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

// MarshalJSON 按消息角色编码文本、图文片段、工具调用或回执。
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

// ModelTurnResult 汇总单轮推理的回复正文、工具调用、结束原因和用量。
type ModelTurnResult struct {
	// RequestID 关联模型服务返回的原单。
	RequestID         string
	ModelName         string
	DeploymentVersion string
	Content           string
	ToolCalls         []ModelToolCall
	FinishReason      string
	Usage             Usage
}
