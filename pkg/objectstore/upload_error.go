package objectstore

import (
	"net/http"

	kerrors "github.com/go-kratos/kratos/v3/errors"
	"github.com/zhixingdx/public/api/fault"
)

// UploadFault 仅识别受信上传服务声明的业务错误。Kratos 经 gRPC 传输 413、422 时
// 会映射成 Unknown，反序列化后为 500，但 ErrorInfo 仍保留原本的标准原因码。
// 未知错误仍交给调用方原有的脱敏与降级策略，不解析上游自由文本。
func UploadFault(err error) (*kerrors.Error, bool) {
	if err == nil {
		return nil, false
	}
	e := kerrors.FromError(err)
	switch e.Reason {
	case fault.ErrorReason_PAYLOAD_TOO_LARGE.String(), fault.ErrorReason_UNPROCESSABLE_ENTITY.String():
		want := int32(http.StatusUnprocessableEntity)
		if e.Reason == fault.ErrorReason_PAYLOAD_TOO_LARGE.String() {
			want = http.StatusRequestEntityTooLarge
		}
		if e.Code == http.StatusInternalServerError {
			out := kerrors.Clone(e)
			out.Code = want
			return out, true
		}
		return e, e.Code == want
	}
	if fault.IsBadRequest(e) || fault.IsForbidden(e) || fault.IsConflict(e) || fault.IsTooManyRequests(e) || fault.IsServiceUnavailable(e) {
		return e, true
	}
	return nil, false
}

// NormalizeUploadError 用于签发、确认的 gRPC 出口，保留可识别的 HTTP 状态和本地化消息。
func NormalizeUploadError(err error) error {
	if e, ok := UploadFault(err); ok {
		return e
	}
	return err
}
