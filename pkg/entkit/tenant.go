package entkit

import (
	"context"

	"github.com/zhixingdx/public/api/fault"
	"github.com/zhixingdx/public/pkg/lang"
	"github.com/zhixingdx/public/pkg/middleware/meta"
)

// TenantID 保留缺失、空值及非法租户的原始错误语义，读取范围不接受请求正文覆盖。
func TenantID(ctx context.Context, l *lang.CommonLang) (string, error) {
	id, err := meta.GetValue(ctx, "tenantID")
	if err != nil {
		return "", l.HandleMetadataError(ctx, err)
	}
	if id == "" {
		return "", fault.ErrorBadRequest("%s", l.GetMissingMetadataMsg(ctx, "tenantID"))
	}
	if _, err := meta.GetTenantID(ctx); err != nil {
		return "", fault.ErrorBadRequest("%s", l.GetParameterErrorMsg(ctx))
	}
	return id, nil
}
