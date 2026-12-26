package scoreproposal

import (
	"encoding/json"
	"io"
	"math"
	"regexp"
	"strings"
	"unicode/utf8"

	"google.golang.org/protobuf/types/known/structpb"
)

var scoreDecimal = regexp.MustCompile(`^(0|[1-9][0-9]{0,6})(\.[0-9]{1,2})?$`)

// operationFields 供送模、独立盲评与最终解析共用。仅接受可以精确复现的计分区间。
func operationFields(schema *structpb.Struct) (map[string]string, map[string]Row, bool) {
	kinds := map[string]string{}
	rows := map[string]Row{}
	limits, ok := ScoreRubric(schema)
	if !ok {
		return nil, nil, false
	}
	var collect func(map[string]any) bool
	collect = func(node map[string]any) bool {
		props, ok := node["properties"].(map[string]any)
		if !ok {
			return false
		}
		for name, v := range props {
			field, _ := v.(map[string]any)
			kind, _ := field["type"].(string)
			switch kind {
			case "void":
				if _, exists := field["properties"]; exists && !collect(field) {
					return false
				}
			case "integer", "number", "string":
				if kinds[name] != "" {
					return false
				}
				kinds[name] = kind
				if kind == "string" {
					continue
				}
				if !dimensionKey.MatchString(name) {
					return false
				}
				title, _ := field["title"].(string)
				if title == "" {
					title = name
				}
				row := Row{Key: name, Description: title, Max: limits[name], Whole: kind == "integer"}
				if raw, exists := field["minimum"]; exists {
					bound, ok := raw.(float64)
					v := bound * 100
					if !ok || v < 0 || math.Round(v) > float64(row.Max) || math.IsNaN(v) || math.Abs(v-math.Round(v)) > 1e-7 {
						return false
					}
					row.Min = int64(math.Round(v))
				}
				if row.Whole && (row.Min%100 != 0 || row.Max%100 != 0) {
					return false
				}
				rows[name] = row
			default:
				return false
			}
		}
		return true
	}
	if !collect(schema.AsMap()) {
		return nil, nil, false
	}
	return kinds, rows, true
}

// ParseAIScore 只接收量规声明的扁平分数和评语。先按原始数字词法检查精度，禁止浮点舍入掩盖越界值。
func ParseAIScore(schema *structpb.Struct, text string, limit int) (*structpb.Struct, bool) {
	if schema == nil || text == "" || len(text) > limit || !utf8.ValidString(text) {
		return nil, false
	}
	kinds, rows, ok := operationFields(schema)
	if !ok {
		return nil, false
	}
	reader := json.NewDecoder(strings.NewReader(text))
	reader.UseNumber()
	open, err := reader.Token()
	if err != nil || open != json.Delim('{') {
		return nil, false
	}
	out := &structpb.Struct{Fields: map[string]*structpb.Value{}}
	for reader.More() {
		token, err := reader.Token()
		name, ok := token.(string)
		if err != nil || !ok || out.Fields[name] != nil {
			return nil, false
		}
		value, err := reader.Token()
		if err != nil {
			return nil, false
		}
		switch kinds[name] {
		case "integer", "number":
			n, ok := value.(json.Number)
			if !ok || !scoreDecimal.MatchString(n.String()) {
				return nil, false
			}
			x, err := n.Float64()
			if err != nil || !rows[name].Allows(int64(math.Round(x*100))) {
				return nil, false
			}
			out.Fields[name] = structpb.NewNumberValue(x)
		case "string":
			s, ok := value.(string)
			if !ok {
				return nil, false
			}
			out.Fields[name] = structpb.NewStringValue(s)
		default:
			return nil, false
		}
	}
	close, err := reader.Token()
	if err != nil || close != json.Delim('}') {
		return nil, false
	}
	if _, err = reader.Token(); err != io.EOF {
		return nil, false
	}
	for key := range rows {
		if out.Fields[key] == nil {
			return nil, false
		}
	}
	return out, true
}

// ValidOperationsScore 对人工修改的 AI 建议执行与模型输出相同的量规校验。
// 先检查原始结构，拒绝无穷值和非数值被结构化编码器转成文本。
func ValidOperationsScore(schema, values *structpb.Struct) bool {
	kinds, rows, ok := operationFields(schema)
	if !ok || values == nil {
		return false
	}
	limits, ok := ScoreRubric(schema)
	if !ok {
		return false
	}
	if _, ok = ScoreHundredths(limits, values); !ok {
		return false
	}
	for k, v := range values.Fields {
		if r, has := rows[k]; has {
			if !r.Allows(int64(math.Round(v.GetNumberValue() * 100))) {
				return false
			}
			continue
		}
		if _, str := v.GetKind().(*structpb.Value_StringValue); !str || kinds[k] != "string" || !utf8.ValidString(v.GetStringValue()) {
			return false
		}
	}
	return true
}
