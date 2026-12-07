package resourcemetadata

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"

	apicommon "github.com/zhixingdx/public/api/apicommon/v1"
)

const (
	// OperatorEQ 要求键包含唯一给定值。
	OperatorEQ = "eq"
	// OperatorContainsAny 要求键至少包含一个给定值。
	OperatorContainsAny = "contains_any"
	// OperatorContainsAll 要求键包含全部给定值。
	OperatorContainsAll = "contains_all"
	// OperatorContainsNone 要求键不包含任何给定值，键不存在也满足。
	OperatorContainsNone = "contains_none"
	// OperatorExists 要求键至少有一条 value 行。
	OperatorExists = "exists"
	// OperatorNotExists 要求键没有 value 行。
	OperatorNotExists = "not_exists"
)

// Limits 限制表达式深度、叶子数、单叶值数和整树值数。
// 零值使用通用硬上限；正值只能收紧，不能放宽。
type Limits struct {
	MaxDepth              int
	MaxLeaves             int
	MaxValuesPerPredicate int
	MaxValues             int
}

type normalizedExpression struct {
	expression *apicommon.ResourceMetadataExpression
	canonical  []byte
	leaves     int
	values     int
}

// DefaultLimits 返回规范冻结的通用表达式硬上限。
func DefaultLimits() Limits {
	return Limits{
		MaxDepth:              3,
		MaxLeaves:             32,
		MaxValuesPerPredicate: 32,
		MaxValues:             128,
	}
}

// NormalizeExpression 校验并规范化公共 PB 表达式，返回递归排序后的新树和小写 SHA-256。
func NormalizeExpression(expression *apicommon.ResourceMetadataExpression, limits Limits) (*apicommon.ResourceMetadataExpression, string, error) {
	normalized, err := normalizeExpressionRoot(expression, limits)
	if err != nil {
		return nil, "", err
	}
	digest := sha256.Sum256(normalized.canonical)
	return normalized.expression, hex.EncodeToString(digest[:]), nil
}

// CanonicalExpression 返回 encoding/json.Marshal 生成的 p/a/o 无空白 array wire。
// 它与 NormalizeExpression 使用同一校验和排序路径，供 cursor/golden 对比而不引入额外领域模型。
func CanonicalExpression(expression *apicommon.ResourceMetadataExpression, limits Limits) ([]byte, error) {
	normalized, err := normalizeExpressionRoot(expression, limits)
	if err != nil {
		return nil, err
	}
	return append([]byte(nil), normalized.canonical...), nil
}

// normalizeExpressionRoot 归一化服务预算并从深度一开始构造表达式。
func normalizeExpressionRoot(expression *apicommon.ResourceMetadataExpression, limits Limits) (normalizedExpression, error) {
	normalizedLimits, err := normalizeLimits(limits)
	if err != nil {
		return normalizedExpression{}, err
	}
	normalized, err := normalizeExpressionNode(expression, normalizedLimits, 1)
	if err != nil {
		return normalizedExpression{}, err
	}
	// 根节点允许直接使用 predicate，所以整树预算必须在根路径再兜底一次。
	if normalized.leaves > normalizedLimits.MaxLeaves {
		return normalizedExpression{}, fmt.Errorf("%w: 叶子数超过 %d", ErrLimitExceeded, normalizedLimits.MaxLeaves)
	}
	if normalized.values > normalizedLimits.MaxValues {
		return normalizedExpression{}, fmt.Errorf("%w: values 总数超过 %d", ErrLimitExceeded, normalizedLimits.MaxValues)
	}
	return normalized, nil
}

// normalizeLimits 用硬上限填充零值，并拒绝服务放宽公共预算。
func normalizeLimits(limits Limits) (Limits, error) {
	hard := DefaultLimits()
	values := []struct {
		name  string
		value *int
		hard  int
	}{
		{name: "MaxDepth", value: &limits.MaxDepth, hard: hard.MaxDepth},
		{name: "MaxLeaves", value: &limits.MaxLeaves, hard: hard.MaxLeaves},
		{name: "MaxValuesPerPredicate", value: &limits.MaxValuesPerPredicate, hard: hard.MaxValuesPerPredicate},
		{name: "MaxValues", value: &limits.MaxValues, hard: hard.MaxValues},
	}
	for _, item := range values {
		if *item.value == 0 {
			*item.value = item.hard
		}
		if *item.value < 1 || *item.value > item.hard {
			return Limits{}, fmt.Errorf("%w: %s 必须在 1..%d", ErrInvalidLimits, item.name, item.hard)
		}
	}
	return limits, nil
}

// normalizeExpressionNode 递归校验 oneof、预算和完全重复子表达式，并生成稳定字节。
func normalizeExpressionNode(expression *apicommon.ResourceMetadataExpression, limits Limits, depth int) (normalizedExpression, error) {
	if depth > limits.MaxDepth {
		return normalizedExpression{}, fmt.Errorf("%w: 表达式深度超过 %d", ErrLimitExceeded, limits.MaxDepth)
	}
	if expression == nil {
		return normalizedExpression{}, fmt.Errorf("%w: Expression 不能为空", ErrInvalidExpression)
	}
	switch typed := expression.Expression.(type) {
	case *apicommon.ResourceMetadataExpression_Predicate:
		return normalizePredicate(typed.Predicate, limits)
	case *apicommon.ResourceMetadataExpression_AllOf:
		return normalizeExpressionGroup("a", typed.AllOf, limits, depth)
	case *apicommon.ResourceMetadataExpression_AnyOf:
		return normalizeExpressionGroup("o", typed.AnyOf, limits, depth)
	default:
		return normalizedExpression{}, fmt.Errorf("%w: Expression 必须恰好设置 predicate、allOf 或 anyOf", ErrInvalidExpression)
	}
}

// normalizePredicate 校验操作符和值数量，并按 UTF-8 字节去重排序 values。
func normalizePredicate(predicate *apicommon.ResourceMetadataPredicate, limits Limits) (normalizedExpression, error) {
	if predicate == nil {
		return normalizedExpression{}, fmt.Errorf("%w: Predicate 不能为空", ErrInvalidExpression)
	}
	if err := validateSpace(predicate.Space); err != nil {
		return normalizedExpression{}, fmt.Errorf("%w: %v", ErrInvalidExpression, err)
	}
	if err := validateName(predicate.Name); err != nil {
		return normalizedExpression{}, fmt.Errorf("%w: %v", ErrInvalidExpression, err)
	}
	if len(predicate.Values) > limits.MaxValuesPerPredicate {
		return normalizedExpression{}, fmt.Errorf("%w: 单叶 values 超过 %d", ErrLimitExceeded, limits.MaxValuesPerPredicate)
	}
	// 即使 EXISTS/NOT_EXISTS 没有值，也保留非 nil 空切片，确保 canonical JSON 稳定为 []。
	values := append([]string{}, predicate.Values...)
	for _, value := range values {
		if err := validateValue(value); err != nil {
			return normalizedExpression{}, fmt.Errorf("%w: %v", ErrInvalidExpression, err)
		}
	}
	slices.Sort(values)
	values = slices.Compact(values)
	switch predicate.Operator {
	case OperatorEQ:
		if len(values) != 1 {
			return normalizedExpression{}, fmt.Errorf("%w: EQ 必须有一个 value", ErrInvalidExpression)
		}
	case OperatorContainsAny, OperatorContainsAll, OperatorContainsNone:
		if len(values) == 0 {
			return normalizedExpression{}, fmt.Errorf("%w: %s 操作符至少需要一个 value", ErrInvalidExpression, predicate.Operator)
		}
	case OperatorExists, OperatorNotExists:
		if len(values) != 0 {
			return normalizedExpression{}, fmt.Errorf("%w: %s 操作符不能携带 value", ErrInvalidExpression, predicate.Operator)
		}
	default:
		return normalizedExpression{}, fmt.Errorf("%w: 未知操作符 %q", ErrInvalidExpression, predicate.Operator)
	}
	normalizedPredicate := &apicommon.ResourceMetadataPredicate{
		Space:    predicate.Space,
		Name:     predicate.Name,
		Operator: predicate.Operator,
		Values:   values,
	}
	canonical, err := json.Marshal([]any{"p", normalizedPredicate.Space, normalizedPredicate.Name, normalizedPredicate.Operator, normalizedPredicate.Values})
	if err != nil {
		return normalizedExpression{}, fmt.Errorf("%w: 编码 predicate 失败: %v", ErrInvalidExpression, err)
	}
	return normalizedExpression{
		expression: &apicommon.ResourceMetadataExpression{
			Expression: &apicommon.ResourceMetadataExpression_Predicate{Predicate: normalizedPredicate},
		},
		canonical: canonical,
		leaves:    1,
		values:    len(values),
	}, nil
}

// normalizeExpressionGroup 规范化同类子表达式并按完整 canonical 字节排序。
func normalizeExpressionGroup(tag string, group *apicommon.ResourceMetadataExpressionGroup, limits Limits, depth int) (normalizedExpression, error) {
	if group == nil || len(group.Expressions) == 0 {
		return normalizedExpression{}, fmt.Errorf("%w: %s 组不能为空", ErrInvalidExpression, tag)
	}
	normalizedChildren := make([]normalizedExpression, 0, len(group.Expressions))
	leaves := 0
	values := 0
	for _, child := range group.Expressions {
		normalized, err := normalizeExpressionNode(child, limits, depth+1)
		if err != nil {
			return normalizedExpression{}, err
		}
		leaves += normalized.leaves
		values += normalized.values
		if leaves > limits.MaxLeaves {
			return normalizedExpression{}, fmt.Errorf("%w: 叶子数超过 %d", ErrLimitExceeded, limits.MaxLeaves)
		}
		if values > limits.MaxValues {
			return normalizedExpression{}, fmt.Errorf("%w: values 总数超过 %d", ErrLimitExceeded, limits.MaxValues)
		}
		normalizedChildren = append(normalizedChildren, normalized)
	}
	slices.SortFunc(normalizedChildren, func(left, right normalizedExpression) int {
		return bytes.Compare(left.canonical, right.canonical)
	})
	for index := 1; index < len(normalizedChildren); index++ {
		if bytes.Equal(normalizedChildren[index-1].canonical, normalizedChildren[index].canonical) {
			return normalizedExpression{}, fmt.Errorf("%w: 同组包含完全重复的子表达式", ErrInvalidExpression)
		}
	}
	normalizedExpressions := make([]*apicommon.ResourceMetadataExpression, len(normalizedChildren))
	canonicalChildren := make([]json.RawMessage, len(normalizedChildren))
	for index, child := range normalizedChildren {
		normalizedExpressions[index] = child.expression
		canonicalChildren[index] = append(json.RawMessage(nil), child.canonical...)
	}
	canonical, err := json.Marshal([]any{tag, canonicalChildren})
	if err != nil {
		return normalizedExpression{}, fmt.Errorf("%w: 编码表达式组失败: %v", ErrInvalidExpression, err)
	}
	normalizedGroup := &apicommon.ResourceMetadataExpressionGroup{Expressions: normalizedExpressions}
	normalized := &apicommon.ResourceMetadataExpression{}
	if tag == "a" {
		normalized.Expression = &apicommon.ResourceMetadataExpression_AllOf{AllOf: normalizedGroup}
	} else {
		normalized.Expression = &apicommon.ResourceMetadataExpression_AnyOf{AnyOf: normalizedGroup}
	}
	return normalizedExpression{
		expression: normalized,
		canonical:  canonical,
		leaves:     leaves,
		values:     values,
	}, nil
}
