package caller

import "github.com/zhixingdx/public/pkg/middleware/meta"

// ValidWorkloadNames 校验部署授权组中的工作负载主名。空组合法且不授权，子作用域不能替代主名。
func ValidWorkloadNames(names []string) bool {
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if !meta.ValidWorkloadName(name) || seen[name] {
			return false
		}
		seen[name] = true
	}
	return true
}
