package projectproposal

import (
	"slices"
	"strings"
	"unicode/utf8"
)

// FamilyDigest 仅用于同租户同渠道的项目题族排重，不能作为外发或核准授权。
// 换用途、改问题、换序、重编号和重复同一条材料都不产生独立题族。
// 语义改写、增删不同事实等仍须制题人分组及独立复核。调用方负责按渠道限定查询。
func FamilyDigest(tenant string, in Input) string {
	if tenant == "" || !utf8.ValidString(tenant) || len(in.Facts) == 0 {
		return ""
	}
	if _, ok := in.renderFacts(); !ok {
		return ""
	}
	canon := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	facts := make([]string, 0, len(in.Facts))
	for _, f := range in.Facts {
		facts = append(facts, digest(f.Kind, canon(f.Title), canon(f.Content), canon(f.Criteria), canon(f.Status), f.DueAt))
	}
	slices.Sort(facts)
	return digest(tenant, slices.Compact(facts))
}
