package mixin

import (
	"testing"

	"entgo.io/ent/schema"
	"github.com/stretchr/testify/require"
	"github.com/zhixingdx/public/ent/ann"
)

func TestTagIDsMixinModesAndOptions(t *testing.T) {
	t.Run("default text mode", func(t *testing.T) {
		fields := TagIDs{}.Fields()
		require.Len(t, fields, 1)
		desc := fields[0].Descriptor()
		require.Equal(t, "tagIDs", desc.Name)
		require.True(t, desc.Optional)

		cfg := fieldAnn(t, desc.Annotations)
		require.Equal(t, TagIDsPBIndex, cfg.PbIndex)
		require.Equal(t, 63, cfg.IndexJSONArrItemLen)
		require.Equal(t, ann.JSONArrQueryTypeDefault, cfg.JSONArrQueryType)
		require.False(t, cfg.Query.Disabled)
	})

	t.Run("controlled id mode", func(t *testing.T) {
		cfg := fieldAnn(t, TagIDs{Mode: TagModeID}.Fields()[0].Descriptor().Annotations)
		require.Equal(t, TagIDsPBIndex, cfg.PbIndex)
		require.Equal(t, 15, cfg.IndexJSONArrItemLen)
		require.Equal(t, ann.JSONArrQueryTypeDefault, cfg.JSONArrQueryType)
		require.False(t, cfg.Query.Disabled)
	})

	t.Run("grouped id mode", func(t *testing.T) {
		cfg := fieldAnn(t, TagIDs{Mode: TagModeGroupedID}.Fields()[0].Descriptor().Annotations)
		require.Equal(t, TagIDsPBIndex, cfg.PbIndex)
		require.Equal(t, 63, cfg.IndexJSONArrItemLen)
		require.Equal(t, ann.JSONArrQueryTypeGroupAndItemOr, cfg.JSONArrQueryType)
		require.False(t, cfg.Query.Disabled)
	})

	t.Run("explicit query type and item max len overrides", func(t *testing.T) {
		cfg := fieldAnn(t, TagIDs{
			Mode:       TagModeID,
			QueryType:  ann.JSONArrQueryTypeAnd,
			ItemMaxLen: 31,
		}.Fields()[0].Descriptor().Annotations)
		require.Equal(t, 31, cfg.IndexJSONArrItemLen)
		require.Equal(t, ann.JSONArrQueryTypeAnd, cfg.JSONArrQueryType)
	})

	t.Run("disable query", func(t *testing.T) {
		cfg := fieldAnn(t, TagIDs{
			Mode:         TagModeGroupedID,
			DisableQuery: true,
		}.Fields()[0].Descriptor().Annotations)
		require.Equal(t, TagIDsPBIndex, cfg.PbIndex)
		require.Zero(t, cfg.IndexJSONArrItemLen)
		require.Empty(t, cfg.JSONArrQueryType)
		require.True(t, cfg.Query.Disabled)
	})
}

func fieldAnn(t *testing.T, items []schema.Annotation) ann.Field {
	t.Helper()
	for _, item := range items {
		if cfg, ok := item.(ann.Field); ok {
			return cfg
		}
	}
	t.Fatalf("missing ann.Field annotation in %#v", items)
	return ann.Field{}
}
