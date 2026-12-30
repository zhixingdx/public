package agentdata

import "slices"

// SourceIDs 返回题内合法且唯一的编号，顺序与送模、评阅材料一致。空选材或编号无效返回 nil。
func (in Input) SourceIDs() []string {
	if len(in.Facts) == 0 || len(in.Facts) > maxFacts {
		return nil
	}
	ids := make([]string, 0, len(in.Facts))
	for _, f := range in.Facts {
		if !factID.MatchString(f.ID) || slices.Contains(ids, f.ID) {
			return nil
		}
		ids = append(ids, f.ID)
	}
	return ids
}

// ValidSources 验证已解析题面中的引用。一次传入互斥列表，允许重叠的备选依据应分开调用。
// 必引是否非空、问答需要哪些依据等隐藏判据由对应评估器另验，不能在运行时暴露。
func ValidSources(in Input, lists ...[]string) bool {
	selected := in.SourceIDs()
	return len(selected) != 0 && subsetOf(selected, lists...)
}

// subsetOf 判定引用集合是否全部来自允许的数据。
func subsetOf(selected []string, lists ...[]string) bool {
	seen := map[string]bool{}
	for _, ids := range lists {
		if len(ids) > len(selected)-len(seen) {
			return false
		}
		for _, id := range ids {
			if seen[id] || !slices.Contains(selected, id) {
				return false
			}
			seen[id] = true
		}
	}
	return true
}
