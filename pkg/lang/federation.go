package lang

import (
	"context"

	kerrors "github.com/go-kratos/kratos/v3/errors"
	"github.com/zhixingdx/public/api/fault"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var (
	federationCatalog    = FaultCatalog{En: dfMsgMap, Zh: zhMsgMap, ZhHant: zhHKMsgMap, Ru: ruMsgMap}
	authorizationInvalid = federationCatalog.Define("federation_authorization_invalid", fault.ErrorBadRequest,
		"Authorization is invalid or has expired. Start sign-in again.", "授权无效或已过期，请重新发起登录",
		"授權無效或已過期，請重新發起登入", "Авторизация недействительна или истекла. Начните вход заново.")
	federationUnavailable = federationCatalog.Define("federation_unavailable", fault.ErrorServiceUnavailable,
		"Third-party sign-in is temporarily unavailable. Try again later.", "第三方登录服务暂不可用，请稍后重试",
		"第三方登入服務暫時無法使用，請稍後再試", "Вход через сторонний сервис временно недоступен. Повторите попытку позже.")
)

// FederationCallbackError 为通行证和员工回调统一投影受信 RPC 分类，不转发上游错误文本和元数据。
func (c *CommonLang) FederationCallbackError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if status.Code(err) == codes.Unauthenticated {
		return kerrors.BadRequest("FEDERATION_AUTHORIZATION_INVALID", c.getMsg(ctx, authorizationInvalid.Key, nil))
	}
	return kerrors.ServiceUnavailable("FEDERATION_UNAVAILABLE", c.getMsg(ctx, federationUnavailable.Key, nil))
}
