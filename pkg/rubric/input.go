package rubric

import (
	"encoding/json"
	"math"
	"slices"
	"strings"
	"unicode/utf8"
)

type Input struct {
	Rows    []Row
	Family  string
	User    string
	units   *UnitInput
	decimal *DecimalSpec
}

type decimalInput struct {
	DecimalSpec
	Material struct {
		Title   string         `json:"title"`
		Content map[string]any `json:"content"`
	} `json:"material"`
}

// ParseInput 材料归属和是否获准出域由调用双方独立校验，结构档位只校验声明的技术约束。
func ParseInput(profile string, raw []byte) (Input, error) {
	if len(raw) == 0 || len(raw) > MaxInputBytes || !utf8.Valid(raw) || strings.ContainsAny(string(raw), "\x00\uFFFD") {
		return Input{}, ErrSchema
	}
	var out Input
	switch profile {
	case Units:
		in, err := ParseUnits(raw)
		if err != nil {
			return Input{}, err
		}
		wire, err := json.Marshal(in)
		if err != nil || string(wire) != string(raw) {
			return Input{}, ErrSchema
		}
		fragments := make([]any, 0, len(in.Answer))
		for _, a := range in.Answer {
			if !clean(a.Text, 0) {
				return Input{}, ErrSchema
			}
			fragments = append(fragments, a.Text)
		}
		out.units, out.Family, out.User = in, family(fragments), string(wire)
		for _, c := range in.Criteria {
			out.Rows = append(out.Rows, Row{Key: c.Key, Max: c.Max, Levels: slices.Clone(c.Levels), Description: c.Description})
		}
		slices.SortFunc(out.Rows, func(a, b Row) int { return strings.Compare(a.Key, b.Key) })
	case Decimal:
		var in decimalInput
		if !strict(raw, MaxInputBytes, &in) || strings.TrimSpace(in.Material.Title) == "" || len(in.Material.Content) == 0 {
			return Input{}, ErrSchema
		}
		data, err := json.Marshal(in)
		material := map[string]any{"title": in.Material.Title, "content": in.Material.Content}
		if err != nil || string(data) != string(raw) || !Anonymous(material) {
			return Input{}, ErrSchema
		}
		prompt, ok := in.Prompt()
		if !ok {
			return Input{}, ErrSchema
		}
		content, err := json.Marshal(material)
		if err != nil || len(content) > 64000 {
			return Input{}, ErrSchema
		}
		out, ok = ParseDecimalTurn(prompt, string(content))
		if !ok {
			return Input{}, ErrSchema
		}
	default:
		return Input{}, ErrSchema
	}
	if out.Family == "" || len(out.User) > MaxInputBytes {
		return Input{}, ErrSchema
	}
	return out, nil
}

// ParseSynthetic 只接受规范输入，合成样本和拼装后的单轮正文分别限制长度。
func ParseSynthetic(profile, raw string) (Input, bool) {
	if len(raw) > 64<<10 {
		return Input{}, false
	}
	in, err := ParseInput(profile, []byte(raw))
	if err != nil || len(in.User) > 64<<10 {
		return Input{}, false
	}
	return in, true
}

// Parse 逐项核实引用和分值，只对外投影数值。说明、证据、评语与最终决定相互独立。
func (in Input) Parse(raw string) ([]Score, bool) {
	if len(raw) == 0 || len(raw) > MaxOutputBytes || !utf8.ValidString(raw) || len(in.Rows) == 0 {
		return nil, false
	}
	byKey := map[string]int64{}
	switch {
	case in.units != nil:
		result, err := ParseSuggestion(in.units, []byte(raw))
		if err != nil {
			return nil, false
		}
		for _, d := range result.Criteria {
			byKey[d.Key] = d.Units
		}
	case in.decimal != nil:
		values, ok := in.decimal.Parse(raw, MaxOutputBytes)
		if !ok {
			return nil, false
		}
		for _, f := range in.decimal.Fields {
			byKey[f.Key] = int64(math.Round(values[f.Key].(float64) * 100))
		}
	default:
		return nil, false
	}
	scores := make([]Score, len(in.Rows))
	if len(byKey) != len(scores) {
		return nil, false
	}
	for i, r := range in.Rows {
		n, ok := byKey[r.Key]
		if !ok || !r.Allows(n) {
			return nil, false
		}
		scores[i] = Score{r.Key, n}
		delete(byKey, r.Key)
	}
	return scores, true
}
