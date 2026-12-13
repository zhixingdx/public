package customsql

import (
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/stretchr/testify/require"
)

func TestJSONStringKeyPredicatesParameterizeAcrossDialectsAndGuardNulls(t *testing.T) {
	mysqlSel := entsql.Dialect(dialect.MySQL).Select("*").From(entsql.Table("activities"))
	JSONStringKeyEQ("title_i18n", "zh-Hant-HK", "运动会")(mysqlSel)
	query, args := mysqlSel.Query()
	require.NotContains(t, query, "zh-Hant-HK")
	require.Contains(t, query, "(JSON_UNQUOTE(JSON_EXTRACT(`title_i18n`, ?)) IS NOT NULL AND JSON_UNQUOTE(JSON_EXTRACT(`title_i18n`, ?)) = ?)")
	require.Equal(t, []any{`$."zh-Hant-HK"`, `$."zh-Hant-HK"`, "运动会"}, args)

	pgSel := entsql.Dialect(dialect.Postgres).Select("*").From(entsql.Table("activities"))
	JSONStringKeyContains("title_i18n", "en-US", "Sport")(pgSel)
	pgQuery, pgArgs := pgSel.Query()
	require.NotContains(t, pgQuery, "en-US")
	require.Contains(t, pgQuery, `("title_i18n" ->> $1 IS NOT NULL AND "title_i18n" ->> $2 LIKE $3)`)
	require.Equal(t, []any{"en-US", "en-US", "%Sport%"}, pgArgs)

	sqliteSel := entsql.Dialect(dialect.SQLite).Select("*").From(entsql.Table("activities"))
	JSONStringKeyEQ("title_i18n", "zh_CN", "迎新")(sqliteSel)
	sqliteQuery, sqliteArgs := sqliteSel.Query()
	require.NotContains(t, sqliteQuery, "zh_CN")
	require.Contains(t, sqliteQuery, "(JSON_EXTRACT(`title_i18n`, ?) IS NOT NULL AND JSON_EXTRACT(`title_i18n`, ?) = ?)")
	require.Equal(t, []any{`$."zh_CN"`, `$."zh_CN"`, "迎新"}, sqliteArgs)

	for _, badKey := range []string{"", "*", `zh"')) = '1' OR 1=1--`, "zh-CN;DROP TABLE activities"} {
		injectedSel := entsql.Dialect(dialect.MySQL).Select("*").From(entsql.Table("activities"))
		JSONStringKeyEQ("title_i18n", badKey, "x")(injectedSel)
		injQuery, injArgs := injectedSel.Query()
		require.NotContains(t, injQuery, "OR 1=1")
		require.NotContains(t, injQuery, "DROP TABLE")
		require.Empty(t, injArgs)
		require.Contains(t, injQuery, "FALSE")
	}
}
