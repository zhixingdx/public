package rubric

import "math"

// Comparison 只保留可汇总的偏差次数。不同分值单位不直接相加。
type Comparison struct {
	Compared, Higher, Lower int32
	SameTotalChanged        bool
}

// Compare 要求人工逐项给分。缺项、负分和合计越界均不可推断为零。
func Compare(suggested, reviewed map[string]int64) (Comparison, bool) {
	if len(suggested) == 0 || len(suggested) > 256 || len(suggested) != len(reviewed) {
		return Comparison{}, false
	}
	var out Comparison
	var first, second int64
	for key, x := range suggested {
		y, ok := reviewed[key]
		if !ok || key == "" || x < 0 || y < 0 || first > math.MaxInt64-x || second > math.MaxInt64-y {
			return Comparison{}, false
		}
		out.Compared++
		first += x
		second += y
		switch {
		case x > y:
			out.Higher++
		case x < y:
			out.Lower++
		}
	}
	out.SameTotalChanged = first == second && out.Higher > 0
	return out, true
}

// ValidDecision 采纳和修改必须与真实分项相符。拒绝与是否同分无关。
func (c Comparison) ValidDecision(adoption string) bool {
	if c.Compared < 1 || c.Compared > 256 || c.Higher < 0 || c.Lower < 0 ||
		c.Higher > c.Compared || c.Lower > c.Compared-c.Higher ||
		c.SameTotalChanged && (c.Higher == 0 || c.Lower == 0) {
		return false
	}
	same := c.Higher == 0 && c.Lower == 0
	return adoption == "accepted" && same || adoption == "modified" && !same || adoption == "rejected"
}

// Effects 汇总明确给分与未决定的建议。未决定只计建议数，不加入分项分母。
type Effects struct {
	Suggestions, Accepted, Modified, Rejected, Undecided int32
	Compared, Higher, Lower, SameTotalChanged            int32
}

// Add 将一次复核决定与分值差异计入效果统计。
func (e *Effects) Add(decision string, c Comparison) bool {
	if e.Suggestions == math.MaxInt32 {
		return false
	}
	if decision == "" {
		if c != (Comparison{}) {
			return false
		}
		e.Undecided++
	} else {
		if !c.ValidDecision(decision) || e.Compared > math.MaxInt32-c.Compared {
			return false
		}
		switch decision {
		case "accepted":
			e.Accepted++
		case "modified":
			e.Modified++
		case "rejected":
			e.Rejected++
		}
		e.Compared += c.Compared
		e.Higher += c.Higher
		e.Lower += c.Lower
		if c.SameTotalChanged {
			e.SameTotalChanged++
		}
	}
	e.Suggestions++
	return true
}
