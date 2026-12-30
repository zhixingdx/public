package authclient

import (
	"context"
	"net/url"
	"strings"

	auth "github.com/zhixingdx/public/api/base/auth/v1"
	"github.com/zhixingdx/public/pkg/thirdlogin"
)

// SetOAuthEndpoints 将三个目录声明的标准 OAuth 端点统一投影到 Auth 的策略。
// 配置完整 URL 时允许授权、令牌和用户信息服务使用不同的域名。
func SetOAuthEndpoints(p *auth.FederationPolicy, base, authorize, token, userInfo, method string) {
	p.AuthorizationUrl = FederationEndpoint(base, authorize)
	p.TokenUrl = FederationEndpoint(base, token)
	p.UserInfoUrl = FederationEndpoint(base, userInfo)
	p.UserInfoMethod = strings.ToUpper(method)
}

// FederationRef 只定位本工作负载目录内的认证源。主名与目录由 Auth 从 mTLS 获取。
func FederationRef(tenant, provider, client, revision string) *auth.FederationRef {
	return &auth.FederationRef{TenantId: tenant, Provider: provider, ClientId: client, Revision: revision}
}

// 管理写入使用独立连接版本。只回传可落入目录的随机引用。
func (d *Directory) SaveFederation(ctx context.Context, ref *auth.FederationRef, p *auth.FederationPolicy, secret string, enabled bool) (string, error) {
	if d == nil || d.Remote == nil || ref == nil || thirdlogin.ValidateReference(ref.Revision) != nil {
		return "", thirdlogin.ErrProvider
	}
	raw := []byte(secret)
	defer clear(raw)
	reply, err := d.Remote.SaveFederationConnection(ctx, &auth.SaveFederationConnectionRequest{Connection: ref, Policy: p, Secret: raw, Enabled: enabled})
	if err != nil {
		return "", err
	}
	if reply.GetRevision() == "" || thirdlogin.ValidateReference(reply.GetRevision()) != nil || reply.Enabled != enabled {
		return "", thirdlogin.ErrProvider
	}
	return reply.Revision, nil
}

// SetFederationEnabled 调整目录中指定联合身份的可用状态。
func (d *Directory) SetFederationEnabled(ctx context.Context, ref *auth.FederationRef, enabled, remove bool) error {
	if d == nil || d.Remote == nil || ref.GetRevision() == "" || thirdlogin.ValidateReference(ref.Revision) != nil {
		return thirdlogin.ErrProvider
	}
	if enabled {
		if remove {
			return thirdlogin.ErrProvider
		}
		_, err := d.SaveFederation(ctx, ref, nil, "", true)
		return err
	}
	_, err := d.Remote.DisableFederationConnection(ctx, &auth.DisableFederationConnectionRequest{Connection: ref, Remove: remove})
	return err
}

// federationRequest 将目录账号及外部来源约束组装为联邦请求。
func federationRequest(c thirdlogin.Context, ref, redirect string) *auth.FederationRequest {
	return &auth.FederationRequest{Connection: FederationRef(c.TenantID, c.Provider, c.ClientID, ref), Realm: c.Realm, DeviceId: c.DeviceID, Purpose: c.Purpose, ActorId: c.ActorID, RedirectUri: redirect}
}

// BeginFederation 发起与当前目录关联的联合身份认证。
func (d *Directory) BeginFederation(ctx context.Context, c thirdlogin.Context, ref, redirect string) (*auth.BeginFederationResponse, error) {
	if d == nil || d.Remote == nil || ref == "" || thirdlogin.ValidateReference(ref) != nil {
		return nil, thirdlogin.ErrProvider
	}
	req := federationRequest(c, ref, redirect)
	return d.Remote.BeginFederation(ctx, &auth.BeginFederationRequest{Connection: req.Connection, Realm: req.Realm, DeviceId: req.DeviceId, Purpose: req.Purpose, ActorId: req.ActorId, RedirectUri: redirect})
}

// CompleteFederation 将回调结果交认证服务核实并完成本次登录。
func (d *Directory) CompleteFederation(ctx context.Context, c thirdlogin.Context, ref, redirect, state, code string) (*auth.CompleteFederationResponse, error) {
	if d == nil || d.Remote == nil || ref == "" || thirdlogin.ValidateReference(ref) != nil {
		return nil, thirdlogin.ErrProvider
	}
	result, err := d.Remote.CompleteFederation(ctx, &auth.CompleteFederationRequest{Request: federationRequest(c, ref, redirect), State: state, Code: code})
	if err != nil {
		return nil, err
	}
	if result.GetSubject() == "" || result.Issuer != c.Issuer || c.Purpose == "login" && (result.OperationId == "" || !result.GetVerifiedAt().IsValid() || result.GetVerifiedAt().AsTime().Unix() <= 0) {
		return nil, thirdlogin.ErrProvider
	}
	return result, nil
}

// FederationEndpoint 将目录管理参数转换为固定端点。授权参数、密钥及 PKCE 只由 Auth 填充。
func FederationEndpoint(base, endpoint string) string {
	if endpoint == "" {
		return ""
	}
	raw, _, _ := strings.Cut(endpoint, "?")
	if u, err := url.Parse(raw); err == nil && u.IsAbs() {
		return raw
	}
	return strings.TrimRight(base, "/") + "/" + strings.TrimLeft(raw, "/")
}
