package resourcemetadata

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	apicommon "github.com/zhixingdx/public/api/apicommon/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

// valueEntry 构造设置 value 分支的公共 PB 测试条目。
func valueEntry(name, value string) *apicommon.ResourceMetadataEntry {
	return &apicommon.ResourceMetadataEntry{Name: name, Payload: &apicommon.ResourceMetadataEntry_Value{Value: value}}
}

// documentEntry 构造设置 document 分支的公共 PB 测试条目。
func documentEntry(name string, fields map[string]any) *apicommon.ResourceMetadataEntry {
	document, err := structpb.NewStruct(fields)
	if err != nil {
		panic(err)
	}
	return &apicommon.ResourceMetadataEntry{Name: name, Payload: &apicommon.ResourceMetadataEntry_Document{Document: document}}
}

// TestNormalizeSpace 验证公共 PB 校验、稳定排序和深拷贝合同。
func TestNormalizeSpace(t *testing.T) {
	original := &apicommon.ResourceMetadataSpace{
		Space: "edu.course",
		Entries: []*apicommon.ResourceMetadataEntry{
			valueEntry("stage", "primary"),
			documentEntry("extension", map[string]any{"teacherStyle": "interactive"}),
			valueEntry("course_type", "recorded"),
			valueEntry("course_type", "live"),
		},
	}
	normalized, err := NormalizeSpace(original)
	require.NoError(t, err)
	require.Equal(t, []string{"course_type", "course_type", "extension", "stage"}, []string{
		normalized.Entries[0].Name,
		normalized.Entries[1].Name,
		normalized.Entries[2].Name,
		normalized.Entries[3].Name,
	})
	require.Equal(t, "live", normalized.Entries[0].GetValue())
	require.Equal(t, "recorded", normalized.Entries[1].GetValue())
	normalized.Entries[0].Payload.(*apicommon.ResourceMetadataEntry_Value).Value = "changed"
	require.Equal(t, "recorded", original.Entries[2].GetValue())
}

// TestEntryConstructors 验证轻量 Entry 构造器执行通用合同并隔离可变 document。
func TestEntryConstructors(t *testing.T) {
	value, err := NewValueEntry("stage", "primary")
	require.NoError(t, err)
	require.Equal(t, "primary", value.GetValue())
	_, err = NewValueEntry("stage", " primary")
	require.ErrorIs(t, err, ErrInvalidEntry)

	document, err := structpb.NewStruct(map[string]any{"x": 1})
	require.NoError(t, err)
	entry, err := NewDocumentEntry("extension", document)
	require.NoError(t, err)
	document.Fields["x"] = structpb.NewNumberValue(2)
	require.Equal(t, float64(1), entry.GetDocument().Fields["x"].GetNumberValue())
	cloned, ok := EntryDocument(entry)
	require.True(t, ok)
	cloned.Fields["x"] = structpb.NewNumberValue(3)
	require.Equal(t, float64(1), entry.GetDocument().Fields["x"].GetNumberValue())
	got, ok := EntryValue(value)
	require.True(t, ok)
	require.Equal(t, "primary", got)
}

// TestValidateSpacesRejectsInvalidRows 验证重复、混合 payload 与非法边界均稳定失败。
func TestValidateSpacesRejectsInvalidRows(t *testing.T) {
	tests := []struct {
		name  string
		space *apicommon.ResourceMetadataSpace
	}{
		{name: "空 space", space: &apicommon.ResourceMetadataSpace{}},
		{name: "过长 space", space: &apicommon.ResourceMetadataSpace{Space: strings.Repeat("a", 64)}},
		{name: "空 value", space: &apicommon.ResourceMetadataSpace{Space: "edu", Entries: []*apicommon.ResourceMetadataEntry{valueEntry("stage", "")}}},
		{name: "重复 value", space: &apicommon.ResourceMetadataSpace{Space: "edu", Entries: []*apicommon.ResourceMetadataEntry{valueEntry("stage", "primary"), valueEntry("stage", "primary")}}},
		{name: "重复 document", space: &apicommon.ResourceMetadataSpace{Space: "edu", Entries: []*apicommon.ResourceMetadataEntry{documentEntry("extension", map[string]any{}), documentEntry("extension", map[string]any{"x": 1})}}},
		{name: "混合 payload", space: &apicommon.ResourceMetadataSpace{Space: "edu", Entries: []*apicommon.ResourceMetadataEntry{valueEntry("stage", "primary"), documentEntry("stage", map[string]any{})}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := ValidateSpaces([]*apicommon.ResourceMetadataSpace{test.space}, SpaceLimits{})
			require.ErrorIs(t, err, ErrInvalidEntry)
		})
	}
}

// TestValidateSpacesBudgetsAndCloning 验证通用 PB 预算、space 替换和深拷贝合同。
func TestValidateSpacesBudgetsAndCloning(t *testing.T) {
	edu := &apicommon.ResourceMetadataSpace{Space: "edu.course", Entries: []*apicommon.ResourceMetadataEntry{valueEntry("stage", "primary")}}
	content := &apicommon.ResourceMetadataSpace{Space: "content.page", Entries: []*apicommon.ResourceMetadataEntry{valueEntry("kind", "article")}}
	require.NoError(t, ValidateSpaces([]*apicommon.ResourceMetadataSpace{edu, content}, SpaceLimits{MaxSpaces: 2, MaxEntries: 2, MaxEntriesPerSpace: 1}))
	require.ErrorIs(t, ValidateSpaces([]*apicommon.ResourceMetadataSpace{edu, content}, SpaceLimits{MaxSpaces: 1}), ErrLimitExceeded)
	require.ErrorIs(t, ValidateSpaces([]*apicommon.ResourceMetadataSpace{edu}, SpaceLimits{MaxEntriesPerSpace: -1}), ErrInvalidLimits)
	require.ErrorIs(t, ValidateSpaces([]*apicommon.ResourceMetadataSpace{edu, CloneSpace(edu)}, SpaceLimits{}), ErrInvalidEntry)

	selected, found, err := SelectSpace([]*apicommon.ResourceMetadataSpace{content, edu}, "edu.course")
	require.NoError(t, err)
	require.True(t, found)
	require.True(t, proto.Equal(edu, selected))
	selected.Entries[0].Payload.(*apicommon.ResourceMetadataEntry_Value).Value = "changed"
	require.Equal(t, "primary", edu.Entries[0].GetValue())

	replacement := &apicommon.ResourceMetadataSpace{Space: "edu.course", Entries: []*apicommon.ResourceMetadataEntry{valueEntry("stage", "middle")}}
	replaced := ReplaceSpace([]*apicommon.ResourceMetadataSpace{edu, content}, replacement)
	require.Equal(t, []string{"content.page", "edu.course"}, []string{replaced[0].Space, replaced[1].Space})
	require.Equal(t, "middle", replaced[1].Entries[0].GetValue())

	require.NoError(t, ValidateNames([]string{"course_type", "extension"}, 2))
	require.ErrorIs(t, ValidateNames(nil, 2), ErrInvalidEntry)
	require.ErrorIs(t, ValidateNames([]string{"course_type", "course_type"}, 2), ErrInvalidEntry)
	require.ErrorIs(t, ValidateNames([]string{strings.Repeat("a", 64)}, 2), ErrInvalidEntry)
	require.ErrorIs(t, ValidateNames([]string{"stage", "subject", "course_type"}, 2), ErrLimitExceeded)

	clonedEntries := CloneEntries(edu.Entries)
	require.True(t, proto.Equal(edu.Entries[0], clonedEntries[0]))
	require.NotSame(t, edu.Entries[0], clonedEntries[0])
}
