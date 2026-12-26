package scoreproposal

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	grading "github.com/zhixingdx/public/pkg/assessmentgrading"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestAssessmentScore(t *testing.T) {
	raw := grading.Input{
		Prompt: "描述两个阶段", Materials: []string{},
		Answer:   []grading.Fragment{{Ref: "s1", Text: "合成作答甲"}, {Ref: "s2", Text: "合成作答乙"}},
		Criteria: []grading.Criterion{{Key: "second", Max: 4, Description: "第二项", Levels: []int64{0, 2, 4}}, {Key: "first", Max: 4, Description: "第一项", Levels: []int64{}}},
	}
	b, _ := json.Marshal(raw)
	in, ok := ParseSynthetic(Assessment, string(b))
	require.True(t, ok)
	require.Equal(t, string(b), in.User)
	require.Equal(t, "first", in.Rows[0].Key)
	require.False(t, in.Rows[1].Allows(1))
	require.True(t, in.Rows[0].Allows(1))
	reply := `{"criteria":[{"criterionKey":"second","suggestedUnits":4,"evidenceRefs":["s2"],"reason":"第二项依据"},{"criterionKey":"first","suggestedUnits":2,"evidenceRefs":["s1"],"reason":"第一项依据"}],"needsReview":false}`
	got, ok := in.Parse(reply)
	require.True(t, ok)
	require.Equal(t, []Score{{"first", 2}, {"second", 4}}, got)
	for _, change := range [][2]string{{`"suggestedUnits":2,`, ""}, {"s2", "outside"}, {"second", "first"}, {":4,", ":3,"}} {
		_, ok := in.Parse(strings.Replace(reply, change[0], change[1], 1))
		require.False(t, ok)
	}
	raw.Answer[0], raw.Answer[1] = raw.Answer[1], raw.Answer[0]
	raw.Prompt = "另一个题目"
	raw.Answer[0].Ref = "another"
	b, _ = json.Marshal(raw)
	other, ok := ParseSynthetic(Assessment, string(b))
	require.True(t, ok)
	require.Equal(t, in.Family, other.Family)
	_, ok = ParseSynthetic(Operations, string(b))
	require.False(t, ok)
}

func TestOperationsRubric(t *testing.T) {
	const text = `{"instructions":"评分","rubric":{"properties":{"b":{"maximum":5,"title":"分析","type":"number"},"comment":{"type":"string"},"group":{"properties":{"a":{"maximum":4,"type":"number"}},"type":"void"}}},"material":{"title":"匿名案例","content":{"essay":"合成作品"}}}`
	in, ok := ParseSynthetic(Operations, text)
	require.True(t, ok)
	require.Equal(t, []Row{{Key: "a", Max: 400, Description: "a"}, {Key: "b", Max: 500, Description: "分析"}}, in.Rows)
	require.Contains(t, in.User, separator+`{"content":{"essay":"合成作品"},"title":"匿名案例"}`)
	got, ok := in.Parse(`{"b":3.25,"a":0,"comment":"合成评语"}`)
	require.True(t, ok)
	require.Equal(t, []Score{{"a", 0}, {"b", 325}}, got)
	for _, bad := range []string{`{"a":2}`, `{"b":4,"a":2,"a":3}`, `{"b":5.01,"a":2}`, `{"a":2,"b":4.111}`, `{"b":4,"a":2,"extra":false}`} {
		_, ok := in.Parse(bad)
		require.False(t, ok)
	}
	for _, s := range []string{"我是某校唯一参赛的队长", "学 号 101", "名字 user＠test.invalid", "署名：甲", "我\u200b叫甲", "HTTP://mail.invalid", "１３８１２３４５６７８"} {
		_, ok := ParseSynthetic(Operations, strings.Replace(text, "合成作品", s, 1))
		require.False(t, ok, s)
	}
	for _, raw := range []string{text + " ", strings.Replace(text, `"rubric":`, `"expected":1,"rubric":`, 1), strings.Replace(text, `"essay":`, `"essay":0,"essay":`, 1)} {
		_, ok := ParseSynthetic(Operations, raw)
		require.False(t, ok)
	}
}

func TestOperationsDimensionLimit(t *testing.T) {
	for _, n := range []int{256, 257} {
		var in operationsInput
		props := map[string]any{}
		for i := range n {
			props[fmt.Sprintf("k%03d", i)] = map[string]any{"maximum": 1000000, "type": "number"}
		}
		in.Rubric = map[string]any{"properties": props}
		in.Material.Title = "作品"
		in.Material.Content = map[string]any{"essay": "独立作品"}
		data, err := json.Marshal(in)
		require.NoError(t, err)
		rows, ok := ParseSynthetic(Operations, string(data))
		require.Equal(t, n == 256, ok)
		if ok {
			require.Len(t, rows.Rows, n)
		}
	}
}

func TestIntegerAndMinimum(t *testing.T) {
	const text = `{"instructions":"评分","rubric":{"properties":{"a":{"maximum":5,"minimum":1,"type":"integer"},"b":{"maximum":4,"minimum":0.2,"type":"number"}}},"material":{"title":"匿名案例","content":{"essay":"合成作品"}}}`
	in, ok := ParseSynthetic(Operations, text)
	require.True(t, ok)
	require.False(t, in.Rows[0].Allows(0))
	require.False(t, in.Rows[0].Allows(150))
	require.True(t, in.Rows[0].Allows(200))
	require.False(t, in.Rows[1].Allows(19))
	require.True(t, in.Rows[1].Allows(20))
	for raw, want := range map[string]bool{`{"a":1,"b":0.2}`: true, `{"a":1.2,"b":0.2}`: false, `{"a":1,"b":0.19}`: false, `{"a":1,"b":0.2,"unknown":"x"}`: false, `{"a":0,"b":4}`: false, `{"a":1}`: false} {
		_, ok := in.Parse(raw)
		require.Equal(t, want, ok)
		var vals structpb.Struct
		require.NoError(t, vals.UnmarshalJSON([]byte(raw)))
		require.Equal(t, want, ValidOperationsScore(in.rubric, &vals))
	}
}
