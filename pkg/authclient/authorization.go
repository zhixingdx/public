package authclient

import (
	"context"
	"slices"

	auth "github.com/zhixingdx/public/api/base/auth/v1"
)

// DescribeAuthorization 仅接受已由目录核验的本人会话。
func (f *Factors) DescribeAuthorization(ctx context.Context, q *auth.PortalAuthorizationRequest) (*auth.AuthorizationPrompt, error) {
	r, err := f.directory.Remote.DescribeAuthorization(ctx, &auth.DescribeAuthorizationRequest{Session: f.ref(), Prompt: q})
	if err != nil {
		return nil, err
	}
	return &auth.AuthorizationPrompt{Issuer: r.GetIssuer(), ClientId: r.GetClientId(), ClientName: r.GetClientName(), RedirectUri: r.GetRedirectUri(), Scopes: r.GetScopes(), ExpiresAt: r.GetExpiresAt(), RequiredAcr: r.GetRequiredAcr(), StepUpRequired: r.GetStepUpRequired(), PassportExchange: r.GetPassportExchange(), PassportSourceClients: slices.Clone(r.GetPassportSourceClients())}, nil
}

// DecideAuthorization 将授权决定提交给对应账号目录的认证服务。
func (f *Factors) DecideAuthorization(ctx context.Context, q *auth.PortalAuthorizationDecision, profile *auth.AuthorizedProfile) (*auth.AuthorizationContinue, error) {
	return f.DecideForDirectory(ctx, q, profile, "")
}

// DecideForDirectory 仅由目录传入从已验证业务关联读取的通行证 ID。
func (f *Factors) DecideForDirectory(ctx context.Context, q *auth.PortalAuthorizationDecision, profile *auth.AuthorizedProfile, passportID string) (*auth.AuthorizationContinue, error) {
	if !q.GetApproved() {
		passportID = ""
	}
	if !q.GetApproved() || !slices.Contains(q.GetScopes(), "profile") {
		profile = nil
	}
	r, err := f.directory.Remote.DecideAuthorization(ctx, &auth.DecideAuthorizationRequest{Session: f.ref(), Decision: q, Profile: profile, PassportAccountId: passportID})
	if err != nil {
		return nil, err
	}
	return &auth.AuthorizationContinue{RedirectUri: r.GetRedirectUri(), DeviceComplete: r.GetDeviceComplete()}, nil
}

// ResolveDeviceAuthorization 按当前目录和设备上下文解析设备授权。
func (f *Factors) ResolveDeviceAuthorization(ctx context.Context, q *auth.PortalDeviceAuthorization) (*auth.PortalAuthorizationRequest, error) {
	r, err := f.directory.Remote.ResolveDeviceAuthorization(ctx, &auth.ResolveDeviceAuthorizationRequest{Session: f.ref(), Request: q})
	if err != nil {
		return nil, err
	}
	return &auth.PortalAuthorizationRequest{Challenge: r.GetChallenge()}, nil
}
