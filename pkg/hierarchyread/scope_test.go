package hierarchyread

import (
	"context"
	"testing"

	"entgo.io/ent/dialect/sql"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	"github.com/stretchr/testify/require"
)

// TestScopeBindsResourceWithoutChangingIdentity 验证资源能力不能透过 metadata 伪造，也不修改操作者身份。
func TestScopeBindsResourceWithoutChangingIdentity(t *testing.T) {
	ctx := meta.ForceInjectTenantID(meta.ForceInjectRealm(context.Background(), "realm-a"), "actor")
	ctx = meta.SetValue(ctx, "hierarchy-read-scope", "staff")
	_, present := Predicate(ctx, "staff", "tenant_id")
	require.False(t, present)
	calls := 0
	scoped := WithScope(ctx, "staff", func(column string) func(*sql.Selector) {
		calls++
		require.Equal(t, "owner_tenant_id", column)
		return func(selector *sql.Selector) { selector.Where(sql.EQ(selector.C(column), "child")) }
	})
	_, present = Predicate(scoped, "department", "tenant_id")
	require.False(t, present)
	require.Zero(t, calls)
	predicate, present := Predicate(scoped, "staff", "owner_tenant_id")
	require.True(t, present)
	selector := sql.Dialect("mysql").Select("id").From(sql.Table("widgets"))
	predicate(selector)
	query, args := selector.Query()
	require.Contains(t, query, "owner_tenant_id")
	require.Equal(t, []any{"child"}, args)
	actor, err := meta.GetValue(scoped, "tenantID")
	require.Nil(t, err)
	require.Equal(t, "actor", actor)
	realm, err := meta.GetRealm(scoped)
	require.Nil(t, err)
	require.Equal(t, "realm-a", realm)
}

// TestInvalidScopeFactoryFailsClosed 验证异常工厂不能把已匹配资源的授权退化成无限制查询。
func TestInvalidScopeFactoryFailsClosed(t *testing.T) {
	for _, factory := range []PredicateFactory{nil, func(string) func(*sql.Selector) { return nil }} {
		predicate, present := Predicate(WithScope(context.Background(), "staff", factory), "staff", "tenant_id")
		require.True(t, present)
		selector := sql.Dialect("mysql").Select("id").From(sql.Table("widgets"))
		predicate(selector)
		query, args := selector.Query()
		require.Contains(t, query, "FALSE")
		require.Empty(t, args)
	}
}
