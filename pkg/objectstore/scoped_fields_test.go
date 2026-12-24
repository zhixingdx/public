package objectstore

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	static "github.com/zhixingdx/public/api/base/static/v1"
	"github.com/zhixingdx/public/pkg/lang"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

const testTemp = "https://bucket.example/temp/a/_upload/asset.png"
const testFormal = "https://bucket.example/private/module/content/asset.png"

type fieldsStore struct {
	ObjectStore
	onConfirm func(*static.UploadScope, []string) (map[string]string, error)
}

func (s fieldsStore) ConfirmTemporaryUploads(ctx context.Context, urls []string) (map[string]string, error) {
	return s.onConfirm(UploadScopeFromContext(ctx), urls)
}

func TestUploadResourceResolvesOnlyRegisteredBusinessOperations(t *testing.T) {
	rules := UploadRules{Resources: []UploadResource{
		{Kind: "article", Add: "create", Edit: "modify", AddDraft: "draft", Fields: map[string]string{"draft.cover": "ARTICLE_COVER"}},
		{Fields: map[string]string{"logo": "LOGO"}, Add: "brand"},
	}}
	for _, tc := range []struct {
		kind, purpose, action, id, operation, scopeID string
	}{
		{"article", "cover", "", "", "create", ""},
		{"article", "cover", "", "v1", "modify", "edit:v1"},
		{"article", "cover", "addDraft", "a", "draft", "draft:a"},
		{"article", "cover", "addDraft", "", "", ""},
		{"article", "cover", "edit", "a", "", ""},
		{"article", "ARTICLE_COVER", "", "", "", ""},
		{"article", "cover", "", " a", "", ""},
		{"page", "cover", "", "", "", ""},
		{"", "LOGO", "", "", "brand", ""},
		{"", "LOGO", "", "a", "", ""},
	} {
		target, ok := rules.resolve(&static.ScopedUploadCredentialRequest{Kind: tc.kind, Purpose: tc.purpose, Action: tc.action, ResourceID: tc.id})
		require.Equal(t, tc.operation != "", ok, tc)
		if ok {
			require.Equal(t, tc.operation, target.operation, tc)
			require.Equal(t, tc.scopeID, target.resourceID, tc)
		}
	}
}

func TestConfirmFieldsBindsNestedTranslationsBatchAndTarget(t *testing.T) {
	row := UploadResource{Kind: "article", BatchEdit: "edit", Fields: map[string]string{"draft.cover": "ARTICLE_COVER", "draft.content": "ARTICLE_CONTENT", "draft.videos": "ARTICLE_VIDEOS"}}
	var seen []string
	rules := UploadRules{CheckTarget: func(ctx context.Context, kind, id string, addDraft bool) error {
		require.Equal(t, "article", kind)
		require.False(t, addDraft)
		if id == "stale" {
			return errors.New("target removed")
		}
		return nil
	}}
	store := fieldsStore{onConfirm: func(s *static.UploadScope, urls []string) (map[string]string, error) {
		require.Equal(t, "staff", s.ActorType)
		require.Equal(t, "employee", s.ActorID)
		require.Equal(t, []string{testTemp}, urls)
		seen = append(seen, s.ResourceID+"/"+s.Purpose)
		return map[string]string{testTemp: testFormal}, nil
	}}
	confirm := func(items ...any) (proto.Message, error) {
		msg, err := structpb.NewStruct(map[string]any{"data": items})
		require.NoError(t, err)
		raw, err := protojson.Marshal(msg)
		require.NoError(t, err)
		before := proto.Clone(msg)
		result, err := rules.prepare(t.Context(), store, lang.NewCommonLang(nil, nil), row, row.BatchEdit, "employee", msg, raw)
		require.True(t, proto.Equal(msg, before), "确认在副本执行，不能改写调用者输入")
		return result, err
	}
	out, err := confirm(
		map[string]any{"id": "a", "draft": map[string]any{"coverI18n": map[string]any{"en": testTemp}, "content": "<img src=\"" + testTemp + "?X-Amz-Date=a&amp;X-Amz-Signature=secret\">"}},
		map[string]any{"id": "b", "draft": map[string]any{"videos": []any{map[string]any{"url": testTemp, "index": 2}}}},
	)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"edit:a/ARTICLE_COVER", "edit:a/ARTICLE_CONTENT", "edit:b/ARTICLE_VIDEOS"}, seen)
	raw, err := protojson.Marshal(out)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "secret")
	require.NotContains(t, string(raw), "_upload")
	require.Equal(t, 3, strings.Count(string(raw), testFormal))
	for _, bad := range []any{
		map[string]any{"id": "a", "unknown": testTemp},
		map[string]any{"id": "a", "unknown": strings.Replace(testTemp, "_upload", "%5Fupload", 1)},
		map[string]any{"id": "a", "unknown": "50% " + strings.Replace(testTemp, "_upload", "%5Fupload", 1)},
		map[string]any{"id": "stale", "draft": map[string]any{"cover": testTemp}},
		map[string]any{"draft": map[string]any{"cover": testTemp}},
	} {
		_, err := confirm(bad)
		require.Error(t, err)
	}
	require.Len(t, seen, 3)
}

func TestAvatarIgnoresStableURLsAndFailsClosedOnUnconfirmedObject(t *testing.T) {
	l := lang.NewCommonLang(nil, nil)
	stable := testFormal
	require.NoError(t, ConfirmAvatar(t.Context(), nil, "staff", "a", &stable, l))
	for _, tc := range []struct {
		actor, formal string
		ok            bool
	}{
		{"", "", false}, {"a", "", false}, {"a", testTemp, false}, {"a", testFormal, true},
	} {
		url := testTemp
		store := fieldsStore{onConfirm: func(s *static.UploadScope, urls []string) (map[string]string, error) {
			require.True(t, proto.Equal(s, &static.UploadScope{ActorType: "member", ActorID: "a", Purpose: "AVATAR"}))
			return map[string]string{testTemp: tc.formal}, nil
		}}
		err := ConfirmAvatar(t.Context(), store, "member", tc.actor, &url, l)
		if tc.ok {
			require.NoError(t, err)
			require.Equal(t, testFormal, url)
		} else {
			require.Error(t, err)
			require.Equal(t, testTemp, url)
		}
	}
}

func TestImageUploadDescriptor(t *testing.T) {
	require.True(t, ValidImageUpload("人像.JPG", "image/jpeg", 24))
	require.True(t, ValidImageUpload("site.ico", "image/x-icon", 1))
	for _, name := range []string{"", "../file.png", "z\\file.png", "file.png\n", "file.svg", "file.jpg"} {
		require.False(t, ValidImageUpload(name, "image/png", 1))
	}
	require.False(t, ValidImageUpload("icon.png", "image/png", 0))
}

func TestContainsTemporaryInNestedFieldNamesAndValues(t *testing.T) {
	for _, tc := range []struct {
		item  any
		match bool
	}{
		{map[string]any{"public": testFormal, "count": 12}, false},
		{map[string]any{"coverI18n": map[string]any{"en": testTemp}}, true},
		{map[string]any{"array": []any{false, nil, testTemp}}, true},
		{map[string]any{testTemp: "hidden"}, true},
	} {
		item, err := structpb.NewValue(tc.item)
		require.NoError(t, err)
		require.Equal(t, tc.match, containsUpload(item.ProtoReflect(), false))
	}
}

func TestUploadMediaMatchesPurpose(t *testing.T) {
	for _, tc := range []struct {
		purpose, mime, name string
		valid               bool
	}{
		{"summary", "video/mp4", "one.mp4", true},
		{"videos", "image/png", "one.png", false},
		{"content", "image/png", "one.png", true},
		{"content", "text/html", "file.html", false},
		{"cover", "video/mp4", "one.mp4", false},
		{"attachments", "application/pdf", "one.pdf", true},
	} {
		q := &static.ScopedUploadCredentialRequest{Type: tc.mime, Filename: tc.name, SizeBytes: 1, Purpose: tc.purpose}
		require.Equal(t, tc.valid, validFieldFile(q), tc)
	}
}
