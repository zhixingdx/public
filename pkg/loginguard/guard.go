// Package loginguard 在身份服务本地核验口令，向 base-safe 申请并结算单次凭据校验。
package loginguard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	apicommon "github.com/zhixingdx/public/api/apicommon/v1"
	safe "github.com/zhixingdx/public/api/base/safe/v1"
	"github.com/zhixingdx/public/api/fault"
	"github.com/zhixingdx/public/pkg/identity"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	"github.com/zhixingdx/public/pkg/passwordenvelope"
	"github.com/zhixingdx/public/pkg/utils"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Remote 的整窗复位和解锁仅用于明确授权的账号恢复。
type Remote interface {
	EvaluateRiskGate(context.Context, *safe.EvaluateRiskGateRequest, ...grpc.CallOption) (*safe.EvaluateRiskGateResponse, error)
	FinishRiskGate(context.Context, *safe.FinishRiskGateRequest, ...grpc.CallOption) (*safe.FinishRiskGateResponse, error)
	ResetQuota(context.Context, *safe.ResetQuotaRequest, ...grpc.CallOption) (*safe.ResetQuotaResponse, error)
	ClearLock(context.Context, *safe.ClearLockRequest, ...grpc.CallOption) (*safe.ClearLockResponse, error)
}

// Policy 表示账户配额的窗口、锁定时长及进入图形挑战前允许的尝试数。
type Policy struct {
	Limit          uint32
	WindowSeconds  uint32
	LockSeconds    uint32
	ChallengeAfter uint32
}

// Guard 只保留身份域、动作和账号摘要。
type Guard struct {
	namespace, action, subject string
	policy                     Policy
}

// Scope 将 Safe 出站工作负载的命名空间与账号目录绑定。一个工作负载可承载独立的账号目录。
type Scope struct {
	Namespace string
	Directory string
}

// Passport 的通行证账号没有业务租户，注册和登录分别计数。
func (s Scope) Passport(action, subject string, policy Policy) Guard {
	if action != "login" && action != "join" {
		return Guard{}
	}
	return s.guard(identity.Passport, action, "", subject, policy)
}

// Staff 按部署确定的员工目录和目标租户划分窗口。目录和租户均不允许零字节。
func (s Scope) Staff(directory, tenantID, subject string) Guard {
	if !meta.ValidUnitID(directory) || strings.TrimSpace(subject) == "" {
		return Guard{}
	}
	return s.guard(identity.Staff, "login", tenantID, directory+"\x00"+subject, Policy{Limit: 5, WindowSeconds: 600, LockSeconds: 600, ChallengeAfter: 3})
}

// Member 使用已完成手机号、邮箱或用户名归一化的使用者标识。
func (s Scope) Member(tenantID, action, subject string, policy Policy) Guard {
	if action != "login-password" {
		return Guard{}
	}
	return s.guard(identity.Member, action, tenantID, strings.ToLower(strings.TrimSpace(subject)), policy)
}

// guard 以身份域、动作、租户和主体建立独立的登录保护范围。
func (s Scope) guard(domain identity.Domain, action, tenantID, subject string, p Policy) Guard {
	if !meta.ValidWorkloadName(s.Namespace) || !identity.ValidID(s.Directory) || strings.TrimSpace(subject) == "" {
		return Guard{}
	}
	if domain != identity.Passport {
		if !meta.ValidTenantID(tenantID) {
			return Guard{}
		}
		// 租户只允许可打印 ASCII，零字节可无歧义地分隔租户与账号。
		subject = tenantID + "\x00" + subject
	}
	digest := sha256.Sum256([]byte(string(domain) + "\x00" + s.Directory + "\x00" + subject))
	return Guard{namespace: s.Namespace, action: action, subject: hex.EncodeToString(digest[:]), policy: p}
}

// key 构造与安全服务共用的风控计数标识。
func (g Guard) key() *safe.GuardKey {
	return &safe.GuardKey{Namespace: g.namespace, Action: g.action, Subject: g.subject}
}

// ErrCredentialsRejected 是口令仓储的内部标记，避免把其他同为 400 的错误计成口令失败。
var ErrCredentialsRejected = errors.New("credentials rejected")

// Credentials 的 Open 由身份服务绑定到本域的口令密钥。明文只传给本地的 verify。
type Credentials struct {
	Open              func(string) (passwordenvelope.Payload, error)
	Envelope, Purpose string
	Binding           *safe.ClientBinding
	Image             *safe.VerifyImageRequest
}

// Image 仅提交完整的图形凭证，缺少输入时由安全服务判断是否要求补验。
func Image(binding *safe.ClientBinding, call *apicommon.BizCall, id, code string) *safe.VerifyImageRequest {
	if id == "" || code == "" {
		return nil
	}
	return &safe.VerifyImageRequest{Binding: binding, BizCall: call, ChallengeId: id, Answer: code}
}

// Checks 保留各端的错误分类与本地化提示。Challenge 参数指明是否已完成一次失败的凭据核验。
type Checks struct {
	Locked    func(seconds uint32) error
	Challenge func(failed bool) error
	Rejected  func(error) bool
}

// Authenticate 只有在安全服务确认预占和一次性挑战后才运行 verify。
// 登录成功仅结算本次尝试，不能复位其他请求的计数或平台锁。
func Authenticate[T any](ctx context.Context, remote Remote, g Guard, credentials Credentials, checks Checks, verify func(string) (*T, error)) (*T, error) {
	p := g.policy
	if remote == nil || g.namespace == "" || p.Limit == 0 || p.WindowSeconds == 0 || credentials.Open == nil ||
		credentials.Binding == nil || credentials.Purpose == "" || checks.Locked == nil || checks.Challenge == nil || checks.Rejected == nil || verify == nil {
		return nil, status.Error(codes.InvalidArgument, "invalid login guard")
	}
	payload, err := credentials.Open(credentials.Envelope)
	if err != nil {
		return nil, fault.ErrorBadRequest("%s", passwordenvelope.ErrInvalid)
	}
	key := g.key()
	decision, err := remote.EvaluateRiskGate(ctx, &safe.EvaluateRiskGateRequest{
		Key: key, Limit: p.Limit, WindowSeconds: p.WindowSeconds, LockSeconds: p.LockSeconds, ChallengeAfter: min(p.ChallengeAfter, p.Limit),
		SourceIp: utils.RequestSourceIP(ctx), Binding: credentials.Binding, Image: credentials.Image,
		Envelope: &safe.OpenValueRequest{Binding: credentials.Binding, Purpose: credentials.Purpose, Envelope: payload.Challenge},
	})
	if err != nil {
		return nil, err
	}
	if decision.GetAttemptId() == "" {
		if seconds := decision.GetRetryAfterSeconds(); seconds > 0 {
			return nil, denied(checks.Locked(seconds))
		}
		if decision.GetNeedCaptcha() {
			return nil, denied(checks.Challenge(false))
		}
		return nil, status.Error(codes.Unavailable, "missing risk decision")
	}
	req := &safe.FinishRiskGateRequest{Key: key, AttemptId: decision.AttemptId, Outcome: safe.RiskOutcome_RISK_OUTCOME_CANCEL}
	// 即使本地核验异常退出也尽力归还预占。已发起的结算不能改用另一种结果重试。
	settling := false
	defer func() {
		if !settling {
			_ = finish(ctx, remote, req)
		}
	}()
	// 一次性密码挑战由 passwordenvelope.Challenge 写入单字节标记。
	if decision.NeedCaptcha || decision.RetryAfterSeconds != 0 || len(decision.Value) != 1 || decision.Value[0] != 1 {
		return nil, status.Error(codes.Unavailable, "invalid risk decision")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	account, checkErr := verify(payload.Value)
	switch {
	case checkErr == nil && account != nil:
		req.Outcome = safe.RiskOutcome_RISK_OUTCOME_SUCCESS
	case checkErr == nil:
		checkErr = status.Error(codes.Internal, "missing authenticated account")
	case checks.Rejected(checkErr):
		req.Outcome = safe.RiskOutcome_RISK_OUTCOME_FAILURE
	}
	settling = true
	if err := finish(ctx, remote, req); err != nil {
		return nil, err
	}
	if checkErr != nil {
		if req.Outcome == safe.RiskOutcome_RISK_OUTCOME_FAILURE && decision.ChallengeOnFailure {
			return nil, denied(checks.Challenge(true))
		}
		return nil, checkErr
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return account, nil
}

// denied 保留已有拒绝原因并为缺失原因提供拒绝结果。
func denied(err error) error {
	if err != nil {
		return err
	}
	return status.Error(codes.PermissionDenied, "login denied")
}

// finish 保留租户上下文，客户端断开不能撤销已发生的失败。只对短暂故障用原尝试号重试一次。
func finish(ctx context.Context, remote Remote, req *safe.FinishRiskGateRequest) error {
	for i := 0; ; i++ {
		callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 1500*time.Millisecond)
		reply, err := remote.FinishRiskGate(callCtx, req)
		cancel()
		if err == nil && reply == nil {
			err = status.Error(codes.Unavailable, "missing risk settlement")
		}
		if i != 0 || (status.Code(err) != codes.Unavailable && status.Code(err) != codes.DeadlineExceeded && !errors.Is(err, context.DeadlineExceeded)) {
			return err
		}
	}
}

// Reset 仅显式恢复时清理账户窗口与操作锁，任一步失败仍尝试另一项并上报错误。
func (g Guard) Reset(ctx context.Context, remote Remote) error {
	if remote == nil || g.namespace == "" {
		return status.Error(codes.InvalidArgument, "invalid login guard")
	}
	key := g.key()
	_, resetErr := remote.ResetQuota(ctx, &safe.ResetQuotaRequest{Key: key})
	_, clearErr := remote.ClearLock(ctx, &safe.ClearLockRequest{Key: key})
	return errors.Join(resetErr, clearErr)
}
