package resourcemetadata

import (
	"encoding/hex"
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"
	apicommon "github.com/zhixingdx/public/api/apicommon/v1"
	"google.golang.org/protobuf/proto"
)

// predicateExpression 构造单个查询叶子的公共 PB 测试表达式。
func predicateExpression(space, name, operator string, values ...string) *apicommon.ResourceMetadataExpression {
	return &apicommon.ResourceMetadataExpression{Expression: &apicommon.ResourceMetadataExpression_Predicate{
		Predicate: &apicommon.ResourceMetadataPredicate{Space: space, Name: name, Operator: operator, Values: values},
	}}
}

// allExpression 构造 all_of 公共 PB 测试表达式。
func allExpression(expressions ...*apicommon.ResourceMetadataExpression) *apicommon.ResourceMetadataExpression {
	return &apicommon.ResourceMetadataExpression{Expression: &apicommon.ResourceMetadataExpression_AllOf{
		AllOf: &apicommon.ResourceMetadataExpressionGroup{Expressions: expressions},
	}}
}

// anyExpression 构造 any_of 公共 PB 测试表达式。
func anyExpression(expressions ...*apicommon.ResourceMetadataExpression) *apicommon.ResourceMetadataExpression {
	return &apicommon.ResourceMetadataExpression{Expression: &apicommon.ResourceMetadataExpression_AnyOf{
		AnyOf: &apicommon.ResourceMetadataExpressionGroup{Expressions: expressions},
	}}
}

// TestNormalizeExpressionOperators 验证六类字符串操作符的值数量和规范排序合同。
func TestNormalizeExpressionOperators(t *testing.T) {
	tests := []struct {
		name     string
		expr     *apicommon.ResourceMetadataExpression
		wantVals []string
	}{
		{name: "EQ", expr: predicateExpression("edu.course", "is_live", OperatorEQ, "true"), wantVals: []string{"true"}},
		{name: "ANY", expr: predicateExpression("edu.course", "course_type", OperatorContainsAny, "recorded", "live", "live"), wantVals: []string{"live", "recorded"}},
		{name: "ALL", expr: predicateExpression("edu.course", "course_type", OperatorContainsAll, "b", "a"), wantVals: []string{"a", "b"}},
		{name: "NONE", expr: predicateExpression("edu.course", "course_type", OperatorContainsNone, "b", "a"), wantVals: []string{"a", "b"}},
		{name: "EXISTS", expr: predicateExpression("edu.course", "course_type", OperatorExists), wantVals: []string{}},
		{name: "NOT_EXISTS", expr: predicateExpression("edu.course", "course_type", OperatorNotExists), wantVals: []string{}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			normalized, hash, err := NormalizeExpression(test.expr, Limits{})
			require.NoError(t, err)
			require.Equal(t, test.wantVals, normalized.GetPredicate().Values)
			require.Regexp(t, regexp.MustCompile(`^[0-9a-f]{64}$`), hash)
		})
	}
}

// TestExpressionCanonicalGolden 验证字符串 operator、p/a/o array wire、排序和 hash 稳定。
func TestExpressionCanonicalGolden(t *testing.T) {
	expression := allExpression(
		predicateExpression("edu.course", "is_live", OperatorEQ, "true"),
		predicateExpression("edu.course", "course_type", OperatorContainsAny, "recorded", "live", "live"),
	)
	permuted := allExpression(
		predicateExpression("edu.course", "course_type", OperatorContainsAny, "live", "recorded"),
		predicateExpression("edu.course", "is_live", OperatorEQ, "true"),
	)

	normalized, hash, err := NormalizeExpression(expression, Limits{})
	require.NoError(t, err)
	other, otherHash, err := NormalizeExpression(permuted, Limits{})
	require.NoError(t, err)
	require.True(t, proto.Equal(normalized, other))
	require.Equal(t, hash, otherHash)
	canonical, err := CanonicalExpression(expression, Limits{})
	require.NoError(t, err)
	require.Equal(t, `["a",[["p","edu.course","course_type","contains_any",["live","recorded"]],["p","edu.course","is_live","eq",["true"]]]]`, string(canonical))
	require.Equal(t, "e7dad116218af773272a6f91fed2c2f54ebff575229278079c9343e857d67034", hash)
}

// TestExpressionCanonicalEscapingAndEmptyValues 验证 JSON 转义和无值操作符固定编码为空数组。
func TestExpressionCanonicalEscapingAndEmptyValues(t *testing.T) {
	canonical, err := CanonicalExpression(predicateExpression("edu.course", "subject", OperatorEQ, "<数学&é>"), Limits{})
	require.NoError(t, err)
	require.Equal(t, `["p","edu.course","subject","eq",["\u003c数学\u0026é\u003e"]]`, string(canonical))

	canonical, err = CanonicalExpression(anyExpression(predicateExpression("edu.course", "course_type", OperatorExists)), Limits{})
	require.NoError(t, err)
	require.Equal(t, `["o",[["p","edu.course","course_type","exists",[]]]]`, string(canonical))
}

// TestNormalizeExpressionDoesNotMutateInput 验证规范化只返回新 PB 树，不改写请求对象。
func TestNormalizeExpressionDoesNotMutateInput(t *testing.T) {
	expression := predicateExpression("edu.course", "course_type", OperatorContainsAny, "b", "a", "a")
	original := proto.Clone(expression)
	normalized, _, err := NormalizeExpression(expression, Limits{})
	require.NoError(t, err)
	require.True(t, proto.Equal(expression, original))
	require.Equal(t, []string{"a", "b"}, normalized.GetPredicate().Values)
}

// TestNormalizeExpressionRejectsInvalidShapes 验证空分支、空组、操作符和值数量错误在 Repo 前失败。
func TestNormalizeExpressionRejectsInvalidShapes(t *testing.T) {
	tests := []struct {
		name string
		expr *apicommon.ResourceMetadataExpression
	}{
		{name: "nil 表达式", expr: nil},
		{name: "空表达式", expr: &apicommon.ResourceMetadataExpression{}},
		{name: "空 predicate", expr: &apicommon.ResourceMetadataExpression{Expression: &apicommon.ResourceMetadataExpression_Predicate{}}},
		{name: "空 AND", expr: allExpression()},
		{name: "空 OR", expr: anyExpression()},
		{name: "未知操作符", expr: predicateExpression("edu.course", "course_type", "RESOURCE_METADATA_OPERATOR_EQ", "a")},
		{name: "EQ 缺值", expr: predicateExpression("edu.course", "course_type", OperatorEQ)},
		{name: "EQ 多值", expr: predicateExpression("edu.course", "course_type", OperatorEQ, "a", "b")},
		{name: "ANY 缺值", expr: predicateExpression("edu.course", "course_type", OperatorContainsAny)},
		{name: "EXISTS 带值", expr: predicateExpression("edu.course", "course_type", OperatorExists, "a")},
		{name: "空 space", expr: predicateExpression("", "course_type", OperatorEQ, "a")},
		{name: "过长 name", expr: predicateExpression("edu.course", string(make([]byte, 64)), OperatorEQ, "a")},
		{name: "空 value", expr: predicateExpression("edu.course", "course_type", OperatorEQ, "")},
		{name: "value 前导空白", expr: predicateExpression("edu.course", "course_type", OperatorEQ, " a")},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, _, err := NormalizeExpression(test.expr, Limits{})
			require.ErrorIs(t, err, ErrInvalidExpression)
		})
	}
}

// TestNormalizeExpressionAcceptsBusinessOwnedNames 验证通用层不替行业 Schema 限制标识符风格。
func TestNormalizeExpressionAcceptsBusinessOwnedNames(t *testing.T) {
	expression := predicateExpression("Edu Course", "course.type", OperatorEQ, "a")
	_, _, err := NormalizeExpression(expression, Limits{})
	require.NoError(t, err)
}

// TestNormalizeExpressionRejectsDuplicateLeaf 验证同组内完全相同的规范叶子不会被静默去重。
func TestNormalizeExpressionRejectsDuplicateLeaf(t *testing.T) {
	expression := anyExpression(
		predicateExpression("edu.course", "course_type", OperatorContainsAny, "a", "b"),
		predicateExpression("edu.course", "course_type", OperatorContainsAny, "b", "a", "a"),
	)
	_, _, err := NormalizeExpression(expression, Limits{})
	require.ErrorIs(t, err, ErrInvalidExpression)
}

// TestNormalizeExpressionLimits 验证默认硬上限、服务收紧和深度/叶子/值总量预算。
func TestNormalizeExpressionLimits(t *testing.T) {
	require.Equal(t, Limits{MaxDepth: 3, MaxLeaves: 32, MaxValuesPerPredicate: 32, MaxValues: 128}, DefaultLimits())
	tooDeep := allExpression(allExpression(allExpression(predicateExpression("edu.course", "course_type", OperatorEQ, "a"))))
	_, _, err := NormalizeExpression(tooDeep, Limits{})
	require.ErrorIs(t, err, ErrLimitExceeded)
	twoLeaves := allExpression(
		predicateExpression("edu.course", "stage", OperatorEQ, "primary"),
		predicateExpression("edu.course", "subject", OperatorEQ, "math"),
	)
	_, _, err = NormalizeExpression(twoLeaves, Limits{MaxLeaves: 1})
	require.ErrorIs(t, err, ErrLimitExceeded)
	values := make([]string, 33)
	for index := range values {
		values[index] = "v" + hex.EncodeToString([]byte{byte(index)})
	}
	_, _, err = NormalizeExpression(predicateExpression("edu.course", "course_type", OperatorContainsAny, values...), Limits{})
	require.ErrorIs(t, err, ErrLimitExceeded)
	fourValues := allExpression(
		predicateExpression("edu.course", "course_type", OperatorContainsAny, "a", "b"),
		predicateExpression("edu.course", "subject", OperatorContainsAny, "c", "d"),
	)
	_, _, err = NormalizeExpression(fourValues, Limits{MaxValues: 3})
	require.ErrorIs(t, err, ErrLimitExceeded)
	_, _, err = NormalizeExpression(predicateExpression("edu.course", "stage", OperatorEQ, "primary"), Limits{MaxDepth: 4})
	require.ErrorIs(t, err, ErrInvalidLimits)
}

// FuzzNormalizeExpressionOrder 验证 values 和同类子表达式重排不会改变规范 hash。
func FuzzNormalizeExpressionOrder(f *testing.F) {
	f.Add([]byte("left"), []byte("right"))
	f.Fuzz(func(t *testing.T, left, right []byte) {
		if len(left) > 64 {
			left = left[:64]
		}
		if len(right) > 64 {
			right = right[:64]
		}
		leftValue := "v-" + hex.EncodeToString(left)
		rightValue := "v-" + hex.EncodeToString(right)
		first := allExpression(
			predicateExpression("edu.course", "course_type", OperatorContainsAny, leftValue, rightValue, leftValue),
			predicateExpression("edu.course", "stage", OperatorEQ, "primary"),
		)
		second := allExpression(
			predicateExpression("edu.course", "stage", OperatorEQ, "primary"),
			predicateExpression("edu.course", "course_type", OperatorContainsAny, rightValue, leftValue),
		)
		_, firstHash, firstErr := NormalizeExpression(first, Limits{})
		_, secondHash, secondErr := NormalizeExpression(second, Limits{})
		require.NoError(t, firstErr)
		require.NoError(t, secondErr)
		require.Equal(t, firstHash, secondHash)
	})
}
