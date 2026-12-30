package thirdlogin

import (
	"net/url"
	"strings"

	"github.com/zhixingdx/public/pkg/safehttp"
)

// ValidFederationURL 限定联合登录使用的上游端点和回调为无内嵌身份、片段及通配符的 HTTPS 地址。
// 回调归属仍须由业务目录按已授权的完整地址精确匹配。
func ValidFederationURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.User == nil && u.Hostname() != "" && u.Fragment == "" && !strings.ContainsAny(raw, "*#\\") && safehttp.ValidateEndpointURL(raw) == nil
}

// HasConnection 判断登录入口已有可用格式的受管引用。仅用于批量同步的配置允许空引用，但不能参与登录。
func HasConnection(ref string) bool { return ref != "" && ValidateReference(ref) == nil }
