package lang

import (
	"context"
	"errors"

	kerrors "github.com/go-kratos/kratos/v3/errors"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"github.com/zhixingdx/public/api/fault"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/status"
)

// FaultFactory 构造带 HTTP/gRPC 状态分类的 Kratos 错误。
type FaultFactory func(format string, a ...any) *kerrors.Error

// FaultCatalog 指向单个服务的四语种消息映射表，支持单点注册四语种译文并复用部署覆盖。
type FaultCatalog struct {
	En     map[MsgKey]*i18n.Message
	Zh     map[MsgKey]*i18n.Message
	ZhHant map[MsgKey]*i18n.Message
	Ru     map[MsgKey]*i18n.Message
}

// FaultDefinition 将消息键与 Kratos 错误分类器绑定，免去逐个编写 Get*Msg 胶水函数。
type FaultDefinition struct {
	Key      MsgKey
	Classify FaultFactory
}

type faultDetail struct {
	key    MsgKey
	params map[string]any
}

func (d faultDetail) Error() string { return d.key.String() }

// Define 在目录中注册四语种译文并返回可复用的领域错误定义。
func (c FaultCatalog) Define(id string, classify FaultFactory, en, zh, hant, ru string) FaultDefinition {
	key := MsgKey(id)
	if c.En != nil {
		c.En[key] = &i18n.Message{ID: id, Other: en}
	}
	if c.Zh != nil {
		c.Zh[key] = &i18n.Message{ID: id, Other: zh}
	}
	if c.ZhHant != nil {
		c.ZhHant[key] = &i18n.Message{ID: id, Other: hant}
	}
	if c.Ru != nil {
		c.Ru[key] = &i18n.Message{ID: id, Other: ru}
	}
	return FaultDefinition{Key: key, Classify: classify}
}

// Err 构造不带模板参数的可分类领域错误。
func (d FaultDefinition) Err() *kerrors.Error { return d.With(nil) }

// With 构造携带模板参数的可分类领域错误。
func (d FaultDefinition) With(params map[string]any) *kerrors.Error {
	return d.Classify("%s", d.Key).WithCause(faultDetail{key: d.Key, params: params})
}

// ExtractFaultDetail 提取由 FaultDefinition 构造的消息键与模板参数。
func ExtractFaultDetail(err error) (MsgKey, map[string]any, bool) {
	var classified *kerrors.Error
	if !errors.As(err, &classified) {
		return "", nil, false
	}
	detail, ok := errors.AsType[faultDetail](classified.Unwrap())
	if !ok {
		return "", nil, false
	}
	return detail.key, detail.params, true
}

// LocalizeOrSanitizeError 在出口统一执行领域错误翻译、下游 gRPC 调试文本剥离与未分类内部错误兜底。
func LocalizeOrSanitizeError(
	ctx context.Context,
	err error,
	commonLang *CommonLang,
	localizeKey func(context.Context, MsgKey, map[string]any) string,
) error {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var classified *kerrors.Error
	if errors.As(err, &classified) {
		if localizeKey != nil {
			if detail, ok := errors.AsType[faultDetail](classified.Unwrap()); ok {
				cloned := kerrors.Clone(classified)
				cloned.Message = localizeKey(ctx, detail.key, detail.params)
				return cloned
			}
		}
		return classified
	}
	fallbackMsg := "Request error"
	if commonLang != nil {
		fallbackMsg = commonLang.GetRequestErrorMsg(ctx)
	}
	if remote, ok := status.FromError(err); ok {
		safe := status.New(remote.Code(), fallbackMsg)
		for _, detail := range remote.Details() {
			if info, ok := detail.(*errdetails.ErrorInfo); ok {
				if withInfo, attachErr := safe.WithDetails(info); attachErr == nil {
					safe = withInfo
				}
			}
		}
		return safe.Err()
	}
	return fault.ErrorInternalServerError("%s", fallbackMsg)
}
