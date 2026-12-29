package agentcontract

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	ProfileSuggestion     = "sync_suggestion"
	ProfileScoring        = "sync_scoring"
	ProfileAsyncScoring   = "async_scoring"
	ProfileRestrictedChat = "restricted_chat"
	ProfileSourceTrial    = "source_trial"

	ModeSync  = "sync"
	ModeAsync = "async"
	ModeChat  = "chat"
	ModeTrial = "trial"

	maxSources       = 64
	maxActions       = 256
	maxPerSource     = 32
	maxConfigBytes   = 1 << 20
	maxTemplateBytes = 4096
)

var (
	workload       = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)+$`)
	identifier     = regexp.MustCompile(`^[a-z][a-zA-Z0-9]*([._-][a-zA-Z0-9]+)*$`)
	formatID       = regexp.MustCompile(`^[a-z][a-z0-9]*([._-][a-z0-9]+)*[._-]v[1-9][0-9]{0,3}$`)
	versionPattern = regexp.MustCompile(`^v[1-9][0-9]{0,3}$`)
	hashPattern    = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

// validText 检查声明文本的长度与可用字符。
func validText(s string, limit int) bool {
	if len(s) == 0 || len(s) > limit || !utf8.ValidString(s) || strings.TrimSpace(s) != s ||
		strings.ContainsAny(s, "<>{}$\x60\\") || strings.Contains(s, "//") {
		return false
	}
	lower := strings.ToLower(s)
	for _, bad := range []string{"javascript:", "data:", "file:", "vbscript:", "{%", "%}"} {
		if strings.Contains(lower, bad) {
			return false
		}
	}
	for _, r := range s {
		if r == utf8.RuneError || !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// valid 验证单个配置项符合声明要求。
func (t Template) valid() bool {
	if len(t.Name) > 63 || !identifier.MatchString(t.Name) || !versionPattern.MatchString(t.Version) || !hashPattern.MatchString(t.Digest) {
		return false
	}
	if t.Text == "" {
		return false
	}
	return validText(t.Text, maxTemplateBytes) && TemplateChecksum(t.Name, t.Version, t.Text) == t.Digest
}

// validSet 检查声明集合中的重复值和非法条目。
func validSet(values []string, allowed ...string) bool {
	if len(values) == 0 || len(values) > len(allowed) {
		return false
	}
	slices.Sort(values)
	for i, v := range values {
		if !slices.Contains(allowed, v) || i > 0 && values[i-1] == v {
			return false
		}
	}
	return true
}

// validate 按执行模式联查操作、受众和约束之间的关系。
func (e *Entry) validate() bool {
	if len(e.Source) > 63 || len(e.Action) > 32 || !identifier.MatchString(e.Action) || !versionPattern.MatchString(e.Version) || len(e.Key()) > 96 ||
		len(e.Material) > 63 || !formatID.MatchString(e.Material) || len(e.Result) > 32 || !formatID.MatchString(e.Result) {
		return false
	}
	for _, name := range []string{e.Display.ZhCN, e.Display.ZhHant, e.Display.EnUS, e.Display.Ru} {
		if !validText(name, 256) || utf8.RuneCountInString(name) > 96 {
			return false
		}
	}
	if e.Route && e.Profile != ProfileSuggestion || e.Shareable && (e.Profile != ProfileSuggestion || e.Quality != "evidence_review_v1" || !slices.Equal(e.Audience, []string{"staff"}) || len(e.Tools) > 0) {
		return false
	}
	if !e.validStages() {
		return false
	}
	// 原生推理能力有自己的授权路径。受托用途与模型侧别名都不能复用这些操作。
	if e.ModelAction == "" {
		e.ModelAction = e.Action
	}
	if len(e.ModelAction) > 63 || !identifier.MatchString(e.ModelAction) {
		return false
	}
	for _, action := range []string{e.Action, e.ModelAction} {
		switch action {
		case "chat", "debug", "agent_eval", "agent_trial", "eval_generate", "generate", "rewrite", "speech", "translate", "tts", "asr", "summarize", "describeFrames", "transcribe", "ocr", "embedQuery", "rerank", "indexDocument", "probe":
			return false
		}
	}
	if e.Profile != ProfileSourceTrial && len(e.Stages) == 0 && len(e.Tools) != 0 {
		return false
	}
	if e.Profile == ProfileSuggestion && slices.Contains(e.Paths, "adk") && len(e.Stages) == 0 {
		return false
	}
	if len(e.Tools) == 0 {
		e.Tools = nil
	}
	switch e.Profile {
	case ProfileSuggestion:
		e.Mode = ModeSync
		if e.Quality == "binding_proof_v1" {
			return len(e.Audience) == 1 && identifier.MatchString(e.Audience[0]) && len(e.Audience[0]) <= 32 && e.Audience[0] != "service" && validSet(e.Paths, "direct")
		}
		return e.Quality == "evidence_review_v1" && validSet(e.Audience, "staff", "member") && validSet(e.Paths, "direct", "adk")
	case ProfileScoring:
		e.Mode = ModeSync
		return e.Quality == "rubric_review_v1" && validSet(e.Audience, "staff") && validSet(e.Paths, "direct")
	case ProfileAsyncScoring:
		e.Mode = ModeAsync
		return e.Quality == "blind_review_v1" && validSet(e.Audience, "service") && validSet(e.Paths, "direct")
	case ProfileRestrictedChat:
		e.Mode = ModeChat
		// 指定发布版本的对话通过直接路径进入，不能只登记编排能力。
		return e.Quality == "published_agent_v1" && validSet(e.Audience, "staff", "member") &&
			slices.Contains(e.Paths, "direct") && validSet(e.Paths, "direct", "adk")
	case ProfileSourceTrial:
		e.Mode = ModeTrial
		return e.Quality == "source_review_v1" && validSet(e.Audience, "staff") && validSet(e.Paths, "exchange") && (len(e.Tools) == 0 || validSet(e.Tools, "read_material"))
	default:
		return false
	}
}

// DecodeConfig 在装入配置时逐层检查大小写、重复键、未知字段、空值、类型和尾随内容。
// 先检查结构，避免标准 JSON 解码将重复字段或大小写别名合并。
func DecodeConfig(raw []byte) (Config, error) {
	var cfg Config
	if len(raw) == 0 || len(raw) > maxConfigBytes || !utf8.Valid(raw) {
		return cfg, errors.New("操作声明长度或编码不合法")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if !validJSON(d, reflect.TypeOf(cfg)) {
		return cfg, errors.New("操作声明结构不合法或存在重复字段")
	}
	if _, err := d.Token(); err != io.EOF {
		return cfg, errors.New("操作声明包含尾随内容")
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return Config{}, errors.New("操作声明解码失败")
	}
	return cfg, nil
}

// 递归深度由固定 Go 类型限定。只接受本目录的结构体、数组、整数、布尔值和字符串。
func validJSON(d *json.Decoder, t reflect.Type) bool {
	tok, err := d.Token()
	if err != nil {
		return false
	}
	switch t.Kind() {
	case reflect.Int:
		_, ok := tok.(float64)
		return ok
	case reflect.Bool:
		_, ok := tok.(bool)
		return ok
	case reflect.String:
		_, ok := tok.(string)
		return ok
	case reflect.Slice:
		if tok != json.Delim('[') {
			return false
		}
		for n := 0; d.More(); n++ {
			if n >= maxActions || !validJSON(d, t.Elem()) {
				return false
			}
		}
		end, e := d.Token()
		return e == nil && end == json.Delim(']')
	case reflect.Struct:
		if tok != json.Delim('{') {
			return false
		}
		fields := make(map[string]reflect.Type, t.NumField())
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			key, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			fields[key] = f.Type
		}
		for d.More() {
			k, e := d.Token()
			name, ok := k.(string)
			child := fields[name]
			if e != nil || !ok || child == nil || !validJSON(d, child) {
				return false
			}
			delete(fields, name)
		}
		end, e := d.Token()
		return e == nil && end == json.Delim('}')
	}
	return false
}

// CompileJSON 严格解析配置并在对外提供目录前验证声明。
func CompileJSON(raw []byte) (*Catalog, error) {
	cfg, err := DecodeConfig(raw)
	if err != nil {
		return nil, err
	}
	return Compile(cfg)
}
