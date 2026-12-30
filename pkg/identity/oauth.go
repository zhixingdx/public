package identity

import (
	"net/url"
	"path"
	"strconv"
	"strings"
	"unicode"
)

// ValidOAuthRedirect 校验托管应用登记的精确 HTTPS 回调地址。授权时仍须按登记原文完整匹配。
func ValidOAuthRedirect(raw string) bool {
	u, e := url.Parse(raw)
	if e != nil || len(raw) > 2048 || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawPath != "" || u.String() != raw ||
		strings.IndexFunc(raw, unicode.IsSpace) >= 0 || strings.ContainsAny(raw, "#*\\") || strings.ToLower(u.Host) != u.Host || strings.HasSuffix(u.Host, ":") || (u.Path != "" && path.Clean(u.Path) != u.Path) {
		return false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 || strconv.Itoa(int(n)) != port {
			return false
		}
	}
	return true
}
