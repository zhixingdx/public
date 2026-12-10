package identity

import (
	"context"
	"strings"
	"testing"

	"github.com/go-kratos/kratos/v3/metadata"
	"github.com/stretchr/testify/require"
)

func TestFromContextRejectsMalformedHumanIdentity(t *testing.T) {
	for _, ids := range [][]string{{""}, {" staff"}, {"a", "b"}, {strings.Repeat("x", 64)}} {
		ctx := metadata.NewServerContext(context.Background(), metadata.Metadata{
			"x-md-global-user-id":  {"valid-user"},
			"x-md-global-staff-id": ids,
		})
		_, err := FromContext(ctx)
		require.ErrorIs(t, err, ErrPersonRequired)
	}
}

func TestFromContextMemberAndPrecedence(t *testing.T) {
	ctx := metadata.NewServerContext(context.Background(), metadata.Metadata{
		"x-md-global-member-id": {"member-101"},
	})
	actor, err := FromContext(ctx)
	require.NoError(t, err)
	require.Equal(t, Actor{Type: "member", ID: "member-101"}, actor)

	// 同时存在时 staff 优先于 member 与 user。
	ctxBoth := metadata.NewServerContext(context.Background(), metadata.Metadata{
		"x-md-global-user-id":   {"user-1"},
		"x-md-global-member-id": {"member-101"},
		"x-md-global-staff-id":  {"staff-9"},
	})
	actor, err = FromContext(ctxBoth)
	require.NoError(t, err)
	require.Equal(t, Actor{Type: "staff", ID: "staff-9"}, actor)
	require.Contains(t, ActorType("").Values(), string(ActorTypeMember))
}
