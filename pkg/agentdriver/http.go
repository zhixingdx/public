package agentdriver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/google/uuid"
	"github.com/zhixingdx/public/api/config"
	"github.com/zhixingdx/public/pkg/safehttp"
)

var (
	ErrConfiguration     = errors.New("invalid agent configuration")
	ErrUpstream          = errors.New("agent request failed")
	ErrCancelUnsupported = errors.New("agent cancellation unsupported")
)

const (
	externalAgentBodyLimit   = 8 << 20
	externalAgentStreamLimit = 32 << 20
	externalAgentFrameLimit  = 1 << 20
	externalAgentTextLimit   = 4 << 20
	externalAgentInputLimit  = 2 << 20
)

type httpDriver struct {
	client *http.Client
}

// NewModelClient 为非流式推理预留整个请求预算来等待响应头，沿用统一的目标校验。
func NewModelClient(privateTargets map[string][]string) (*http.Client, error) {
	return safehttp.NewPublicClientWithHeaderTimeout(config.DefaultAITimeout, config.DefaultAITimeout, privateTargets)
}

// NewDriver 复用统一公网出站防线，并限制外部请求总生命周期。
func NewDriver() Driver {
	client, err := NewModelClient(nil)
	if err != nil {
		// 无外部配置，只有内置时限不合法时才会失败。
		panic(err)
	}
	return newDriver(client)
}

// newDriver 保留客户端网络策略但禁用全部重定向，避免应用凭据被原地址之外的路径消费。
func newDriver(client *http.Client) *httpDriver {
	copy := *client
	copy.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &httpDriver{client: &copy}
}

// badRequest 将连接或协议参数错误映射为当前请求语言的安全参数提示。
func (r *httpDriver) badRequest(ctx context.Context) error {
	return ErrConfiguration
}

// providerError 不向客户端暴露 SDK 正文、服务地址或认证信息。
func (r *httpDriver) providerError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return ErrUpstream
}

// credentials 在协议边界读取固定认证字段，阻止业务参数改变目标或调用身份。
func (r *httpDriver) credentials(ctx context.Context, connection *Connection, target *Target) (string, error) {
	if connection == nil || target == nil {
		return "", r.badRequest(ctx)
	}
	var values map[string]string
	if json.Unmarshal([]byte(connection.CredentialsJSON), &values) != nil {
		return "", r.badRequest(ctx)
	}
	var secret string
	switch {
	case connection.Provider == "dify" && connection.AuthType == "dify_app_key" && target.Protocol == "dify_chat_api" && target.RemoteID == "" && target.RemoteVersion == "" && len(target.ProviderConfig) == 0:
		mode, _ := connection.Config["mode"].(string)
		if len(connection.Config) != 1 || (mode != "chat" && mode != "agent-chat") {
			return "", r.badRequest(ctx)
		}
		secret = values["apiKey"]
	case connection.Provider == "hiagent" && connection.AuthType == "hiagent_app_key" && target.Protocol == "hiagent_app_api" && target.RemoteVersion == "":
		secret = values["appKey"]
	case connection.Provider == "tencent_adp" && connection.AuthType == "tencent_adp_app_key" && target.Protocol == "tencent_adp_chat_api" && target.RemoteID == "" && target.RemoteVersion == "" && len(target.ProviderConfig) == 0 && len(connection.Config) == 0:
		secret = values["apiKey"]
	case connection.Provider == "huawei_agentarts" && connection.AuthType == "huawei_agentarts_app_key" && target.Protocol == "huawei_agentarts_app_api" && target.RemoteVersion == "" && len(target.ProviderConfig) == 0:
		runtimeName, _ := connection.Config["runtimeName"].(string)
		if runtimeName == "" || len(runtimeName) > 64 || len(connection.Config) != 1 || target.RemoteID != "" && target.RemoteID != runtimeName || strings.IndexFunc(runtimeName, func(c rune) bool {
			return c != '-' && c != '_' && (c < '0' || c > '9') && (c < 'A' || c > 'Z') && (c < 'a' || c > 'z')
		}) >= 0 {
			return "", r.badRequest(ctx)
		}
		secret = values["apiKey"]
	default:
		return "", r.badRequest(ctx)
	}
	if len(values) != 1 || strings.TrimSpace(secret) == "" || strings.TrimSpace(secret) != secret || strings.ContainsAny(secret, "\r\n\x00") {
		return "", r.badRequest(ctx)
	}
	return secret, nil
}

// post 只提交一次非幂等请求，响应由调用者有界消费；统一客户端负责 DNS 与实际拨号校验。
func (r *httpDriver) post(ctx context.Context, connection *Connection, action, secret string, payload any) (*http.Response, error) {
	return r.request(ctx, connection, http.MethodPost, action, secret, payload)
}

// request 保留自部署 API 基路径并只发一次请求，GET 模式探测与 POST 副作用共用凭据和网络边界。
func (r *httpDriver) request(ctx context.Context, connection *Connection, method, action, secret string, payload any) (*http.Response, error) {
	return r.requestWithHeaders(ctx, connection, method, action, secret, payload, nil)
}

// requestWithHeaders 只接受适配器构造的协议头，复用单次出站、防重定向和有界请求，不从业务变量复制认证参数。
func (r *httpDriver) requestWithHeaders(ctx context.Context, connection *Connection, method, action, secret string, payload any, headers http.Header) (*http.Response, error) {
	var body []byte
	if payload != nil {
		var err error
		body, err = json.Marshal(payload)
		if err != nil || len(body) > externalAgentInputLimit {
			return nil, r.badRequest(ctx)
		}
	}
	target, err := url.Parse(strings.TrimRight(connection.BaseURL, "/") + "/" + action)
	if err != nil || target.RawQuery != "" || target.Fragment != "" {
		return nil, r.badRequest(ctx)
	}
	req, err := http.NewRequestWithContext(ctx, method, target.String(), bytes.NewReader(body))
	if err != nil {
		return nil, r.badRequest(ctx)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if action == "chat_query_v2" || action == "chat-messages" || connection.Provider == "tencent_adp" || connection.Provider == "huawei_agentarts" {
		req.Header.Set("Accept", "text/event-stream")
	}
	switch connection.Provider {
	case "dify", "huawei_agentarts":
		req.Header.Set("Authorization", "Bearer "+secret)
	case "hiagent":
		req.Header.Set("Apikey", secret)
	}
	for key, values := range headers {
		req.Header[key] = append([]string(nil), values...)
	}
	response, err := r.client.Do(req)
	if err != nil {
		return nil, r.providerError(ctx)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		_ = response.Body.Close()
		return nil, r.providerError(ctx)
	}
	return response, nil
}

// decodeJSON 拒绝超限或厂商错误信封，不把错误原文拼入任何返回值。
func (r *httpDriver) decodeJSON(ctx context.Context, response *http.Response, result any) error {
	// 读取与协议错误已经决定运行结果，关闭传输的错误不能覆盖原有业务状态。
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(response.Body, externalAgentBodyLimit+1))
	if err != nil || len(body) > externalAgentBodyLimit || externalAgentEnvelopeFailed(body) || json.Unmarshal(body, result) != nil {
		return r.providerError(ctx)
	}
	return nil
}

// externalAgentEnvelopeFailed 只识别厂商错误的结构与代码，不保留正文和内部错误消息。
func externalAgentEnvelopeFailed(body []byte) bool {
	var envelope struct {
		Code             json.RawMessage `json:"code"`
		ResponseMetadata struct {
			Error json.RawMessage `json:"Error"`
		} `json:"ResponseMetadata"`
	}
	if json.Unmarshal(body, &envelope) != nil {
		return true
	}
	code := strings.TrimSpace(string(envelope.Code))
	return (code != "" && code != "0" && code != `"0"`) || (len(envelope.ResponseMetadata.Error) > 0 && string(envelope.ResponseMetadata.Error) != "null")
}

// consumeSSE 有界读取 SSE 帧，不消费推理或工具原文；没有协议终态的断流不能被误判为成功。
func (r *httpDriver) consumeSSE(ctx context.Context, response *http.Response, onEvent func(string, []byte) (bool, error)) error {
	defer func() { _ = response.Body.Close() }()
	limited := &io.LimitedReader{R: response.Body, N: externalAgentStreamLimit + 1}
	scanner := bufio.NewScanner(limited)
	scanner.Buffer(make([]byte, 4096), externalAgentFrameLimit)
	var event string
	var data []byte
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if len(data) > 0 {
				done, err := onEvent(event, bytes.TrimSuffix(data, []byte("\n")))
				if done || err != nil {
					return err
				}
			}
			event, data = "", nil
			continue
		}
		if strings.HasPrefix(line, "event:") {
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		}
		if strings.HasPrefix(line, "data:") {
			value := strings.TrimPrefix(line, "data:")
			value = strings.TrimPrefix(value, " ")
			if len(data)+len(value)+1 > externalAgentFrameLimit {
				return r.providerError(ctx)
			}
			data = append(data, value...)
			data = append(data, '\n')
		}
	}
	if scanner.Err() != nil || limited.N <= 0 {
		return r.providerError(ctx)
	}
	if len(data) > 0 {
		done, err := onEvent(event, bytes.TrimSuffix(data, []byte("\n")))
		if done || err != nil {
			return err
		}
	}
	return r.providerError(ctx)
}

// 供应商适配器集中登记，执行服务只依赖 Driver。没有取消能力的协议保持显式错误。
type providerAdapter struct {
	protocol string
	create   func(*httpDriver, context.Context, *Connection, string, string, map[string]any) (string, error)
	chat     func(*httpDriver, context.Context, *ChatRequest, string, func(*Event) error) (*Result, error)
	cancel   func(*httpDriver, context.Context, *CancelRequest, string) error
	discover func(*httpDriver, context.Context, CatalogQuery) (CatalogPage, error)
}

var adapters = map[string]providerAdapter{
	"hiagent":          {protocol: "hiagent_app_api", create: (*httpDriver).createHiAgentConversation, chat: (*httpDriver).chatHiAgent, cancel: (*httpDriver).cancelHiAgent},
	"dify":             {protocol: "dify_chat_api", create: prepareDify, chat: (*httpDriver).chatDify, cancel: (*httpDriver).cancelDify},
	"tencent_adp":      {protocol: "tencent_adp_chat_api", create: localConversation, chat: (*httpDriver).chatADP, discover: (*httpDriver).tencentCatalog},
	"huawei_agentarts": {protocol: "huawei_agentarts_app_api", create: localConversation, chat: (*httpDriver).chatAgentArts, discover: (*httpDriver).huaweiCatalog},
}

func prepareDify(r *httpDriver, ctx context.Context, c *Connection, key, _ string, _ map[string]any) (string, error) {
	return "", r.validateDifyApp(ctx, c, key)
}
func localConversation(_ *httpDriver, _ context.Context, c *Connection, _, _ string, inputs map[string]any) (string, error) {
	if c.Provider == "tencent_adp" {
		for _, v := range inputs {
			if _, ok := v.(string); !ok {
				return "", ErrConfiguration
			}
		}
	}
	return uuid.NewString(), nil
}
func (r *httpDriver) adapter(ctx context.Context, c *Connection, t *Target) (providerAdapter, string, error) {
	if c == nil || t == nil {
		return providerAdapter{}, "", ErrConfiguration
	}
	adapter, ok := adapters[c.Provider]
	if !ok || adapter.protocol != t.Protocol {
		return providerAdapter{}, "", ErrConfiguration
	}
	key, err := r.credentials(ctx, c, t)
	return adapter, key, err
}

func (r *httpDriver) CreateConversation(ctx context.Context, c *Connection, t *Target, userID string, inputs map[string]any) (string, error) {
	adapter, key, err := r.adapter(ctx, c, t)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(userID) == "" {
		return "", ErrConfiguration
	}
	return adapter.create(r, ctx, c, key, userID, inputs)
}
func (r *httpDriver) Chat(ctx context.Context, req *ChatRequest, emit func(*Event) error) (*Result, error) {
	if req == nil || strings.TrimSpace(req.UserID) == "" || strings.TrimSpace(req.Prompt) == "" {
		return nil, ErrConfiguration
	}
	adapter, key, err := r.adapter(ctx, req.Connection, req.Target)
	if err != nil {
		return nil, err
	}
	if req.Connection.Provider != "dify" && strings.TrimSpace(req.ConversationID) == "" {
		return nil, ErrConfiguration
	}
	return adapter.chat(r, ctx, req, key, emit)
}
func (r *httpDriver) Cancel(ctx context.Context, req *CancelRequest) error {
	if req == nil || strings.TrimSpace(req.UserID) == "" {
		return ErrConfiguration
	}
	adapter, key, err := r.adapter(ctx, req.Connection, req.Target)
	if err != nil {
		return err
	}
	if adapter.cancel == nil {
		return ErrCancelUnsupported
	}
	if strings.TrimSpace(req.RunID) == "" && strings.TrimSpace(req.MessageID) == "" {
		return ErrConfiguration
	}
	return adapter.cancel(r, ctx, req, key)
}

// emitEvent 在调用者需要流事件时投影安全字段，回调失败立即中止读取并释放连接。
func emitEvent(emit func(*Event) error, kind string, result *Result, text, message string) error {
	if emit == nil {
		return nil
	}
	return emit(&Event{Type: kind, Text: text, Message: message, ConversationID: result.ConversationID, RunID: result.RunID, MessageID: result.MessageID})
}

// parseUsagePayload 解析各供应商兼容的 Token 统计字段；缺失、空对象或含负数时保持 Known=false。
func parseUsagePayload(raw json.RawMessage) (Usage, bool) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" || trimmed == "{}" {
		return Usage{}, false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || len(fields) == 0 {
		return Usage{}, false
	}
	readInt := func(keys ...string) (int64, bool, bool) {
		for _, k := range keys {
			v, exists := fields[k]
			if !exists {
				continue
			}
			s := strings.TrimSpace(string(v))
			if s == "" || s == "null" {
				continue
			}
			var n int64
			if json.Unmarshal(v, &n) != nil || n < 0 {
				return 0, true, false
			}
			return n, true, true
		}
		return 0, false, true
	}
	inVal, inFound, inValid := readInt("prompt_tokens", "input_tokens", "InputTokens", "PromptTokens")
	outVal, outFound, outValid := readInt("completion_tokens", "output_tokens", "OutputTokens", "CompletionTokens")
	totVal, totFound, totValid := readInt("total_tokens", "TotalTokens", "UsedCount", "used_count")
	if !inValid || !outValid || !totValid || (!inFound && !outFound && !totFound) {
		return Usage{}, false
	}
	if !totFound || (totVal == 0 && (inVal > 0 || outVal > 0)) {
		totVal = inVal + outVal
	}
	return Usage{
		InputTokens:  inVal,
		OutputTokens: outVal,
		TotalTokens:  totVal,
		Known:        true,
	}, true
}

// applyVendorUsage 在供应商流事件携带有效用量时更新本轮计量结果。
func applyVendorUsage(dst *Usage, candidates ...json.RawMessage) {
	if dst == nil {
		return
	}
	for _, raw := range candidates {
		if u, ok := parseUsagePayload(raw); ok {
			*dst = u
			return
		}
	}
}

// NewHTTPDriver 使用调用方提供的受控出站传输，可为隔离的私有化供应商限定目的网络。
func NewHTTPDriver(client *http.Client) Driver { return newDriver(client) }
