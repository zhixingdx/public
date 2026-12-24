package s3url

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReplaceURLsPreservesOtherURLsAndMarkdown(t *testing.T) {
	const old = "https://cdn.example.com/temp/source.png"
	const final = "https://cdn.example.com/source.png"
	const input = "[上传](" + old + "?X-Amz-Signature=value) " + old + ".backup"
	assert.Equal(t, "[上传]("+final+") "+old+".backup", ReplaceURLs(input, map[string]string{old: final}))
}

func TestStripAuthParams(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "带 AWS v4 签名参数",
			input: "https://bucket.s3.cn-north-1.amazonaws.com.cn/path/cover.jpg?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Credential=xxx&X-Amz-Date=20260325T000000Z&X-Amz-Expires=3600&X-Amz-Signature=abc&X-Amz-SignedHeaders=host",
			want:  "https://bucket.s3.cn-north-1.amazonaws.com.cn/path/cover.jpg",
		},
		{
			name:  "无授权参数不变",
			input: "https://cdn.example.com/path/image.png",
			want:  "https://cdn.example.com/path/image.png",
		},
		{
			name:  "保留非授权 query 参数",
			input: "https://cdn.example.com/path/file.pdf?v=1&X-Amz-Signature=abc",
			want:  "https://cdn.example.com/path/file.pdf?v=1",
		},
		{
			name:  "空字符串",
			input: "",
			want:  "",
		},
		{
			name:  "腾讯云 COS 参数",
			input: "https://bucket.cos.ap-shanghai.myqcloud.com/cover.jpg?q-sign-algorithm=sha1&q-ak=xxx&q-sign-time=111&q-key-time=222&q-header-list=host&q-url-param-list=&q-signature=abc",
			want:  "https://bucket.cos.ap-shanghai.myqcloud.com/cover.jpg",
		},
		{
			name:  "CDN Type A auth_key",
			input: "https://dev-cdn.example.com/tenant/app/user/photo.jpg?auth_key=1774963942-abcd-0-0123456789abcdef0123456789abcdef",
			want:  "https://dev-cdn.example.com/tenant/app/user/photo.jpg",
		},
		{
			name:  "CloudFront 查询串签名",
			input: "https://d111111abcdef8.cloudfront.net/image.jpg?Policy=eyJTdGF0ZW1lbnQi&Signature=nMUF5w&Key-Pair-Id=K2L8VT7",
			want:  "https://d111111abcdef8.cloudfront.net/image.jpg",
		},
		{
			name:  "GCS V4 查询参数签名",
			input: "https://storage.googleapis.com/b/o/file.png?X-Goog-Algorithm=GOOG4-RSA-SHA256&X-Goog-Credential=x&X-Goog-Date=20260101&X-Goog-Expires=3600&X-Goog-SignedHeaders=host&X-Goog-Signature=abc",
			want:  "https://storage.googleapis.com/b/o/file.png",
		},
		{
			name:  "Azure Blob SAS",
			input: "https://acct.blob.core.windows.net/c/a.pdf?sv=2021&se=2026&sr=b&sp=r&sig=deadbeef",
			want:  "https://acct.blob.core.windows.net/c/a.pdf",
		},
		{
			name:  "CDN sign 参数",
			input: "https://cdn.example.com/a.jpg?sign=abcd1234&timestamp=1700000000",
			want:  "https://cdn.example.com/a.jpg?timestamp=1700000000",
		},
		{
			name:  "又拍云 _upt",
			input: "https://p0.example.com/img.png?_upt=deadbeefdeadbeefdeadbeefdeadbeef",
			want:  "https://p0.example.com/img.png",
		},
		{
			name:  "Akamai hdnea",
			input: "https://cdn.example.com/v.mp4?hdnea=exp=9999~acl=%2f*~hmac=xx",
			want:  "https://cdn.example.com/v.mp4",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := StripAuthParams(tt.input)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestExtractURLs(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  int
	}{
		{
			name:  "HTML 内容包含图片",
			input: `<img src="https://cdn.example.com/a.jpg"> text <img src="https://cdn.example.com/b.png">`,
			want:  2,
		},
		{
			name:  "纯 URL 字段",
			input: "https://cdn.example.com/cover.jpg",
			want:  1,
		},
		{
			name:  "无 URL",
			input: "just some text without urls",
			want:  0,
		},
		{
			name:  "带授权的 URL",
			input: "https://bucket.s3.cn-north-1.amazonaws.com.cn/cover.jpg?X-Amz-Signature=abc&X-Amz-Expires=3600",
			want:  1,
		},
		{
			name:  "多种文件类型",
			input: "https://a.com/1.pdf https://b.com/2.mp4 https://c.com/3.doc",
			want:  3,
		},
		{
			name:  "非白名单扩展名 raw",
			input: `{"url":"https://qd-edu.shandong-20.zos.ctyun.cn/bucket/app/file.raw","type":"text/plain"}`,
			want:  1,
		},
		{
			name:  "仅域名无路径不匹配避免误把 TLD 当扩展名",
			input: "首页 https://example.com 与 https://cdn.example.com/ok.png",
			want:  1,
		},
		{
			name:  "扩展名含连字符 octet-stream 与 CDN auth_key",
			input: `https://cdn.huashicloud.com/AmNaw9oAAJQ/edu-schedule/2026-04-14/ac6ef47c-917e-4fde-b1d9-958d43158714.octet-stream?auth_key=1776154596-0tSpfMzfjVRA8IVX-0-be7a88e3ab54faca4c32149c922e30d4`,
			want:  1,
		},
		{
			name:  "扩展名以数字开头 7z",
			input: `https://cdn.example.com/pkg/archive.7z`,
			want:  1,
		},
		{
			name:  "扩展名含下划线",
			input: `https://cdn.example.com/data/export_v2.csv`,
			want:  1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ExtractURLs(tt.input)
			assert.Len(t, got, tt.want)
		})
	}
}

func TestExtractURLs_octetStreamFullPath(t *testing.T) {
	raw := `https://cdn.huashicloud.com/AmNaw9oAAJQ/edu-schedule/2026-04-14/ac6ef47c-917e-4fde-b1d9-958d43158714.octet-stream?auth_key=1776154596-0tSpfMzfjVRA8IVX-0-be7a88e3ab54faca4c32149c922e30d4`
	got := ExtractURLs(raw)
	require.Len(t, got, 1)
	assert.Equal(t, raw, got[0])
}

func TestExtractURLs_extensionChars(t *testing.T) {
	t.Parallel()
	cases := []string{
		"https://cdn.example.com/a.7z",
		"https://cdn.example.com/dir/file.name.tar.gz",
		"https://cdn.example.com/x.y_z+w.pdf",
	}
	for _, raw := range cases {
		got := ExtractURLs(raw)
		require.Len(t, got, 1, raw)
		assert.Equal(t, raw, got[0])
	}
}

func TestMatchPrefix(t *testing.T) {
	tests := []struct {
		name     string
		url      string
		prefixes []string
		want     bool
	}{
		{
			name:     "空前缀不匹配",
			url:      "https://any.com/file.jpg",
			prefixes: nil,
			want:     false,
		},
		{
			name:     "域名匹配",
			url:      "https://cdn.example.com/path/file.jpg",
			prefixes: []string{"cdn.example.com"},
			want:     true,
		},
		{
			name:     "域名+路径前缀匹配",
			url:      "https://cdn.example.com/private/file.jpg",
			prefixes: []string{"cdn.example.com/private/"},
			want:     true,
		},
		{
			name:     "域名不匹配",
			url:      "https://other.com/file.jpg",
			prefixes: []string{"cdn.example.com"},
			want:     false,
		},
		{
			name:     "带 https 前缀也能匹配",
			url:      "https://cdn.example.com/file.jpg",
			prefixes: []string{"https://cdn.example.com"},
			want:     true,
		},
		{
			name:     "恶意相似域名不应命中",
			url:      "https://cdn.example.com.evil.org/file.jpg",
			prefixes: []string{"cdn.example.com"},
			want:     false,
		},
		{
			name:     "路径前缀需满足边界",
			url:      "https://cdn.example.com/private2/file.jpg",
			prefixes: []string{"cdn.example.com/private"},
			want:     false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := MatchPrefix(tt.url, tt.prefixes)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestCollectURLsForPresign(t *testing.T) {
	text := `<p><img src="https://cdn.example.com/a.jpg?X-Amz-Signature=old">
	<img src="https://cdn.example.com/b.png">
	<img src="https://cdn.example.com/a.jpg?X-Amz-Signature=other">
	<a href="https://other.com/c.pdf">link</a></p>`

	urls := CollectURLsForPresign(text, []string{"cdn.example.com"})
	assert.Len(t, urls, 2)
	assert.Contains(t, urls, "https://cdn.example.com/a.jpg")
	assert.Contains(t, urls, "https://cdn.example.com/b.png")
}

func TestReplaceURLs(t *testing.T) {
	text := `https://cdn.example.com/a.jpg and https://cdn.example.com/a.jpg/more.png`
	urlMap := map[string]string{
		"https://cdn.example.com/a.jpg":          "https://cdn.example.com/a.jpg?signed=1",
		"https://cdn.example.com/a.jpg/more.png": "https://cdn.example.com/a.jpg/more.png?signed=2",
	}
	result := ReplaceURLs(text, urlMap)
	assert.Contains(t, result, "signed=1")
	assert.Contains(t, result, "signed=2")
}

// SigV4 与 x-id 混排时，仅用「去参后的 key」子串替换无法命中整条预签名 URL，应整段替换为 CDN 结果。
func TestReplaceURLs_PresignedWithXId(t *testing.T) {
	raw := "https://bucket.example.com/tenant/svc/2026-02-02/id.octet-stream?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Credential=x&X-Amz-Date=20260202T130941Z&X-Amz-Expires=3600&X-Amz-SignedHeaders=host&x-id=GetObject&X-Amz-Signature=abc"
	clean := "https://bucket.example.com/tenant/svc/2026-02-02/id.octet-stream"
	cdn := "https://cdn.example.com/tenant/svc/2026-02-02/id.octet-stream?auth_key=1-2-3"
	text := `{"url":"` + raw + `"}`
	out := ReplaceURLs(text, map[string]string{clean: cdn})
	assert.Contains(t, out, cdn)
	assert.NotContains(t, out, "X-Amz-Algorithm")
}

func TestReplaceURLs_PreferRawURLMatch(t *testing.T) {
	raw := "https://bucket.example.com/a.jpg?X-Amz-Signature=abc"
	clean := "https://bucket.example.com/a.jpg"
	text := `{"url":"` + raw + `"}`
	out := ReplaceURLs(text, map[string]string{
		raw:   "https://cdn.example.com/a.jpg?from=raw",
		clean: "https://cdn.example.com/a.jpg?from=clean",
	})
	assert.Contains(t, out, "from=raw")
	assert.NotContains(t, out, "from=clean")
}

func TestReplaceURLs_SkipEmptyOrSameReplacement(t *testing.T) {
	text := `https://cdn.example.com/a.jpg https://cdn.example.com/b.jpg`
	out := ReplaceURLs(text, map[string]string{
		"https://cdn.example.com/a.jpg": "",
		"https://cdn.example.com/b.jpg": "https://cdn.example.com/b.jpg",
	})
	assert.Equal(t, text, out)
}

func TestReplaceURLs_ReplaceAllOccurrences(t *testing.T) {
	text := `https://cdn.example.com/a.jpg and again https://cdn.example.com/a.jpg`
	out := ReplaceURLs(text, map[string]string{
		"https://cdn.example.com/a.jpg": "https://cdn.example.com/a.jpg?signed=1",
	})
	assert.Equal(t, 2, strings.Count(out, "signed=1"))
}

func TestStripAllAuthParams(t *testing.T) {
	text := `<img src="https://cdn.example.com/a.jpg?X-Amz-Signature=abc&X-Amz-Expires=3600">normal text`
	result := StripAllAuthParams(text, []string{"cdn.example.com"})
	assert.Contains(t, result, "https://cdn.example.com/a.jpg")
	assert.NotContains(t, result, "X-Amz-Signature")
}

func TestStripAllAuthParams_PathPrefixAndExpiresFirst(t *testing.T) {
	text := `<img src="https://cdn.example.com/tenant/content/en-cover.jpg?X-Amz-Expires=60&X-Amz-Signature=old">`
	result := StripAllAuthParams(text, []string{"https://cdn.example.com/tenant/"})

	assert.Equal(t, `<img src="https://cdn.example.com/tenant/content/en-cover.jpg">`, result)
}

func TestProcessJSONFieldForStore(t *testing.T) {
	input := []map[string]interface{}{
		{"url": "https://cdn.example.com/file.jpg?X-Amz-Signature=abc&X-Amz-Expires=3600", "name": "test.jpg"},
	}
	result, err := ProcessJSONFieldForStore(input, []string{"cdn.example.com"})
	require.NoError(t, err)

	arr, ok := result.([]interface{})
	require.True(t, ok)
	require.Len(t, arr, 1)
	item := arr[0].(map[string]interface{})
	assert.Equal(t, "https://cdn.example.com/file.jpg", item["url"])
	assert.Equal(t, "test.jpg", item["name"])
}

func TestProcessJSONFieldForRead(t *testing.T) {
	input := []map[string]interface{}{
		{"url": "https://cdn.example.com/file.jpg", "name": "test.jpg"},
	}
	urlMap := map[string]string{
		"https://cdn.example.com/file.jpg": "https://cdn.example.com/file.jpg?X-Amz-Signature=signed",
	}
	result, err := ProcessJSONFieldForRead(input, urlMap)
	require.NoError(t, err)

	arr, ok := result.([]interface{})
	require.True(t, ok)
	require.Len(t, arr, 1)
	item := arr[0].(map[string]interface{})
	assert.Contains(t, item["url"].(string), "X-Amz-Signature=signed")
}

func TestDynamicStoragePrefix(t *testing.T) {
	const selector = "static://managed/"
	for _, item := range []struct{ service, raw string }{
		{"shared-resource", "https://own.example.test/data/private/staff/abc/shared-resource/a/b.png"},
		{"shared-resource", "https://own.example.test/data/private/member/00/abc/shared-resource/file.png"},
		{"base-iam", "https://own.example.test/public/staff/abc/base-iam/avatar/staff_abc/face.png"},
		{"shared-member", "https://own.example.test/data/private/member/00/abc/shared-member/avatar.png"},
		{"base-device", "https://own.example.test/public/module/device/20260131/base-device/record.mp4"},
		{"base-user", "https://own.example.test/public/module/user/202601/base-user/avatar/user.png"},
		{"shared-operations", "https://own.example.test/data/private/module/operations/202612/shared-operations/forms/ten/m_one/a.pdf"},
		{"shared-content", "http://store:9000/files/tenants/member/assets/module/content/202612/shared-content/article_cover/a.png"},
	} {
		assert.True(t, MatchPrefix(item.raw, []string{selector + item.service}), item.raw)
		for _, prefix := range []string{"https://other.test/", "static://managed", selector, selector + "shared-ai", selector + "*", selector + item.service + "/"} {
			assert.False(t, MatchPrefix(item.raw, []string{prefix}), "%s %s", prefix, item.raw)
		}
	}
	prefixes := []string{selector + "shared-member", selector + "base-iam", selector + "shared-resource", selector + "shared-ai"}
	for _, raw := range []string{
		"https://own.example.test/data/temp/t/_upload/202601/private/staff/abc/shared-resource/a",
		"https://own.example.test/data/private/member/abc/shared-member/avatar.png",
		"https://own.example.test/data/private/staff/abc/shared-member/avatar.png",
		"https://own.example.test/data/private/member/00/abc/base-iam/avatar.png",
		"https://own.example.test/data/private/staff/abc/shared-ai/avatar.png",
		"https://own.example.test/data/private/member/00/abc/shared-ai/avatar.png",
		"https://own.example.test/data/private/module/content/202612/shared-ai/cover.png",
		"https://own.example.test/data/private/module/ai/202613/shared-ai/cover.png",
		"https://own.example.test/data/private/module/ai/202612/shared-ai/",
		"https://own.example.test/data/private/module/ai/202612/shared-ai/../a.png",
		"https://own.example.test/data/private//module/ai/202612/shared-ai/a.png",
		"https://own.example.test/data/private/module/ai/202612/shared-ai/%2E%2E/a.png",
		"https://own.example.test/data/private/module/ai/202612/shared-ai/a%2Fb.png",
		"https://own.example.test/data/private/module/ai/202612/shared-ai/%255cfile.png",
		"https://own.example.test/data/private/module/ai/202612/shared-ai/cover.png#frag",
		"https://own.example.test/data/private/module/content/202612/shared-content/private/module/ai/202612/shared-ai/a.png",
		"https://actor@own.example.test/data/private/staff/abc/shared-resource/a",
		"ftp://own.example.test/data/private/staff/abc/shared-resource/a",
	} {
		assert.False(t, MatchPrefix(raw, prefixes), raw)
	}
	assert.False(t, MatchPrefix("https://managed/file.png", []string{"static://managed"}))
	const avatar = "https://own.example.test/private/module/ai/202612/shared-ai/cover.png"
	const foreign = "https://own.example.test/private/module/content/202612/shared-content/a.png"
	assert.Equal(t, []string{avatar}, CollectURLsForPresign(avatar+"?X-Amz-Signature=old "+foreign, prefixes))
	assert.True(t, MatchPrefix(foreign, append(prefixes, "https://own.example.test/private/")))
}
