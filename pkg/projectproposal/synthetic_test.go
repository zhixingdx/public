package projectproposal

import (
	"reflect"
	"strings"
	"testing"
)

func TestSyntheticCanonical(t *testing.T) {
	in := Input{Goal: "确定交付情况", Facts: []Fact{{ID: "a", Kind: "task", Content: "设备到场，验收仍需排期"}, {ID: "b", Kind: "record", Content: "已确认"}}}
	raw, ok := Synthetic(in)
	if !ok {
		t.Fatal("valid synthetic rejected")
	}
	if got, ok := ParseSynthetic(raw); !ok || !reflect.DeepEqual(in, got) {
		t.Fatal("canonical round trip")
	}
	for _, invalid := range []string{" " + raw, raw + "{}", strings.Replace(raw, "Goal", "goal", 1), `{"Expected":"a",` + raw[1:], `{"Goal":"leak",` + raw[1:], strings.Repeat("x", 65537)} {
		if _, ok := ParseSynthetic(invalid); ok {
			t.Fatal("non-canonical sample accepted")
		}
	}
	text, ok := ProgressPrompt(in)
	if !ok || strings.Count(text, "[资料片段]") != 2 || strings.Index(text, "设备到场") >= strings.Index(text, "已确认") {
		t.Fatal("facts reordered or lost")
	}
	in.Question = "人工提示"
	if _, ok := Synthetic(in); ok {
		t.Fatal("unexpected question")
	}
	in.Question = ""
	in.Goal = strings.Repeat("a", 7990)
	in.Facts[0].Content = strings.Repeat("b", 59000)
	if _, ok := ProgressPrompt(in); ok {
		t.Fatal("oversize prompt")
	}
}
