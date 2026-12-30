package authclient

import (
	"context"
	"time"

	kh "github.com/go-kratos/kratos/v3/transport/http"
	auth "github.com/zhixingdx/public/api/base/auth/v1"
)

// Factors 仅供目录在本次请求已核对本域准入后调用。内部引用不出服务端。
type Factors struct {
	directory *Directory
	binding   SessionBinding
	grant     Grant
}

// Factors 先核验当前会话，再返回仅绑定该账号的因子操作入口。
func (d *Directory) Factors(ctx context.Context, b SessionBinding, access string) (*Factors, error) {
	if d == nil || d.Sessions == nil || d.Remote == nil {
		return nil, ErrSessionStorage
	}
	_, g, err := d.Sessions.Resolve(ctx, b, access)
	if err != nil {
		return nil, err
	}
	return &Factors{directory: d, binding: b, grant: g}, nil
}

// Account 从已验证会话提取当前账号引用。
func (f *Factors) Account() *auth.AccountRef {
	return &auth.AccountRef{TenantId: f.binding.TenantID, AccountId: f.grant.AccountID}
}

// ref 为本人安全设置操作构造认证会话引用。
func (f *Factors) ref() *auth.SessionReference {
	return &auth.SessionReference{Token: f.grant.Reference, DeviceId: f.binding.DeviceID}
}

// GetSecuritySummary 按当前账号查询安全设置摘要。
func (f *Factors) GetSecuritySummary(ctx context.Context) (*auth.SecuritySummary, error) {
	r, _ := kh.RequestFromServerContext(ctx)
	reply, err := f.directory.Remote.GetSecuritySummary(ctx, &auth.GetSecuritySummaryRequest{
		Token: f.grant.Reference, DeviceId: f.binding.DeviceID, Origin: securityOrigin(r),
	})
	if err != nil {
		return nil, err
	}
	if reply.GetSubjectVersion() != f.grant.SubjectVersion {
		return nil, ErrSessionExpired
	}
	return &auth.SecuritySummary{SubjectVersion: reply.GetSubjectVersion(), HasPassword: reply.GetHasPassword(), TotpEnabled: reply.GetTotpEnabled(), RemainingRecoveryCodes: reply.GetRemainingRecoveryCodes(), Passkeys: reply.GetPasskeys(), Devices: reply.GetDevices(), PasskeyAvailable: reply.GetPasskeyAvailable()}, nil
}

// BeginTotpEnrollment 为当前账号发起动态口令绑定。
func (f *Factors) BeginTotpEnrollment(ctx context.Context) (*auth.TotpSetup, error) {
	r, err := f.directory.Remote.BeginTotpEnrollment(ctx, &auth.BeginTotpEnrollmentRequest{Token: f.grant.Reference, DeviceId: f.binding.DeviceID})
	if err != nil {
		return nil, err
	}
	return &auth.TotpSetup{Challenge: r.GetChallenge(), Uri: r.GetUri(), ExpiresAt: r.GetExpiresAt()}, nil
}

// ConfirmTotpEnrollment 提交首次动态口令以确认绑定。
func (f *Factors) ConfirmTotpEnrollment(ctx context.Context, q *auth.PortalProof) (*auth.RecoverySet, error) {
	defer clear(q.GetResponse())
	r, err := f.directory.Remote.ConfirmTotpEnrollment(ctx, &auth.ConfirmTotpEnrollmentRequest{Session: f.ref(), Challenge: q.GetChallenge(), Response: q.GetResponse()})
	if err != nil {
		return nil, err
	}
	return &auth.RecoverySet{Version: r.GetVersion(), Codes: r.GetCodes()}, nil
}

// DisableTotp 按当前会话解除动态口令绑定。
func (f *Factors) DisableTotp(ctx context.Context, q *auth.PortalSecondFactor) (*auth.SecurityVersion, error) {
	r, err := f.directory.Remote.DisableTotp(ctx, &auth.DisableTotpRequest{Session: f.ref(), SecondFactor: q.GetSecondFactor()})
	if err != nil {
		return nil, err
	}
	return &auth.SecurityVersion{Version: r.GetVersion()}, nil
}

// BeginPasskeyEnrollment 为本人设备申请通行密钥注册选项。
func (f *Factors) BeginPasskeyEnrollment(ctx context.Context) (*auth.PublicKeyOptions, error) {
	r, err := f.directory.Remote.BeginPasskeyEnrollment(ctx, &auth.BeginPasskeyEnrollmentRequest{Token: f.grant.Reference, DeviceId: f.binding.DeviceID})
	if err != nil {
		return nil, err
	}
	return &auth.PublicKeyOptions{Challenge: r.GetChallenge(), Options: r.GetOptions(), ExpiresAt: r.GetExpiresAt()}, nil
}

// ConfirmPasskeyEnrollment 将设备注册响应交回认证服务核实。
func (f *Factors) ConfirmPasskeyEnrollment(ctx context.Context, q *auth.PortalProof) (*auth.CredentialHandle, error) {
	defer clear(q.GetResponse())
	r, err := f.directory.Remote.ConfirmPasskeyEnrollment(ctx, &auth.ConfirmPasskeyEnrollmentRequest{Session: f.ref(), Challenge: q.GetChallenge(), Response: q.GetResponse()})
	if err != nil {
		return nil, err
	}
	return &auth.CredentialHandle{Version: r.GetVersion(), CredentialId: r.GetCredentialId()}, nil
}

// RemovePasskey 从本人账号移除指定通行密钥。
func (f *Factors) RemovePasskey(ctx context.Context, q *auth.PortalPasskeyRemoval) (*auth.SecurityVersion, error) {
	r, err := f.directory.Remote.RemovePasskey(ctx, &auth.RemovePasskeyRequest{Session: f.ref(), CredentialId: q.GetCredentialId()})
	if err != nil {
		return nil, err
	}
	return &auth.SecurityVersion{Version: r.GetVersion()}, nil
}

// 设备秘密只写入独立的 HttpOnly Cookie，与续期句柄分开，不能替代口令或二次核验。
func (f *Factors) RememberDevice(ctx context.Context) (*auth.DeviceStatus, error) {
	if _, ok := kh.RequestFromServerContext(ctx); !ok {
		return nil, ErrSessionStorage
	}
	cookie, err := sessionCookie(ctx, f.directory.Sessions.vault.cookie, f.binding.TenantID)
	if err != nil {
		return nil, err
	}
	r, err := f.directory.Remote.RememberDevice(ctx, &auth.RememberDeviceRequest{Token: f.grant.Reference, DeviceId: f.binding.DeviceID})
	if err != nil {
		return nil, err
	}
	cookie.Name += ".device"
	if !r.GetExpiresAt().IsValid() {
		return nil, ErrSessionStorage
	}
	cookie.MaxAge = int(r.GetExpiresAt().AsTime().Unix() - time.Now().Unix())
	cookie.Expires = r.GetExpiresAt().AsTime()
	cookie.Value = r.GetId() + "." + r.GetSecret()
	if cookie.MaxAge <= 0 || r.GetId() == "" || r.GetSecret() == "" || cookie.Valid() != nil {
		return nil, ErrSessionStorage
	}
	kh.SetCookie(ctx, cookie)
	return &auth.DeviceStatus{Trusted: true}, nil
}

// ForgetDevice 撤销本人指定设备的信任记录。
func (f *Factors) ForgetDevice(ctx context.Context, q *auth.PortalDeviceRemoval) (*auth.DeviceStatus, error) {
	r, err := f.directory.Remote.ForgetDevice(ctx, &auth.ForgetDeviceRequest{Session: f.ref(), Id: q.GetId()})
	if err != nil {
		return nil, err
	}
	return &auth.DeviceStatus{Trusted: r.GetTrusted()}, nil
}
