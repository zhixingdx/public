package scoreproposal

import (
	"math"

	"google.golang.org/protobuf/types/known/structpb"
)

// ScoreRubric 评分表的每个数字项必须有上限。Formily 布局节点不改变字段路径。
// 字符串可用于评语，评分总分只由服务端根据数字项计算。
func ScoreRubric(schema *structpb.Struct) (map[string]int64, bool) {
	limits := map[string]int64{}
	if schema == nil {
		return nil, false
	}
	var walk func(map[string]any) bool
	walk = func(node map[string]any) bool {
		props, ok := node["properties"].(map[string]any)
		if !ok {
			return false
		}
		for key, raw := range props {
			field, ok := raw.(map[string]any)
			if !ok {
				return false
			}
			switch field["type"] {
			case "void":
				if _, has := field["properties"]; has && !walk(field) {
					return false
				}
			case "number", "integer":
				max, ok := field["maximum"].(float64)
				if !ok || max <= 0 || max > 1000000 || math.Abs(math.Round(max*100)-max*100) > 1e-7 || limits[key] > 0 {
					return false
				}
				limits[key] = int64(math.Round(max * 100))
			case "string":
			default:
				return false
			}
		}
		return true
	}
	if !walk(schema.AsMap()) || len(limits) == 0 || len(limits) > 256 {
		return nil, false
	}
	return limits, true
}

// ScoreHundredths 拒绝漏项、负分、越界值及超过两位小数的分值。
func ScoreHundredths(limits map[string]int64, values *structpb.Struct) (int64, bool) {
	var total int64
	if len(limits) == 0 || values == nil {
		return 0, false
	}
	for key, max := range limits {
		number, ok := values.GetFields()[key].GetKind().(*structpb.Value_NumberValue)
		if !ok {
			return 0, false
		}
		x := number.NumberValue * 100
		if math.IsInf(x, 0) || math.IsNaN(x) || x < 0 || math.Abs(x-math.Round(x)) > 1e-7 || math.Round(x) > float64(max) {
			return 0, false
		}
		total += int64(math.Round(x))
	}
	return total, true
}
