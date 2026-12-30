package rubric

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	InputSchema  = "v1:{prompt:text,materials:text[],answer:{ref:key,text:text}[],criteria:{criterionKey:key,maxUnits:int,description:text,levels:int[]}[]}"
	OutputSchema = "v1:{criteria:{criterionKey:key,suggestedUnits:int,evidenceRefs:key[],reason:text}[],needsReview:bool}"
)

var (
	ErrSchema = errors.New("评分输入或建议不符合约定")
	key       = regexp.MustCompile("^[a-zA-Z_][a-zA-Z_0-9.-]{0,62}$")
)

type UnitInput struct {
	Prompt    string      `json:"prompt"`
	Materials []string    `json:"materials"`
	Answer    []Fragment  `json:"answer"`
	Criteria  []Criterion `json:"criteria"`
}
type Fragment struct {
	Ref  string `json:"ref"`
	Text string `json:"text"`
}
type Criterion struct {
	Key         string  `json:"criterionKey"`
	Max         int64   `json:"maxUnits"`
	Description string  `json:"description"`
	Levels      []int64 `json:"levels"`
}
type Suggestion struct {
	Criteria    []Dimension `json:"criteria"`
	NeedsReview bool        `json:"needsReview"`
}
type Dimension struct {
	Key      string   `json:"criterionKey"`
	Units    int64    `json:"suggestedUnits"`
	Evidence []string `json:"evidenceRefs"`
	Reason   string   `json:"reason"`
}

// unique 逐层解析键，拒绝重复键、过深结构和 null。反序列化后再比较规范形状以拒绝大小写别名和缺项。
func unique(d *json.Decoder, depth int) bool {
	if depth > 8 {
		return false
	}
	tok, e := d.Token()
	if e != nil || tok == nil {
		return false
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return true
	}
	if delim != '{' && delim != '[' {
		return false
	}
	keys := map[string]bool{}
	for d.More() {
		if delim == '{' {
			t, e := d.Token()
			k, ok := t.(string)
			if e != nil || !ok || keys[k] {
				return false
			}
			keys[k] = true
		}
		if !unique(d, depth+1) {
			return false
		}
	}
	_, e = d.Token()
	return e == nil
}

// strict 严格解码评分材料的结构。
func strict(raw []byte, limit int, v any) bool {
	if len(raw) == 0 || len(raw) > limit || !utf8.Valid(raw) {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if !unique(d, 0) {
		return false
	}
	if _, err := d.Token(); err != io.EOF {
		return false
	}
	d = json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(v) != nil {
		return false
	}
	encoded, err := json.Marshal(v)
	if err != nil {
		return false
	}
	var before, after any
	return json.Unmarshal(raw, &before) == nil && json.Unmarshal(encoded, &after) == nil && reflect.DeepEqual(before, after)
}

// textOk 核验文本长度和可用字符。
func textOk(s string, n int) bool {
	return strings.TrimSpace(s) != "" && utf8.ValidString(s) && utf8.RuneCountInString(s) <= n && !strings.ContainsAny(s, "\x00\uFFFD")
}

// ParseUnits 校验整数计分档位、证据片段及可选等级。
func ParseUnits(raw []byte) (*UnitInput, error) {
	in := &UnitInput{}
	if !strict(raw, MaxInputBytes, in) || in.Materials == nil || !textOk(in.Prompt, 32000) || len(in.Materials) > 32 || len(in.Answer) < 1 || len(in.Answer) > 128 || len(in.Criteria) < 1 || len(in.Criteria) > 64 {
		return nil, ErrSchema
	}
	for _, m := range in.Materials {
		if !textOk(m, 32000) {
			return nil, ErrSchema
		}
	}
	refs := map[string]bool{}
	criteria := map[string]bool{}
	for _, p := range in.Answer {
		if !key.MatchString(p.Ref) || refs[p.Ref] || !textOk(p.Text, 32000) {
			return nil, ErrSchema
		}
		refs[p.Ref] = true
	}
	for _, v := range in.Criteria {
		if !key.MatchString(v.Key) || v.Levels == nil || criteria[v.Key] || v.Max <= 0 || v.Max > 1_000_000_000 || !textOk(v.Description, 4000) || len(v.Levels) > 64 {
			return nil, ErrSchema
		}
		criteria[v.Key] = true
		for i, l := range v.Levels {
			if i == 0 && l != 0 || i > 0 && l <= v.Levels[i-1] || i == len(v.Levels)-1 && l != v.Max {
				return nil, ErrSchema
			}
		}
	}
	return in, nil
}

// ParseSuggestion 拒绝缺漏、重复和超出当前输入的证据，不做截断或分数钳制。
func ParseSuggestion(in *UnitInput, raw []byte) (*Suggestion, error) {
	out := &Suggestion{}
	if in == nil || !strict(raw, MaxOutputBytes, out) || len(in.Criteria) != len(out.Criteria) {
		return nil, ErrSchema
	}
	refs := map[string]bool{}
	criteria := map[string]Criterion{}
	for _, p := range in.Answer {
		refs[p.Ref] = true
	}
	for _, c := range in.Criteria {
		criteria[c.Key] = c
	}
	for _, d := range out.Criteria {
		c, ok := criteria[d.Key]
		if !ok || d.Evidence == nil || d.Units < 0 || d.Units > c.Max || len(c.Levels) > 0 && !slices.Contains(c.Levels, d.Units) || !textOk(d.Reason, 2000) || len(d.Evidence) == 0 && !out.NeedsReview {
			return nil, ErrSchema
		}
		delete(criteria, d.Key)
		seen := map[string]bool{}
		for _, ref := range d.Evidence {
			if !refs[ref] || seen[ref] {
				return nil, ErrSchema
			}
			seen[ref] = true
		}
	}
	return out, nil
}
