package rubric

import (
	"encoding/json"
	"io"
	"math"
	"regexp"
	"strings"
	"unicode/utf8"
)

// DecimalField 为定点数的展示边界，解析后统一转换为百分之一单位。
type DecimalField struct {
	Key         string  `json:"key"`
	Minimum     float64 `json:"minimum,omitempty"`
	Maximum     float64 `json:"maximum"`
	Whole       bool    `json:"whole,omitempty"`
	Description string  `json:"description,omitempty"`
}

// DecimalSpec 只传递计分边界和允许返回的文字键。字段与文字键按名称升序排列。
type DecimalSpec struct {
	Instructions string         `json:"instructions"`
	Fields       []DecimalField `json:"fields"`
	TextKeys     []string       `json:"textKeys,omitempty"`
}

// hundredths 将精确十进制分数换算为百分之一单位。
func hundredths(x float64) (int64, bool) {
	n := x * 100
	if math.IsNaN(n) || n < 0 || n > 100_000_000 || math.Abs(n-math.Round(n)) > 1e-7 {
		return 0, false
	}
	return int64(math.Round(n)), true
}

// rows 按评分维度读取条目并校验分值边界。
func (d DecimalSpec) rows() ([]Row, bool) {
	if len(d.Fields) == 0 || len(d.Fields) > 256 || !utf8.ValidString(d.Instructions) || strings.ContainsAny(d.Instructions, "\x00\uFFFD") {
		return nil, false
	}
	rows := make([]Row, len(d.Fields))
	seen := map[string]bool{}
	for i, f := range d.Fields {
		lo, ok := hundredths(f.Minimum)
		hi, valid := hundredths(f.Maximum)
		if !ok || !valid || hi <= 0 || lo > hi || f.Whole && (hi%100 != 0 || lo%100 != 0) ||
			!key.MatchString(f.Key) || i > 0 && d.Fields[i-1].Key >= f.Key || !utf8.ValidString(f.Description) || strings.ContainsAny(f.Description, "\x00\uFFFD") {
			return nil, false
		}
		desc := f.Description
		if desc == "" {
			desc = f.Key
		}
		seen[f.Key] = true
		rows[i] = Row{Key: f.Key, Description: desc, Whole: f.Whole, Min: lo, Max: hi}
	}
	for i, k := range d.TextKeys {
		if seen[k] || !textOk(k, 256) || !utf8.ValidString(k) || i > 0 && d.TextKeys[i-1] >= k {
			return nil, false
		}
	}
	return rows, true
}

// Prompt 返回受限的声明数据。固定系统指令由独立的受审模板注入。
func (d DecimalSpec) Prompt() (string, bool) {
	if _, ok := d.rows(); !ok {
		return "", false
	}
	raw, err := json.Marshal(d)
	return string(raw), err == nil && len(raw) <= 16000
}

var decimalSyntax = regexp.MustCompile(`^(0|[1-9][0-9]{0,6})(\.[0-9]{1,2})?$`)

// Parse 先对原始数字词法验精度，再核对行范围。禁止浮点舍入掩盖越界值。
func (d DecimalSpec) Parse(raw string, limit int) (map[string]any, bool) {
	rows, ok := d.rows()
	if !ok || len(raw) == 0 || len(raw) > limit || !utf8.ValidString(raw) {
		return nil, false
	}
	numeric := make(map[string]Row, len(rows))
	for _, row := range rows {
		numeric[row.Key] = row
	}
	texts := make(map[string]bool, len(d.TextKeys))
	for _, k := range d.TextKeys {
		texts[k] = true
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	first, err := decoder.Token()
	if err != nil || first != json.Delim('{') {
		return nil, false
	}
	result := map[string]any{}
	for decoder.More() {
		token, err := decoder.Token()
		k, ok := token.(string)
		if err != nil || !ok || result[k] != nil {
			return nil, false
		}
		value, err := decoder.Token()
		if err != nil {
			return nil, false
		}
		if row, ok := numeric[k]; ok {
			number, ok := value.(json.Number)
			if !ok || !decimalSyntax.MatchString(number.String()) {
				return nil, false
			}
			v, err := number.Float64()
			if err != nil || !row.Allows(int64(math.Round(v*100))) {
				return nil, false
			}
			result[k] = v
			delete(numeric, k)
		} else if text, ok := value.(string); ok && texts[k] && !strings.ContainsAny(text, "\x00\uFFFD") {
			result[k] = text
		} else {
			return nil, false
		}
	}
	end, err := decoder.Token()
	if err != nil || end != json.Delim('}') || len(numeric) > 0 {
		return nil, false
	}
	if _, err = decoder.Token(); err != io.EOF {
		return nil, false
	}
	return result, true
}

// ParseDecimalTurn 核对单轮委托中相互独立的计分说明与匿名材料。
// 真实来源可以只保留裁剪后的标题，合成样本仍须提供可归并的非空内容。
func ParseDecimalTurn(prompt, material string) (Input, bool) {
	var d DecimalSpec
	if !strict([]byte(prompt), 16000, &d) {
		return Input{}, false
	}
	expected, ok := d.Prompt()
	if !ok || expected != prompt {
		return Input{}, false
	}
	var body map[string]any
	if !strict([]byte(material), 64000, &body) || len(body) != 2 || !Anonymous(body) {
		return Input{}, false
	}
	title, hasTitle := body["title"].(string)
	content, hasContent := body["content"].(map[string]any)
	if !hasTitle || !hasContent || len(content) == 0 && strings.TrimSpace(title) == "" {
		return Input{}, false
	}
	encoded, err := json.Marshal(body)
	if err != nil || string(encoded) != material {
		return Input{}, false
	}
	rows, ok := d.rows()
	return Input{Rows: rows, Family: family(content), User: prompt + "\n\n[资料片段]\n" + material, decimal: &d}, ok
}
