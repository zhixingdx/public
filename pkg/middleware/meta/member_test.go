package meta

import (
	"context"
	"testing"

	"github.com/go-kratos/kratos/v3/metadata"
	"github.com/stretchr/testify/require"
)

func TestMemberAndIdentityMetadata(t *testing.T) {
	ctx := context.Background()
	_, err := GetRequiredMemberID(ctx)
	require.Error(t, err)

	ctx = SetMemberID(ctx, "m-1001")
	ctx = SetIdentity(ctx, "rider")

	mid, kErr := GetMemberID(ctx)
	require.Nil(t, kErr)
	require.Equal(t, "m-1001", mid)

	reqMid, rErr := GetRequiredMemberID(ctx)
	require.NoError(t, rErr)
	require.Equal(t, "m-1001", reqMid)

	ident, iErr := GetIdentity(ctx)
	require.Nil(t, iErr)
	require.Equal(t, "rider", ident)

	dupCtx := metadata.NewServerContext(context.Background(), metadata.Metadata{
		MemberIDHeader: {"m-1", "m-2"},
	})
	_, rErr = GetRequiredMemberID(dupCtx)
	require.Error(t, rErr)
}
