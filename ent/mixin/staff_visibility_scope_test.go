package mixin

import (
	"testing"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"github.com/stretchr/testify/require"
	"github.com/zhixingdx/public/ent/ann"
)

func enumValues(d *field.Descriptor) []string {
	var values []string
	for _, e := range d.Enums {
		values = append(values, e.V)
	}
	return values
}

func TestStaffAndPlatformVisibilityScopes(t *testing.T) {
	for _, tc := range []struct {
		m      ent.Mixin
		values []string
	}{
		{PlatformVisibilityScope{}, []string{"internal", "cross", "public", "tenants"}},
		{StaffSVisibilityScope{}, []string{"internal", "cross", "public", "none"}},
		{StaffSVisibilityScope{AllowSelf: true}, []string{"internal", "cross", "public", "none", "self"}},
	} {
		f := tc.m.Fields()
		require.Len(t, f, 3)
		require.Equal(t, tc.values, enumValues(f[0].Descriptor()))
		require.Equal(t, "internal", f[0].Descriptor().Default)
		for i, name := range []string{"visibilityScope", "visibleTenants", "realm"} {
			d := f[i].Descriptor()
			require.Equal(t, name, d.Name)
			a := d.Annotations[0].(ann.Field)
			require.Equal(t, []int{231, 232, 244}[i], a.PbIndex)
			if i < 2 {
				require.False(t, a.NotPortalAdd)
				require.False(t, a.NotPortalEdit)
			}
		}
		require.Equal(t, []string{"realm", "visibilityScope"}, tc.m.Indexes()[0].Descriptor().Fields)
	}
}
