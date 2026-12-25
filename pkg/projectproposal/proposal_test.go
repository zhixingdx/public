package projectproposal

import (
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	const answer = `{"text":"已验收","sources":["a"]}`
	const plan = `{"items":[{"kind":"task","title":"核对结果","criteria":"收到回执"}]}`
	for _, tc := range []struct {
		op, raw string
		ok      bool
	}{
		{"draftProgress", answer, true},
		{"askProject", answer, true},
		{"previewPlan", plan, true},
		{"unknown", answer, false},
		{"draftProgress", plan, false},
		{"previewPlan", answer, false},
		{"draftProgress", answer + "{}", false},
		{"draftProgress", `{"text":"计划","sources":["a"],"publish":true}`, false},
		{"draftProgress", `{"text":" ","sources":["a"]}`, false},
		{"draftProgress", `{"text":"计划","sources":["a","a"]}`, false},
		{"askProject", `{"text":"计划","sources":["b"]}`, false},
		{"previewPlan", strings.Replace(plan, "task", "publish", 1), false},
		{"previewPlan", strings.Replace(plan, "核对结果", `核对\n结果`, 1), false},
		{"previewPlan", strings.Replace(plan, "核对结果", strings.Repeat("长", 201), 1), false},
		{"previewPlan", strings.Replace(plan, "收到回执", "", 1), false},
	} {
		if _, ok := Parse(tc.raw, tc.op, []string{"a"}); ok != tc.ok {
			t.Errorf("%s 判定有误，输入 %.90s", tc.op, tc.raw)
		}
	}
	if MaterialChanged(17, 17) || !MaterialChanged(17, 18) {
		t.Fatal("项目复核必须使用生成时的修订")
	}
}
