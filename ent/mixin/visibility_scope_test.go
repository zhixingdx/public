package mixin

import (
	"fmt"
	"strings"
	"testing"

	"entgo.io/ent/schema/field"
	"github.com/stretchr/testify/require"
	"github.com/zhixingdx/public/ent/ann"
)

func TestMemberVisibilityScopeContract(t *testing.T) {
	f := (MemberVisibilityScope{}).Fields()
	require.Len(t, f, 2)
	public := (MemberVisibilityScope{DefaultPublic: true, HidePortalPolicy: true}).Fields()
	require.Equal(t, "public", public[0].Descriptor().Default)
	for _, field := range public {
		a := field.Descriptor().Annotations[0].(ann.Field)
		require.True(t, a.NotPortalDetailReply && a.NotPortalQueryReply && a.NotPortalQuery)
	}
	mode, codes := f[0].Descriptor(), f[1].Descriptor()
	require.Equal(t, "memberScope", mode.Name)
	require.Equal(t, "none", mode.Default)
	require.Equal(t, []string{"none", "public", "internal", "identity"}, enumValues(mode))
	require.Equal(t, "identityCodes", codes.Name)
	require.Empty(t, codes.Default)
	for i, d := range []*field.Descriptor{mode, codes} {
		a := d.Annotations[0].(ann.Field)
		require.Equal(t, 251+i, a.PbIndex)
		require.True(t, a.NotPortalAdd)
		require.True(t, a.NotPortalEdit)
	}
	cfg := codes.Annotations[0].(ann.Field)
	require.Equal(t, 63, cfg.IndexJSONArrItemLen)
	require.Contains(t, cfg.Validate, "max_items:64,unique:true")
	validate := codes.Validators[0].(func([]string) error)
	require.NoError(t, validate(nil))
	require.NoError(t, validate([]string{"parent", "default", strings.Repeat("a", 63)}))
	for _, invalid := range [][]string{{""}, {"Parent"}, {" a"}, {"-a"}, {strings.Repeat("a", 64)}, {"parent", "parent"}} {
		require.Error(t, validate(invalid))
	}
	var many []string
	for i := 0; i < 65; i++ {
		many = append(many, fmt.Sprintf("role_%d", i))
	}
	require.NoError(t, validate(many[:64]))
	require.Error(t, validate(many))
}
