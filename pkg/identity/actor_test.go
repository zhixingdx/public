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
