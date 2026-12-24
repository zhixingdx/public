package objectstore

import (
	"errors"
	"testing"

	kerrors "github.com/go-kratos/kratos/v3/errors"
	"github.com/stretchr/testify/require"
	"github.com/zhixingdx/public/api/fault"
)

func TestNormalizeUploadErrorAfterGRPC(t *testing.T) {
	require.NoError(t, NormalizeUploadError(nil))
	for _, declared := range []*kerrors.Error{
		fault.ErrorForbidden("禁止"), fault.ErrorConflict("已变更"), fault.ErrorPayloadTooLarge("文件过大"),
		fault.ErrorUnprocessableEntity("可用额度不足"), fault.ErrorServiceUnavailable("上游不可用"),
		fault.ErrorTooManyRequests("过于频繁"), fault.ErrorBadRequest("文件描述错误"),
	} {
		wire := declared.GRPCStatus().Err()
		got := kerrors.FromError(NormalizeUploadError(wire))
		require.Equal(t, declared.Code, got.Code)
		require.Equal(t, declared.Reason, got.Reason)
		require.Equal(t, declared.Message, got.Message)
	}
	unrecognized := errors.New("UNPROCESSABLE_ENTITY")
	require.ErrorIs(t, NormalizeUploadError(unrecognized), unrecognized)
	mismatch := kerrors.New(403, fault.ErrorReason_UNPROCESSABLE_ENTITY.String(), "")
	_, ok := UploadFault(mismatch)
	require.False(t, ok)
	original := kerrors.New(500, fault.ErrorReason_UNPROCESSABLE_ENTITY.String(), "")
	require.Equal(t, 422, kerrors.Code(NormalizeUploadError(original)))
	require.Equal(t, int32(500), original.Code)
}
