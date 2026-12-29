package loginguard

import (
	"context"

	safe "github.com/zhixingdx/public/api/base/safe/v1"
	"github.com/zhixingdx/public/pkg/utils"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// BeginPasskey 只为生成一次性公钥挑战检查设备及风险，不涉及口令信封。
// 启动挑战本身不能算作登录成功或失败，必须在回包前归还预占。
func BeginPasskey(ctx context.Context, remote Remote, g Guard, binding *safe.ClientBinding, image *safe.VerifyImageRequest, checks Checks, begin func() error) (err error) {
	p := g.policy
	if remote == nil || g.namespace == "" || p.Limit == 0 || p.WindowSeconds == 0 || binding == nil ||
		checks.Locked == nil || checks.Challenge == nil || begin == nil {
		return status.Error(codes.InvalidArgument, "invalid login guard")
	}
	key := g.key()
	decision, err := remote.EvaluateRiskGate(ctx, &safe.EvaluateRiskGateRequest{
		Key: key, Limit: p.Limit, WindowSeconds: p.WindowSeconds, LockSeconds: p.LockSeconds, ChallengeAfter: min(p.ChallengeAfter, p.Limit),
		SourceIp: utils.RequestSourceIP(ctx), Binding: binding, Image: image,
	})
	if err != nil {
		return err
	}
	if decision.GetAttemptId() == "" {
		if seconds := decision.GetRetryAfterSeconds(); seconds > 0 {
			return denied(checks.Locked(seconds))
		}
		if decision.GetNeedCaptcha() {
			return denied(checks.Challenge(false))
		}
		return status.Error(codes.Unavailable, "missing risk decision")
	}
	req := &safe.FinishRiskGateRequest{Key: key, AttemptId: decision.AttemptId, Outcome: safe.RiskOutcome_RISK_OUTCOME_CANCEL}
	defer func() {
		if e := finish(ctx, remote, req); e != nil {
			err = e
		}
	}()
	if decision.NeedCaptcha || decision.RetryAfterSeconds != 0 || len(decision.Value) != 0 {
		return status.Error(codes.Unavailable, "invalid risk decision")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := begin(); err != nil {
		return err
	}
	return ctx.Err()
}
