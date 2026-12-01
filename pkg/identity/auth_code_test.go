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
	tokens := AuthCodeTokens{"base-user": token}
	for _, action := range []string{"login", "register", "reset-password"} {
		call := &apicommon.BizCall{Service: "base-user", Action: action}
		ctx := metadata.NewIncomingContext(t.Context(), metadata.Pairs("authorization", "Bearer "+token))
		actor, err := tokens.CodeActor(ctx, call, call.Service)
		if err != nil || actor != (Actor{Type: "service", ID: "base-user"}) {
			t.Fatalf("unexpected actor for %s: %v", action, err)
		}
		malformed := km.NewServerContext(ctx, km.Metadata{"x-md-global-user-id": {"one", "two"}})
		if _, err = tokens.CodeActor(malformed, call, call.Service); err == nil {
			t.Fatal("invalid person context must not fall back to a service")
		}
		duplicate := metadata.NewIncomingContext(t.Context(), metadata.Pairs("authorization", "Bearer "+token, "authorization", "Bearer "+token))
		if _, err = tokens.CodeActor(duplicate, call, call.Service); err == nil {
			t.Fatal("duplicate credentials accepted")
		}
	}
	if err := (AuthCodeTokens{"base-user": token, "base-safe": token}).Validate(); err == nil {
		t.Fatal("reused credential accepted")
	}
}
