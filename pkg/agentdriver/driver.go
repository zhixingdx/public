package agentdriver

import "context"

const (
	EventTextDelta   = "text_delta"
	EventTextReplace = "text_replace"
	EventFinal       = "final"
	EventFailed      = "failed"
	EventStopped     = "stopped"
)

// Connection 描述已通过租户和身份校验的服务连接，凭据仅供 Driver 向绑定的供应商认证，序列化时排除。
type Connection struct {
	ID              string         `json:"id"`
	Provider        string         `json:"provider"`
	BaseURL         string         `json:"baseURL"`
	AuthType        string         `json:"authType"`
	CredentialsJSON string         `json:"-"`
	Config          map[string]any `json:"config"`
}

// Target 保存本次运行固定的非敏感目标配置，不重新读取可变绑定。
type Target struct {
	Protocol string `json:"protocol"`
	// RemoteID 为 HiAgent 应用标识或华为 AgentArts 运行时名称。
	RemoteID       string         `json:"remoteID"`
	RemoteVersion  string         `json:"remoteVersion"`
	ProviderConfig map[string]any `json:"providerConfig"`
}

// ChatRequest 只接受已鉴权调用者和固定连接目标，业务参数不能覆盖协议身份。
type ChatRequest struct {
	Connection     *Connection
	Target         *Target
	UserID         string
	ConversationID string
	Prompt         string
	Inputs         map[string]any
}

// Usage 汇总供应商实际返回的 Token 消耗；未提供用量明细的响应保持 Known=false。
type Usage struct {
	InputTokens  int64
	OutputTokens int64
	TotalTokens  int64
	Known        bool
}

// Result 汇总可见回复、厂商返回标识及可选 Token 用量，供统一会话和计量记录持久化。
type Result struct {
	Text           string
	ConversationID string
	RunID          string
	MessageID      string
	Usage          Usage
}

// Event 只携带规范化文本和运行标识，失败消息已本地化且不含厂商原始正文。
type Event struct {
	Type           string
	Text           string
	Message        string
	ConversationID string
	RunID          string
	MessageID      string
}

// CancelRequest 使用原连接、目标与调用者取消原远端任务，不接收客户端覆盖的凭据。
type CancelRequest struct {
	Connection     *Connection
	Target         *Target
	UserID         string
	ConversationID string
	RunID          string
	MessageID      string
}

// Driver 统一外部会话、聊天与取消；非幂等提交不自动重试，父 context 决定请求生命周期。
type Driver interface {
	Discover(context.Context, CatalogQuery) (CatalogPage, error)
	// CreateConversation 按协议返回远端预建 ID、调用方生成 ID，或由首轮真实问题延迟创建时的空 ID。
	CreateConversation(context.Context, *Connection, *Target, string, map[string]any) (string, error)
	Chat(context.Context, *ChatRequest, func(*Event) error) (*Result, error)
	Cancel(context.Context, *CancelRequest) error
}
