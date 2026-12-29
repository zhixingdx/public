package authclient

import (
	"context"
	"errors"
	"time"

	auth "github.com/zhixingdx/public/api/base/auth/v1"
	"github.com/zhixingdx/public/pkg/authaccess"
	"github.com/zhixingdx/public/pkg/identity"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type sessionRPC interface {
	InspectSession(context.Context, *auth.InspectSessionRequest, ...grpc.CallOption) (*auth.InspectSessionResponse, error)
	RotateSession(context.Context, *auth.RotateSessionRequest, ...grpc.CallOption) (*auth.RotateSessionResponse, error)
	CloseSession(context.Context, *auth.CloseSessionRequest, ...grpc.CallOption) (*auth.CloseSessionResponse, error)
}

// SessionReply 由同一次内部登录或续期返回，不能以公开参数组装。
type SessionReply interface {
	GetToken() string
	GetAccessToken() string
	GetAccessExpiresAt() *timestamppb.Timestamp
	GetFamilyId() string
	GetAccount() *auth.AccountRef
	GetAuthenticatedAt() *timestamppb.Timestamp
	GetExpiresAt() *timestamppb.Timestamp
	GetSubjectVersion() uint64
	GetAuthenticationMethod() string
}

// Tokens 不直接序列化。仅将 Access 投影至业务响应，Handle 经独立安全通道交付。
type Tokens struct {
	Access          string `json:"-"`
	Handle          string `json:"-"`
	AccessExpiresAt int64
	ExpiresAt       int64
}

// String 输出诊断摘要时隐藏访问凭证与刷新句柄。
func (Tokens) String() string { return "[目录会话]" }

// GoString 屏蔽调试格式中可能输出的会话材料。
func (Tokens) GoString() string { return "[目录会话]" }

type Sessions struct {
	vault  *SessionVault
	verify *authaccess.Verifier
	remote sessionRPC
}

// sessionError 将远端会话失败转换为目录可处理的错误。
func sessionError(err error) error {
	switch status.Code(err) {
	case codes.Unauthenticated, codes.PermissionDenied, codes.NotFound, codes.InvalidArgument:
		return ErrSessionExpired
	default:
		return ErrSessionStorage
	}
}

// matches 核对访问声明与本地授权的主体和代次。
func matches(c authaccess.Claims, b SessionBinding, r SessionReply) bool {
	a := r.GetAccount()
	return a.GetTenantId() == b.TenantID && c.TenantID == b.TenantID && a.GetAccountId() == c.AccountID && a.GetGeneration() == c.Generation &&
		r.GetFamilyId() == c.FamilyID && r.GetSubjectVersion() == c.SubjectVersion && r.GetAuthenticationMethod() == c.AuthenticationMethod &&
		sameInstant(r.GetAuthenticatedAt(), c.AuthenticatedAt) && sameInstant(r.GetExpiresAt(), c.SessionExpiresAt)
}

// issuedGrant 从签发响应构造内部授权记录。
func issuedGrant(c authaccess.Claims, ref string) Grant {
	return Grant{Reference: ref, FamilyID: c.FamilyID, AccountID: c.AccountID, Generation: c.Generation, SubjectVersion: c.SubjectVersion, AuthenticatedAt: c.AuthenticatedAt.Unix(), ExpiresAt: c.SessionExpiresAt.Unix()}
}

// issued 校验远端签发结果与当前设备及目录的一致性。
func (s *Sessions) issued(b SessionBinding, r SessionReply) (Tokens, Grant, error) {
	if r == nil {
		return Tokens{}, Grant{}, ErrSessionStorage
	}
	claims, err := s.verify.Verify(r.GetAccessToken(), b.DeviceID, time.Now())
	if err != nil || !matches(claims, b, r) || !sameInstant(r.GetAccessExpiresAt(), claims.ExpiresAt) || r.GetToken() == r.GetAccessToken() {
		return Tokens{}, Grant{}, ErrSessionStorage
	}
	g := issuedGrant(claims, r.GetToken())
	if !g.valid() {
		return Tokens{}, Grant{}, ErrSessionStorage
	}
	return Tokens{Access: r.GetAccessToken(), AccessExpiresAt: claims.ExpiresAt.Unix(), ExpiresAt: g.ExpiresAt}, g, nil
}

// close 通知认证服务关闭对应的会话族。
func (s *Sessions) close(ctx context.Context, b SessionBinding, ref string) error {
	if ref == "" {
		return ErrSessionExpired
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	result, err := s.remote.CloseSession(cleanup, &auth.CloseSessionRequest{Token: ref, DeviceId: b.DeviceID})
	if err != nil {
		return sessionError(err)
	}
	if !result.GetRevoked() {
		return ErrSessionStorage
	}
	return nil
}

// Accept 由目录在风控结算与业务复核后调用。不能交付的会话应立即关闭。
func (s *Sessions) Accept(ctx context.Context, b SessionBinding, r SessionReply) (Tokens, error) {
	return s.AcceptWithSource(ctx, b, r, LoginSource{})
}

// AcceptWithSource 仅供通行证确认联合登录三元组后调用，目录元数据保存在加密记录中。
func (s *Sessions) AcceptWithSource(ctx context.Context, b SessionBinding, r SessionReply, source LoginSource) (Tokens, error) {
	t, g, err := s.issued(b, r)
	if err == nil && source != (LoginSource{}) {
		if s.vault.cookie.Domain != identity.Passport || !source.valid() || (r.GetAuthenticationMethod() != "federated" && r.GetAuthenticationMethod() != "federated_totp" && r.GetAuthenticationMethod() != "federated_recovery") {
			err = ErrSessionStorage
		} else {
			g.Source = source
		}
	}
	if err == nil {
		t.Handle, err = s.vault.Create(ctx, b, g)
	}
	if err != nil {
		if r != nil && r.GetToken() != "" {
			if e := s.close(ctx, b, r.GetToken()); e != nil {
				return Tokens{}, errors.Join(err, e)
			}
		}
		return Tokens{}, err
	}
	return t, nil
}

// Resolve 先在目录本地验签并检查设备及租户，再由 Auth 复核族和当前版本。
// 网络中断时拒绝放行，调用者仍须检查当前账号代次、启停、身份和业务授权。
func (s *Sessions) Resolve(ctx context.Context, b SessionBinding, access string) (authaccess.Claims, Grant, error) {
	c, g, err := s.lookup(ctx, b, access, false)
	if err != nil {
		return authaccess.Claims{}, Grant{}, err
	}
	r, err := s.remote.InspectSession(ctx, &auth.InspectSessionRequest{Token: g.Reference, DeviceId: b.DeviceID})
	if err != nil {
		return authaccess.Claims{}, Grant{}, sessionError(err)
	}
	if !matches(c, b, r) || r.GetToken() != "" || r.GetAccessToken() != "" || r.GetAccessExpiresAt() != nil || !time.Now().Before(c.ExpiresAt) {
		return authaccess.Claims{}, Grant{}, ErrSessionExpired
	}
	return c, g, nil
}

// lookup 验证访问凭证后按调用目的读取或消费本地记录。
func (s *Sessions) lookup(ctx context.Context, b SessionBinding, access string, take bool) (authaccess.Claims, Grant, error) {
	c, err := s.verify.Verify(access, b.DeviceID, time.Now())
	if err != nil || c.TenantID != b.TenantID {
		return authaccess.Claims{}, Grant{}, ErrSessionExpired
	}
	g, err := s.vault.lookup(ctx, b, c.FamilyID, take)
	if err != nil {
		return authaccess.Claims{}, Grant{}, err
	}
	want := issuedGrant(c, g.Reference)
	want.Source = g.Source
	if g != want {
		return authaccess.Claims{}, Grant{}, ErrSessionExpired
	}
	return c, g, nil
}

// Renew 先占用原句柄，再要求业务目录核对当前账号及准入；授权范围不可变。
// 调用开始后无论哪一端失败，都不再尝试重放原内部引用。
func (s *Sessions) Renew(ctx context.Context, b SessionBinding, handle string, admit func(context.Context, Grant) error) (Tokens, error) {
	if admit == nil {
		return Tokens{}, ErrSessionStorage
	}
	var prior Grant
	var out Tokens
	next, err := s.vault.Rotate(ctx, b, handle, func(ctx context.Context, g Grant) (string, error) {
		prior = g
		if e := admit(ctx, g); e != nil {
			return "", e
		}
		r, e := s.remote.RotateSession(ctx, &auth.RotateSessionRequest{Token: g.Reference, DeviceId: b.DeviceID})
		if e != nil {
			return "", sessionError(e)
		}
		t, updated, e := s.issued(b, r)
		if e != nil {
			return "", e
		}
		g.Reference = updated.Reference
		updated.Source = g.Source
		if g != updated {
			return "", ErrSessionExpired
		}
		out = t
		return updated.Reference, nil
	})
	if err != nil {
		if prior.Reference != "" {
			if e := s.close(ctx, b, prior.Reference); e != nil {
				return Tokens{}, errors.Join(err, e)
			}
		}
		return Tokens{}, err
	}
	out.Handle = next
	return out, nil
}

// Logout 清理本地授权并关闭远端会话。
func (s *Sessions) Logout(ctx context.Context, b SessionBinding, handle string) error {
	g, err := s.vault.Take(ctx, b, handle)
	if err != nil {
		return err
	}
	return s.close(ctx, b, g.Reference)
}

// LogoutAccess 仅接受当前设备可用的第一方访问凭证，退出后本地不可再续期。
func (s *Sessions) LogoutAccess(ctx context.Context, b SessionBinding, access string) error {
	_, g, err := s.lookup(ctx, b, access, true)
	if err != nil {
		return err
	}
	return s.close(ctx, b, g.Reference)
}

// sameInstant 按完整精度复核签发结果，拒绝遗漏、越界及被截断后才相同的声明。
func sameInstant(v *timestamppb.Timestamp, expected time.Time) bool {
	return v.IsValid() && v.AsTime().Equal(expected)
}
