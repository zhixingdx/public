package table

import (
	atlas "ariga.io/atlas/sql/schema"
	"entgo.io/ent/dialect/sql/schema"
)

// postgresBinaryColumns 在比较目标结构时将标识列映射到按字节排序的 C，
// 直接修改本次迁移的 Atlas 描述，供同进程其他数据库复用的 Ent 表定义仍可共享。
func postgresBinaryColumns(next schema.Differ) schema.Differ {
	return schema.DiffFunc(func(current, desired *atlas.Schema) ([]atlas.Change, error) {
		for _, t := range desired.Tables {
			for _, col := range t.Columns {
				for _, attr := range col.Attrs {
					if order, ok := attr.(*atlas.Collation); ok && order.V == "utf8mb4_0900_bin" {
						col.SetCollation("C")
						break
					}
				}
			}
		}
		return next.Diff(current, desired)
	})
}
