package identity

import (
	"strings"
	"testing"

	km "github.com/go-kratos/kratos/v3/metadata"
	"github.com/zhixingdx/public/api/apicommon/v1"
	"google.golang.org/grpc/metadata"
)

func TestAuthCodeCaller(t *testing.T) {
	token := strings.Repeat("a", 32)
	memberToken := strings.Repeat("b", 32)
	safeToken := strings.Repeat("c", 32)
	tokens := AuthCodeTokens{
		"base-user":     token,
		"shared-member": memberToken,
		"base-safe":     safeToken,
	}
	if err := tokens.Validate(); err != nil {
		t.Fatalf("expected valid tokens including shared-member: %v", err)
	}
	for _, tc := range []struct {
		service string
		secret  string
	}{
		{service: "base-user", secret: token},
		{service: "shared-member", secret: memberToken},
	} {
		for _, action := range []string{"login", "register", "reset-password"} {
			call := &apicommon.BizCall{Service: tc.service, Action: action}
			ctx := metadata.NewIncomingContext(t.Context(), metadata.Pairs("authorization", "Bearer "+tc.secret))
			actor, err := tokens.CodeActor(ctx, call, call.Service)
			if err != nil || actor != (Actor{Type: "service", ID: tc.service}) {
				t.Fatalf("unexpected actor for %s/%s: %v (%+v)", tc.service, action, err, actor)
			}
			for _, hdr := range []string{"x-md-global-user-id", "x-md-global-member-id", "x-md-global-staff-id"} {
				malformed := km.NewServerContext(ctx, km.Metadata{hdr: {"one", "two"}})
				if _, err = tokens.CodeActor(malformed, call, call.Service); err == nil {
					t.Fatalf("invalid person context %s must not fall back to a service", hdr)
				}
			}
			duplicate := metadata.NewIncomingContext(t.Context(), metadata.Pairs("authorization", "Bearer "+tc.secret, "authorization", "Bearer "+tc.secret))
			if _, err = tokens.CodeActor(duplicate, call, call.Service); err == nil {
				t.Fatal("duplicate credentials accepted")
			}
		}
	}

	// 已登录成员走 bind / bound-phone 时按可信成员身份归属，不依赖也不降级到服务凭据。
	for _, action := range []string{"bind", "bound-phone"} {
		call := &apicommon.BizCall{Service: "shared-member", Action: action}
		memberCtx := km.NewServerContext(t.Context(), km.Metadata{"x-md-global-member-id": {"m_1001"}})
		actor, err := tokens.CodeActor(memberCtx, call, call.Service)
		if err != nil || actor != (Actor{Type: "member", ID: "m_1001"}) {
			t.Fatalf("unexpected member actor for %s: %v (%+v)", action, err, actor)
		}
		anonWithToken := metadata.NewIncomingContext(t.Context(), metadata.Pairs("authorization", "Bearer "+memberToken))
		if _, err = tokens.CodeActor(anonWithToken, call, call.Service); err == nil {
			t.Fatalf("service credential must not authorize non-prelogin action %s", action)
		}
	}

	if err := (AuthCodeTokens{"base-user": token, "base-safe": token}).Validate(); err == nil {
		t.Fatal("reused credential accepted")
	}
}
