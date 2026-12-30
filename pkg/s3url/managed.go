package s3url

import (
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/zhixingdx/public/pkg/middleware/meta"
)

// ManagedPath 指正式对象去掉租户根和可见性目录后的归属。Service 始终是完整工作负载主名。
type ManagedPath struct {
	Kind, Subject, Service string
	Period, Tail           string
	// Prefix 是个人或模块的计量前缀。成员前缀以分片结尾，不含个人 ID。
	Prefix string
}

// MemberShard 与成员对象分区、用量扫描使用同一分片规则。
func MemberShard(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:1])
}

var managedScope = regexp.MustCompile(`/(staff/[^/]+|member/[a-f0-9]{2}/[^/]+|module/[^/]+/[0-9]{6}(?:[0-9]{2})?)/`)
var managedID = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.@-]{0,127}$`)

// ParseManagedPath 只解析归属结构。实际桶、租户、用途和调用身份仍由 Static 在已选定的根目录下核对。
func ParseManagedPath(key string) (ManagedPath, bool) {
	var m ManagedPath
	if key != path.Clean(key) || strings.ContainsAny(key, "\\%?#\x00\r\n") || strings.Contains("/"+key+"/", "/_upload/") {
		return m, false
	}
	kind, rest, _ := strings.Cut(key, "/")
	id, rest, _ := strings.Cut(rest, "/")
	m.Kind, m.Subject, m.Prefix = kind, id, kind+"/"+id+"/"
	switch kind {
	case "staff":
	case "member":
		m.Subject, rest, _ = strings.Cut(rest, "/")
		if id != MemberShard(m.Subject) {
			return ManagedPath{}, false
		}
	case "module":
		m.Period, rest, _ = strings.Cut(rest, "/")
		layout := "200601"
		if len(m.Period) == 8 {
			layout = "20060102"
		}
		if _, err := time.Parse(layout, m.Period); err != nil {
			return ManagedPath{}, false
		}
		m.Prefix += m.Period + "/"
	default:
		return ManagedPath{}, false
	}
	// 模块主体已标识所属服务，只有个人分区需要在主体目录下再记录服务。
	if kind == "module" {
		if strings.HasPrefix(rest, m.Subject+"/") {
			return ManagedPath{}, false
		}
		m.Service, m.Tail = m.Subject, rest
	} else {
		m.Service, m.Tail, _ = strings.Cut(rest, "/")
	}
	if !managedID.MatchString(m.Subject) || !meta.ValidWorkloadName(m.Service) || m.Tail == "" || managedScope.MatchString("/"+m.Tail) {
		return ManagedPath{}, false
	}
	return m, true
}

// PrivateModuleTail 从完整对象路径取出指定服务的业务相对路径。拒绝嵌套归属和临时目录。
func PrivateModuleTail(fullPath, service string) (string, bool) {
	_, suffix, ok := strings.Cut(fullPath, "/private/")
	if !ok || strings.Contains(suffix, "/private/") || path.Clean(fullPath) != fullPath {
		return "", false
	}
	m, ok := ParseManagedPath(suffix)
	if !ok || m.Kind != "module" || m.Service != service {
		return "", false
	}
	return m.Tail, true
}

// matchManaged 只选择首个分区的同服务正式对象，不会跳过外层归属去匹配业务子目录。
func matchManaged(u *url.URL, service string) bool {
	if u.Scheme != "http" && u.Scheme != "https" || u.User != nil || u.Fragment != "" || u.RawPath != "" || u.Path != path.Clean(u.Path) || strings.ContainsAny(u.Path, "\\%?#\x00\r\n") || strings.Contains(u.Path, "/_upload/") {
		return false
	}
	loc := managedScope.FindStringIndex(u.Path)
	if loc == nil || loc[0] == 0 {
		return false
	}
	m, ok := ParseManagedPath(u.Path[loc[0]+1:])
	return ok && m.Service == service
}
