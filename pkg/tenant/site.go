package tenant

import (
	"encoding/hex"
	"regexp"
	"strings"
)

var plainSiteID = regexp.MustCompile("^[a-z0-9]([a-z0-9-]*[a-z0-9])?$")

// SiteIDLabel 同时用于默认站点和 IAM 的回调模板，保留大小写与保留前缀的区分。
// 调用方只传已核验的租户 ID。空值表示无法装入带 -t 后缀的单个 DNS 标签。
func SiteIDLabel(id string) string {
	if id == "" {
		return ""
	}
	if !plainSiteID.MatchString(id) || strings.HasPrefix(id, "id-") {
		id = "id-" + hex.EncodeToString([]byte(id))
	}
	if len(id) > 61 {
		return ""
	}
	return id
}
