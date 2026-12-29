package authclient

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	auth "github.com/zhixingdx/public/api/base/auth/v1"
)

// ProfileForConsent 仅投影本人明确同意的展示资料。目录快照无法证明头像是公开资源，不转交原始对象路径。
func ProfileForConsent(q *auth.PortalAuthorizationDecision, name, username string) *auth.AuthorizedProfile {
	if !q.GetApproved() || !slices.Contains(q.GetScopes(), "profile") {
		return nil
	}
	name, username = profileName(name), profileName(username)
	if name == "" && username == "" {
		return nil
	}
	return &auth.AuthorizedProfile{Name: name, PreferredUsername: username}
}

// 联系方式有时也是登录名。含邮件分隔符或七位及以上数字的姓名和账号名均不投影。
func profileName(value string) string {
	value = strings.TrimSpace(value)
	if len(value) > 256 || !utf8.ValidString(value) {
		return ""
	}
	digits := 0
	for _, r := range value {
		if r == '@' || r == '＠' || unicode.IsControl(r) {
			return ""
		}
		if unicode.IsDigit(r) {
			digits++
			if digits >= 7 {
				return ""
			}
		}
	}
	return value
}
