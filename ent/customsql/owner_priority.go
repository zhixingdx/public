package customsql

import "entgo.io/ent/dialect/sql"

// OwnerPriority 在可见范围内优先列出本租户内容，其次是官方单位，最后是其他租户。
// 仅改变排序。调用方应另外限制访问范围，并在此排序后追加稳定的分页尾键。
func OwnerPriority(tenantField, tenantID, officialTenantID string) func(*sql.Selector) {
	return func(s *sql.Selector) {
		column := s.C(tenantField)
		s.OrderExpr(sql.ExprFunc(func(b *sql.Builder) {
			b.WriteString("CASE WHEN ").Ident(column).WriteString(" = ").Arg(tenantID).WriteString(" THEN 0")
			if officialTenantID != "" && officialTenantID != tenantID {
				b.WriteString(" WHEN ").Ident(column).WriteString(" = ").Arg(officialTenantID).WriteString(" THEN 1")
			}
			b.WriteString(" ELSE 2 END")
		}))
	}
}
