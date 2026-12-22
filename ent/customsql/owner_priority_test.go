package customsql

import (
	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestOwnerPriority(t *testing.T) {
	for _, name := range []string{dialect.MySQL, dialect.Postgres} {
		for _, official := range []string{"10000", "", "unit-a"} {
			q := sql.Dialect(name).Select("*").From(sql.Table("templates"))
			OwnerPriority("tenant_id", "unit-a", official)(q)
			q.OrderBy(sql.Desc(q.C("id")))
			stmt, args := q.Query()
			require.Contains(t, stmt, "ORDER BY CASE WHEN")
			require.Contains(t, stmt, " ELSE 2 END, ")
			require.NotContains(t, stmt, "unit-a")
			if official == "10000" {
				require.Equal(t, []any{"unit-a", official}, args)
			} else {
				require.Equal(t, []any{"unit-a"}, args)
			}
		}
	}
}
