package preference

import (
	"context"
	"errors"
	"strconv"

	"github.com/go-kratos/kratos/v3/transport"
	"github.com/zhixingdx/public/api/fault"
	"github.com/zhixingdx/public/pkg/lang"
)

// ClientError 统一三个账号目录的偏好错误出口，不向客户端透出存储或安全服务的原始错误。
func ClientError(ctx context.Context, l *lang.CommonLang, err error) error {
	if limit, ok := errors.AsType[*CreateRateLimit](err); ok {
		seconds := max(limit.RetryAfterSeconds, 1)
		retry := strconv.FormatUint(uint64(seconds), 10)
		if tr, ok := transport.FromServerContext(ctx); ok && tr.Kind() == transport.KindHTTP {
			tr.ReplyHeader().Set("Retry-After", retry)
		}
		return fault.ErrorTooManyRequests("%s", l.GetPreferenceCreateLimitMsg(ctx, seconds)).
			WithMetadata(map[string]string{"retryAfter": retry})
	}
	switch {
	case errors.Is(err, ErrInvalid):
		return fault.ErrorBadRequest("%s", l.GetParameterErrorMsg(ctx))
	case errors.Is(err, ErrForbidden):
		return fault.ErrorForbidden("%s", l.GetNoPermissionMsg(ctx))
	case errors.Is(err, ErrConflict):
		return fault.ErrorConflict("%s", l.GetVersionedResourceConflictMsg(ctx))
	default:
		return fault.ErrorServiceUnavailable("%s", l.GetDataErrorMsg(ctx))
	}
}
