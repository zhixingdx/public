// Package lang fn
package lang

import (
	"context"
	"html/template"
	"sort"
	"strconv"
	"strings"

	"github.com/go-kratos/kratos/v3/metadata"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"github.com/zhixingdx/public/pkg/middleware/meta"
)

// GetAccept 获取语言字符串
func GetAccept(ctx context.Context) string {
	lang, err := meta.GetValue(ctx, "language")
	if err == nil && lang != "" {
		return lang
	}
	// HTTP 请求体解码阶段（metadata.Server 中间件尚未执行）回退读取原始 x-md-global-language 请求头。
	if headerLang := strings.TrimSpace(meta.GetRequestHeaderVal(ctx, "x-md-global-language")); headerLang != "" {
		return headerLang
	}
	lang = meta.GetAcceptLanguage(ctx)
	if lang == "" {
		if md, ok := metadata.FromServerContext(ctx); ok {
			lang = strings.TrimSpace(md.Get("accept-language"))
		}
	}
	if lang != "" {
		// 原地写入 metadata，使 gRPC 跨服务调用时 metadata.Client() 能自动传播语言设置
		meta.SetValueOnCurrent(ctx, "language", lang)
		return lang
	}
	return ""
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
	// 去掉权重
	for i, l := range lang {
		lang[i] = strings.Split(l, ";")[0]
	}
	return lang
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

// CreateLocalContentMap
// 它首先从 ctx 中获取可接受的语言列表，然后为每种语言创建一个本地化内容。
// 如果语言代码包含 "-"，则会创建两个条目：一个使用完整的语言代码，一个使用 "-" 之前的部分。
// 最后，函数返回包含所有本地化内容的 map。
func CreateLocalContentMap[T any](ctx context.Context, localContent T) map[string]T {
	arr := GetAcceptArr(ctx)
	m := make(map[string]T)
	// 反向遍历 优先级高的在前
	for i := len(arr) - 1; i >= 0; i-- {
		lang := arr[i]
		lArr := strings.Split(lang, "-")
		if len(lArr) == 2 {
			m[arr[0]] = localContent
		}
		m[lang] = localContent
	}
	return m
}

// 错误处理
func HandleError(key MsgKey, msg *i18n.Message, templateData interface{}) string {
	keyStr := key.String()
	if msg == nil {
		return keyStr
	}

	if templateData == nil {
		return msg.Other
	}

	t := template.New(keyStr)
	t, err := t.Parse(msg.Other)
	if err != nil {
		return keyStr
	}

	var b strings.Builder
	err = t.Execute(&b, templateData)
	if err != nil {
		return keyStr
	}

	return b.String()
}
