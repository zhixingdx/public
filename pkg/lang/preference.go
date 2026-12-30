package lang

import (
	"context"

	"github.com/zhixingdx/public/api/fault"
)

var preferenceCreateLimit = (FaultCatalog{
	En: dfMsgMap, Zh: zhMsgMap, ZhHant: zhHKMsgMap, Ru: ruMsgMap,
}).Define("preference_create_limit", fault.ErrorTooManyRequests,
	"Too many new preferences. Try again in {{.Seconds}} seconds.",
	"新增偏好过于频繁，请在 {{.Seconds}} 秒后重试",
	"新增偏好過於頻繁，請在 {{.Seconds}} 秒後重試",
	"Слишком много новых настроек. Повторите попытку через {{.Seconds}} с.")

// GetPreferenceCreateLimitMsg 提示新增偏好的剩余等待时间。
func (c *CommonLang) GetPreferenceCreateLimitMsg(ctx context.Context, seconds uint32) string {
	return c.getMsg(ctx, preferenceCreateLimit.Key, map[string]any{"Seconds": seconds})
}
