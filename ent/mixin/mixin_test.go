package mixin

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zhixingdx/public/ent/ann"
)

func TestMixinsNeverUseSingularIndexMethod(t *testing.T) {
	entries, err := os.ReadDir(".")
	require.NoError(t, err)

	fset := token.NewFileSet()
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Clean(entry.Name()), nil, 0)
		require.NoError(t, err, entry.Name())
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil {
				continue
			}
			require.NotEqual(t, "Index", fn.Name.Name, "%s 定义了 Ent 不会识别的单数 Index() 方法", entry.Name())
		}
	}

	require.Len(t, (TenantID{}).Indexes(), 1)
	require.Len(t, (TenantIDOnlyPortal{}).Indexes(), 1)
}

func TestStaffMixinsInjectOnBothManageAndPortal(t *testing.T) {
	_, err := os.Stat("staff_portal.go")
	require.ErrorIs(t, err, os.ErrNotExist)

	for _, tc := range []struct {
		name string
		fn   *ann.FieldFunc
	}{
		{name: "CreatorByStaff", fn: (CreatorByStaff{}).Fields()[0].Descriptor().Annotations[0].(ann.Field).DefaultFn},
		{name: "UpdaterByStaff", fn: (UpdaterByStaff{}).Fields()[0].Descriptor().Annotations[0].(ann.Field).UpdateFn},
	} {
		require.NotNil(t, tc.fn, tc.name)
		require.Equal(t, ann.FnPortalTypeDefault, tc.fn.Portal, tc.name)
	}
}

func TestVisibilityMixinsUse63CharTenantArrayIndex(t *testing.T) {
	tenantAnn := (StaffSVisibilityScope{}).Fields()[1].Descriptor().Annotations[0].(ann.Field)
	platformAnn := (PlatformVisibilityScope{}).Fields()[1].Descriptor().Annotations[0].(ann.Field)
	require.Equal(t, 63, tenantAnn.IndexJSONArrItemLen)
	require.Equal(t, 63, platformAnn.IndexJSONArrItemLen)
}
