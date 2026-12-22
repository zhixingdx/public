package assessmentgrading

import (
	"strings"
	"testing"
)

func TestStrictEvidence(t *testing.T) {
	raw := `{"prompt":"说明原因","materials":[],"answer":[{"ref":"p1","text":"说明"}],"criteria":[{"criterionKey":"a","maxUnits":20,"description":"方法","levels":[0,20]}]}`
	in, e := ParseInput([]byte(raw))
	if e != nil {
		t.Fatal(e)
	}
	for _, bad := range []string{raw + raw, strings.Replace(raw, "prompt", "Prompt", 1), strings.Replace(raw, "[]", "null", 1), strings.Replace(raw, "[]", "[],\"materials\":[]", 1)} {
		if _, e = ParseInput([]byte(bad)); e == nil {
			t.Fatal("错误接受非规范输入")
		}
	}
	valid := `{"criteria":[{"criterionKey":"a","suggestedUnits":20,"evidenceRefs":["p1"],"reason":"正确"}],"needsReview":false}`
	if _, e = ParseSuggestion(in, []byte(valid)); e != nil {
		t.Fatal(e)
	}
	for _, bad := range []string{strings.Replace(valid, "20", "5", 1), strings.Replace(valid, "p1", "p2", 1), strings.Replace(valid, "[\"p1\"]", "[]", 1), strings.Replace(valid, ",\"needsReview\":false", "", 1), strings.Replace(valid, "false", "false,\"publish\":true", 1)} {
		if _, e = ParseSuggestion(in, []byte(bad)); e == nil {
			t.Fatal("错误接受越权建议")
		}
	}
}
