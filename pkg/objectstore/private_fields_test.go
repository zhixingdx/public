package objectstore

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	static "github.com/zhixingdx/public/api/base/static/v1"
	"github.com/zhixingdx/public/api/fault"
	"github.com/zhixingdx/public/pkg/lang"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestPrivateReferencesCheckFieldAndSourceBeforeConfirm(t *testing.T) {
	const cover = "https://files.test/tenant/a/private/module/content/202612/shared-content/article_cover/1.png"
	const other = "https://files.test/tenant/a/private/module/content/202612/shared-content/article_attachments/2.pdf"
	const external = "https://cdn.test/public/image.png"
	r := UploadResource{Kind: "article", Add: "new", AddDraft: "clone", Edit: "edit", Fields: map[string]string{"draft.cover": "ARTICLE_COVER", "draft.content": "ARTICLE_CONTENT", "draft.attachments": "ARTICLE_ATTACHMENTS"}}
	reads, confirms := 0, 0
	rules := UploadRules{ReadSource: func(_ context.Context, kind, id string, addDraft bool) ([]byte, error) {
		reads++
		require.Equal(t, "article", kind)
		switch id {
		case "unavailable":
			return nil, errors.New("db unavailable")
		case "other":
			return nil, nil
		case "head":
			require.True(t, addDraft)
		default:
			require.Equal(t, "v", id)
			require.False(t, addDraft)
		}
		return []byte(`{"coverI18n":{"en":"` + cover + `"},"attachments":[{"url":"` + other + `"}]}`), nil
	}}
	store := fieldsStore{onConfirm: func(s *static.UploadScope, urls []string) (map[string]string, error) {
		confirms++
		require.Equal(t, "ARTICLE_CONTENT", s.Purpose)
		return map[string]string{testTemp: cover}, nil
	}}
	save := func(op, id string, draft map[string]any) error {
		t.Helper()
		row := map[string]any{"id": id}
		if draft != nil {
			row["draft"] = draft
		}
		msg, err := structpb.NewStruct(row)
		require.NoError(t, err)
		raw, err := protojson.Marshal(msg)
		require.NoError(t, err)
		_, err = rules.prepare(t.Context(), store, lang.NewCommonLang(nil, nil), r, op, "employee", msg, raw)
		return err
	}
	// 不取客户端正文时由原有版本事务复制指定源。纯公开链接同样不读取私有引用。
	require.NoError(t, save("clone", "head", nil))
	require.NoError(t, save("new", "", map[string]any{"cover": external}))
	require.True(t, fault.IsForbidden(save("new", "v", map[string]any{"cover": cover})))
	require.Zero(t, reads)
	for _, op := range []string{"edit", "clone"} {
		id := "v"
		if op == "clone" {
			id = "head"
		}
		require.NoError(t, save(op, id, map[string]any{"coverI18n": map[string]any{"en": cover + "?X-Amz-Signature=old"}, "attachments": []any{map[string]any{"url": other}}}))
		require.True(t, fault.IsForbidden(save(op, id, map[string]any{"content": "<img src='" + cover + "'>"})))
		require.True(t, fault.IsForbidden(save(op, id, map[string]any{"cover": other, "content": testTemp})))
		require.True(t, fault.IsForbidden(save(op, id, map[string]any{"cover": strings.Replace(other, "private", "%70rivate", 1)})))
	}
	require.True(t, fault.IsForbidden(save("edit", "other", map[string]any{"cover": cover})))
	require.ErrorContains(t, save("edit", "unavailable", map[string]any{"cover": cover}), "db unavailable")
	require.Zero(t, confirms)
	require.NoError(t, save("edit", "v", map[string]any{"cover": cover, "content": testTemp}))
	require.Equal(t, 1, confirms)
}

func TestPrivateReferencesCheckBatchAndPlatformImages(t *testing.T) {
	const icon = "https://store.test/tenants/platform/private/module/user/202612/base-user/app_logo/one.png"
	const avatar = "https://store.test/tenants/platform/private/module/user/202612/base-user/avatar/u_joe/two.png"
	r := UploadResource{BatchEdit: "batch", Fields: map[string]string{"logo": "APP_LOGO", "favicon": "APP_FAVICON"}, SignedFields: []string{"summary"}}
	rules := UploadRules{ReadSource: func(_ context.Context, kind, id string, addDraft bool) ([]byte, error) {
		if id == "app" {
			return []byte(`{"logo":"` + icon + `"}`), nil
		}
		return []byte("{}"), nil
	}}
	l := lang.NewCommonLang(nil, nil)
	store := fieldsStore{onConfirm: func(*static.UploadScope, []string) (map[string]string, error) {
		t.Fatal("整批原值通过核验前不得转正")
		return nil, nil
	}}
	check := func(rows ...any) error {
		msg, err := structpb.NewStruct(map[string]any{"data": rows})
		require.NoError(t, err)
		require.True(t, containsUpload(msg.ProtoReflect(), true))
		raw, err := protojson.Marshal(msg)
		require.NoError(t, err)
		_, err = rules.prepare(t.Context(), store, l, r, "batch", "admin", msg, raw)
		return err
	}
	keep := map[string]any{"id": "app", "logo": icon}
	require.NoError(t, check(keep))
	require.True(t, fault.IsForbidden(check(map[string]any{"id": "app", "logo": testTemp}, map[string]any{"id": "other", "logo": icon})))
	for _, bad := range []map[string]any{
		{"id": "app", "favicon": icon},
		{"id": "app", "logo": avatar},
		{"id": "app", "summaryI18n": map[string]any{"zh": "<img src='" + avatar + "'>"}},
		{"id": "other", "logo": icon},
	} {
		require.True(t, fault.IsForbidden(check(keep, bad)))
	}
}
