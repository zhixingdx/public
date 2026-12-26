package scoreproposal

import (
	"math"
	"testing"
)

func TestComparison(t *testing.T) {
	a := map[string]int64{"one": 4, "two": 2}
	b := map[string]int64{"one": 2, "two": 4}
	c, ok := Compare(a, b)
	if !ok || c != (Comparison{Compared: 2, Higher: 1, Lower: 1, SameTotalChanged: true}) ||
		!c.ValidDecision("modified") || !c.ValidDecision("rejected") || c.ValidDecision("accepted") {
		t.Fatal("总分相同仍须识别分项反转")
	}
	c, ok = Compare(a, a)
	if !ok || c.SameTotalChanged || c.ValidDecision("modified") || !c.ValidDecision("rejected") ||
		!c.ValidDecision("accepted") || c.ValidDecision("") {
		t.Fatal("不能从同分推定采纳")
	}
	for _, bad := range []map[string]int64{nil, {"one": 2}, {"one": 2, "three": 4}, {"one": -1, "two": 1}, {"one": math.MaxInt64, "two": 1}} {
		if _, ok = Compare(a, bad); ok {
			t.Fatal("错误材料不能形成分母")
		}
	}
}

func TestEffects(t *testing.T) {
	var e Effects
	if !e.Add("", Comparison{}) || e.Compared != 0 || e.Undecided != 1 {
		t.Fatal("未确认的建议不计分项")
	}
	changed := Comparison{Compared: 2, Higher: 1, Lower: 1, SameTotalChanged: true}
	if e.Add("accepted", changed) || e.Add("", changed) || e.Add("rejected", Comparison{}) || e.Add("modified", Comparison{Compared: 2, Higher: 3}) {
		t.Fatal("不得接受不可还原的核对记录")
	}
	if !e.Add("modified", changed) || !e.Add("rejected", Comparison{Compared: 2}) || !e.Add("accepted", Comparison{Compared: 1}) ||
		e != (Effects{Suggestions: 4, Accepted: 1, Modified: 1, Rejected: 1, Undecided: 1, Compared: 5, Higher: 1, Lower: 1, SameTotalChanged: 1}) {
		t.Fatal("计数错误")
	}
}
