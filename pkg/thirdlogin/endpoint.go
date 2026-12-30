package thirdlogin

import (
	"net/url"
	"regexp"
	"strings"
	"unicode"

	"github.com/zhixingdx/public/pkg/s3url"
	"github.com/zhixingdx/public/pkg/safehttp"
)

// ValidFederationURL 限定联合登录使用的上游端点和回调为无内嵌身份、片段及通配符的 HTTPS 地址。
// 回调归属仍须由业务目录按已授权的完整地址精确匹配。
func ValidFederationURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.User == nil && u.Hostname() != "" && u.Fragment == "" && !strings.ContainsAny(raw, "*#\\") && safehttp.ValidateEndpointURL(raw) == nil
}

var providerID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,31}$`)

// ValidProviderID 校验目录内的应用来源标识，协议由单独的配置决定。
func ValidProviderID(raw string) bool { return providerID.MatchString(raw) }

// ValidFieldPath 只允许单个字段名或本包 Field 支持的 JSON Pointer，不执行脚本或表达式。
func ValidFieldPath(raw string) bool {
	if raw == "" || len(raw) > 255 || strings.TrimSpace(raw) != raw || strings.IndexFunc(raw, unicode.IsControl) >= 0 {
		return false
	}
	if !strings.HasPrefix(raw, "/") {
		return true
	}
	return strings.Count(raw, "/") <= 16 && !strings.Contains(strings.NewReplacer("~0", "", "~1", "").Replace(raw), "~")
}

// HasConnection 判断登录入口已有可用格式的受管引用。仅用于批量同步的配置允许空引用，但不能参与登录。
func HasConnection(ref string) bool { return ref != "" && ValidateReference(ref) == nil }

// ValidLogoURL 图标会在未登录时展示。凭据、临时路径与签名参数不应发布到登录目录。
func ValidLogoURL(raw string) bool {
	if raw == "" {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil || !ValidFederationURL(raw) || len(raw) > 1023 || strings.Contains(raw, "?") ||
		strings.Contains(u.Path, "/_upload/") || strings.Contains(u.Path, "/private/") {
		return false
	}
	// 登录目录允许匿名访问，禁止借用同一业务服务的头像或其他受管文件。
	if s3url.MatchPrefix(raw, []string{"static://managed/base-iam", "static://managed/base-user"}) {
		_, key, ok := strings.Cut(u.Path, "/public/")
		m, valid := s3url.ParseManagedPath(key)
		return ok && valid && m.Kind == "module" && strings.HasPrefix(m.Tail, "third_auth_logo/")
	}
	return true
}
