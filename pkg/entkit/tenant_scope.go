package entkit

import "slices"

// HasTenantScope 只判断是否提供了非空的资源租户集合。不能丢弃空元素后继续查询，
// 否则无效的单个租户可能被当成不限租户。原始键不做大小写或空白归一化。
func HasTenantScope(ids ...string) bool {
	return len(ids) > 0 && !slices.Contains(ids, "")
}
