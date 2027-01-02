package prompt

import model "github.com/zhixingdx/public/api/base/model/v1"

// InputWindow 只取已发布计划可证明的上界。输入报文长度与模型实际计费令牌分别计量。
type InputWindow struct {
	// MaxBytes 是部署允许的单次输入字节上限。
	MaxBytes int32
	// PromptTokens 是部署独立强制的提示词上限，包含模板和多模态折算。
	PromptTokens int64
	// WindowTokens 为核定的共享窗口，含输出。零表示没有额外声明共享窗口。
	WindowTokens int64
	// Workspace 表示本次调用按固定员工问答的保守策略执行。
	Workspace bool
	// WorkspaceBytes 是原固定问答按提示和部署限制取小的上限。
	WorkspaceBytes int32
}

// CountBasis 说明准入依据，不对不存在的分词器作精确计数承诺。
func (w InputWindow) CountBasis() string {
	switch {
	case w.Workspace || w.WindowTokens > 0:
		return "conservative_bytes"
	case w.PromptTokens > 0:
		return "provider_limit"
	default:
		return "unknown"
	}
}

// ByteLimit 同时核对完整传输上限、部署及已核定的保守字节策略。两个独立的窗口各预留一次输出，
// 从不让普通路由在未经验证时套用“一个字节等于一个 Token”的假设。零表示不得派发。
func (w InputWindow) ByteLimit(output int32) int {
	if w.MaxBytes <= 0 || output < 1 || output > 65536 || w.PromptTokens < 0 || w.PromptTokens > 16<<20 || w.WindowTokens < 0 || w.WindowTokens > 16<<20 {
		return 0
	}
	limit := min(int64(3<<20), int64(w.MaxBytes))
	if w.Workspace {
		limit = min(limit, int64(w.WorkspaceBytes)-int64(output))
	}
	if w.WindowTokens > 0 {
		limit = min(limit, w.PromptTokens, w.WindowTokens-int64(output))
	}
	return int(max(limit, 0))
}

// CompleteToolGroups 验证每个 assistant 请求紧邻完整的同批响应。ID 只能在同一批内配对，
// 不接受重复、孤立、缺项或跨批借用，也不要求并发工具按请求顺序返回。
func CompleteToolGroups(messages []*model.Message) (int, bool) {
	groups := 0
	for i := 0; i < len(messages); i++ {
		msg := messages[i]
		if msg == nil || msg.Role == "tool" || msg.ToolCallId != "" {
			return 0, false
		}
		n := len(msg.ToolCalls)
		if n == 0 {
			continue
		}
		if msg.Role != "assistant" || n > 32 || n > len(messages)-i-1 {
			return 0, false
		}
		pending := make(map[string]bool, n)
		for _, call := range msg.ToolCalls {
			id := call.GetId()
			if id == "" || pending[id] {
				return 0, false
			}
			pending[id] = true
		}
		for _, reply := range messages[i+1 : i+n+1] {
			if reply.GetRole() != "tool" || len(reply.ToolCalls) != 0 || !pending[reply.ToolCallId] || len(reply.Parts) == 0 {
				return 0, false
			}
			delete(pending, reply.ToolCallId)
		}
		groups++
		i += n
	}
	return groups, true
}
