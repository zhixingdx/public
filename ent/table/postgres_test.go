package table

import (
	"testing"

	atlas "ariga.io/atlas/sql/schema"
	"entgo.io/ent/dialect/sql/schema"
	"github.com/stretchr/testify/require"
)

func TestPostgresBinaryColumns(t *testing.T) {
	desired := atlas.New("test").AddTables(atlas.NewTable("sample").AddColumns(
		atlas.NewColumn("tenant_id").SetCollation("utf8mb4_0900_bin"),
		atlas.NewColumn("other").SetCollation("custom"),
		atlas.NewColumn("name"),
	))
	_, err := postgresBinaryColumns(schema.DiffFunc(func(_, got *atlas.Schema) ([]atlas.Change, error) {
		columns := got.Tables[0].Columns
		require.Equal(t, "C", columns[0].Attrs[0].(*atlas.Collation).V)
		require.Equal(t, "custom", columns[1].Attrs[0].(*atlas.Collation).V)
		require.Empty(t, columns[2].Attrs)
		return nil, nil
	})).Diff(atlas.New("test"), desired)
	require.NoError(t, err)
}
