package identity

import (
	"net/http"

	kerrors "github.com/go-kratos/kratos/v3/errors"
)

const factorRequired = "SECOND_FACTOR_REQUIRED"

// SecondFactorRequired 只用于口令已通过、已启用动态码且尚未提供证明的登录请求，没有会话或临时令牌。
func SecondFactorRequired() *kerrors.Error {
	return kerrors.Forbidden(factorRequired, "请填写动态码或恢复码")
}

// IsSecondFactorRequired 仅认受信认证服务返回的结构化原因，不能把普通拒绝解释为口令已通过。
func IsSecondFactorRequired(err error) bool {
	e := kerrors.FromError(err)
	return e != nil && e.Code == http.StatusForbidden && e.Reason == factorRequired
}
