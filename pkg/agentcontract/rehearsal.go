package agentcontract

// Rehearsal 仅用于合成的无外发过程回归。公开题面只是受审场景名，不接受脚本、URL 或任意动作。
const Rehearsal = "control-v1"

func IsRehearsal(caseID string) bool {
	switch caseID {
	case "branch-direct", "branch-read", "branch-deny",
		"loop-complete", "loop-stall", "loop-limit", "loop-budget",
		"resume-once", "resume-duplicate", "resume-revision", "resume-identity", "resume-expired", "resume-action":
		return true
	}
	return false
}
