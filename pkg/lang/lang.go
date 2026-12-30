// Package lang fn
package lang

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"text/template"

	"github.com/go-kratos/kratos/v3/metadata"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"github.com/zhixingdx/public/pkg/middleware/meta"
)

// GetAccept 只读获取请求语言。HTTP 解码早于中间件，仍须支持原始请求头。
func GetAccept(ctx context.Context) string {
	md, _ := metadata.FromServerContext(ctx)
	if preferred := strings.TrimSpace(md.Get("x-md-global-language")); preferred != "" {
		return preferred
	}
	if preferred := strings.TrimSpace(meta.GetRequestHeaderVal(ctx, "x-md-global-language")); preferred != "" {
		return preferred
	}
	if accept := strings.TrimSpace(meta.GetAcceptLanguage(ctx)); accept != "" {
		return accept
	}
	return strings.TrimSpace(md.Get("accept-language"))
}

// GetAcceptArr 获取语言数组
func GetAcceptArr(ctx context.Context) []string {
	str := GetAccept(ctx)
	if str == "" {
		return []string{}
	}
	// 转为数组
	lang := strings.Split(str, ",")
	// 根据权重排序
	sort.Slice(lang, func(i, j int) bool {
		iArr := strings.Split(lang[i], ";")
		iQ := 1.0
		if len(iArr) > 1 {
			iQArr := strings.Split(iArr[1], "=")
			if len(iQArr) > 1 {
				iQ, _ = strconv.ParseFloat(iQArr[1], 64)
			}
		}
		jArr := strings.Split(lang[j], ";")
		jQ := 1.0
		if len(jArr) > 1 {
			jQArr := strings.Split(jArr[1], "=")
			if len(jQArr) > 1 {
				jQ, _ = strconv.ParseFloat(jQArr[1], 64)
			}
		}
		return iQ > jQ
	})
	// 去掉权重与首尾空白，丢弃空项
	out := lang[:0]
	for _, l := range lang {
		if tag := strings.TrimSpace(strings.Split(l, ";")[0]); tag != "" {
			out = append(out, tag)
		}
	}
	return out
}

// ValidLanguageTag 校验语言标签是否符合安全的多语言字典键格式（1..35 位 ASCII 字母、数字、连字符或下划线，排除通配符 *）。
func ValidLanguageTag(tag string) bool {
	if len(tag) == 0 || len(tag) > 35 || tag == "*" {
		return false
	}
	for i := 0; i < len(tag); i++ {
		c := tag[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			continue
		}
		return false
	}
	return true
}

// GetAcceptCandidates 获取用于资源级语言可见性判断的语言候选。
// 输入遵循 Accept-Language 优先级；对 en-US 这类地区语言同时追加 en，便于运营按主语言统一隐藏。
func GetAcceptCandidates(ctx context.Context) []string {
	return BuildLanguageCandidates(GetAcceptArr(ctx))
}

// NormalizeLanguageCode 将语言码规整为隐藏语言匹配使用的稳定格式。
// 统一小写并把下划线转为连字符，避免 en-us/en-US/en_US 被当作不同语言。
func NormalizeLanguageCode(lang string) string {
	lang = strings.TrimSpace(lang)
	if lang == "" || lang == "*" {
		return ""
	}
	lang = strings.ToLower(strings.ReplaceAll(lang, "_", "-"))
	for _, r := range lang {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			continue
		}
		return ""
	}
	return lang
}

// NormalizeLanguageCodes 规整并去重语言码列表，保持输入顺序。
func NormalizeLanguageCodes(langs []string) []string {
	candidates := make([]string, 0, len(langs))
	seen := make(map[string]struct{}, len(langs))
	for _, item := range langs {
		lang := NormalizeLanguageCode(item)
		if lang == "" {
			continue
		}
		appendLanguageCandidate(&candidates, seen, lang)
	}
	return candidates
}

// BuildLanguageCandidates 根据语言列表构造去重后的匹配候选。
// 该函数只做语言规范化，不做内容 fallback，避免“被隐藏语言”因默认内容回退而泄露。
func BuildLanguageCandidates(langs []string) []string {
	candidates := make([]string, 0, len(langs)*2)
	seen := make(map[string]struct{}, len(langs)*2)
	for _, item := range langs {
		lang := NormalizeLanguageCode(item)
		if lang == "" {
			continue
		}
		appendLanguageCandidate(&candidates, seen, lang)
		if idx := strings.Index(lang, "-"); idx > 0 {
			appendLanguageCandidate(&candidates, seen, lang[:idx])
		}
	}
	return candidates
}

func appendLanguageCandidate(candidates *[]string, seen map[string]struct{}, lang string) {
	if _, ok := seen[lang]; ok {
		return
	}
	seen[lang] = struct{}{}
	*candidates = append(*candidates, lang)
}

// MatchContent 匹配语言内容 泛型  输入 map[string]T  输出 T
func MatchContent[T any](langMap map[string]T, lang []string) (T, bool) {
	// 备用值 当语言-地区匹配不到 但语言代码匹配到时使用
	spareValue := langMap["default"]
	// 是否匹配到备用
	spare := false
	for _, item := range lang {
		if v, ok := langMap[item]; ok {
			return v, true
		}
		// 折分 语言-地区
		l := ""
		// 匹配分割线 - _
		if strings.Contains(item, "-") {
			arr := strings.Split(item, "-")
			l = arr[0]
		} else if strings.Contains(item, "_") {
			arr := strings.Split(item, "_")
			l = arr[0]
		} else {
			continue
		}
		if v, ok := langMap[l]; ok {
			spareValue = v
			spare = true
		}
	}
	return spareValue, spare
}

// CreateLocalContentMap 从上下文读取可接受语言列表，仅保留合法语言标签，并为带子标签的语言同步补充主语言前缀。
func CreateLocalContentMap[T any](ctx context.Context, localContent T) map[string]T {
	arr := GetAcceptArr(ctx)
	m := make(map[string]T, len(arr)*2)
	// 反向遍历 优先级高的在前
	for i := len(arr) - 1; i >= 0; i-- {
		tag := strings.TrimSpace(arr[i])
		if !ValidLanguageTag(tag) {
			continue
		}
		if idx := strings.IndexAny(tag, "-_"); idx > 0 {
			m[tag[:idx]] = localContent
		}
		m[tag] = localContent
	}
	return m
}

const maxCachedErrorTemplates = 4096

var (
	errorTemplateCache sync.Map
	errorTemplateCount atomic.Int32
)

func loadOrParseErrorTemplate(raw string) (*template.Template, error) {
	if cached, ok := errorTemplateCache.Load(raw); ok {
		return cached.(*template.Template), nil
	}
	parsed, err := template.New("").Option("missingkey=default").Parse(raw)
	if err != nil {
		return nil, err
	}
	if errorTemplateCount.Load() < maxCachedErrorTemplates {
		if _, loaded := errorTemplateCache.LoadOrStore(raw, parsed); !loaded {
			errorTemplateCount.Add(1)
		}
	}
	return parsed, nil
}

// HandleError 按与 go-i18n 一致的 text/template 渲染回退错误文案，避免 html/template 转义污染 JSON/gRPC 错误消息，并缓存已编译模板。
func HandleError(key MsgKey, msg *i18n.Message, templateData interface{}) string {
	keyStr := key.String()
	if msg == nil {
		return keyStr
	}

	if templateData == nil || !strings.Contains(msg.Other, "{{") {
		return msg.Other
	}

	t, err := loadOrParseErrorTemplate(msg.Other)
	if err != nil {
		return keyStr
	}

	var b strings.Builder
	if err := t.Execute(&b, templateData); err != nil {
		return keyStr
	}

	return b.String()
}
