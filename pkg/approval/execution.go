package approval

import (
	"context"
	"time"

	pb "github.com/zhixingdx/public/api/shared/approval/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// SubmissionFields 适配 Ent 的 Create 和 UpdateOne。主表开启下一轮时必须同时清除旧决定。
type SubmissionFields[T any] interface {
	SetProcessID(string) T
	SetProcessVersionID(string) T
	SetSchemaVersionID(string) T
	SetBindingHash(string) T
	SetMaterialDigest(string) T
	SetBusinessDigest(string) T
	SetIdentityCode(string) T
	SetRelatedInstanceID(string) T
	DecisionFields[T]
}

type DecisionFields[T any] interface {
	SetDecisionID(string) T
	SetApprovalState(string) T
	SetExecutionState(string) T
	SetExecutionRevision(int64) T
}

func SaveSubmission[T SubmissionFields[T]](u T, r Ref) T {
	u.SetProcessID(r.Binding.GetProcessId())
	u.SetProcessVersionID(r.Binding.GetProcessVersionId())
	u.SetSchemaVersionID(r.Binding.GetSchemaVersionId())
	u.SetBindingHash(r.Binding.GetBindingHash())
	u.SetMaterialDigest(r.MaterialDigest)
	u.SetBusinessDigest(r.RequestDigest)
	u.SetIdentityCode(r.IdentityCode)
	u.SetRelatedInstanceID(r.RelatedInstanceID)
	u.SetDecisionID("")
	u.SetApprovalState("")
	u.SetExecutionState("")
	u.SetExecutionRevision(0)
	return u
}

// SaveDecision 分开保存审批结论和执行进度。仅业务生效或条件失效时，在同一事务内追加执行回执。
func SaveDecision[T DecisionFields[T]](u T, s Source, r Ref, rec *pb.ApprovalReceipt, state, businessRef string, enqueue func(*pb.ExecutionReport) error) error {
	if rec == nil {
		return ErrEvidence
	}
	if rec.State == "invalid" {
		// 来源送审被明确拒收时没有新的中心回执，禁止把来源失效冒充审批结论。
		u.SetApprovalState("")
		return nil
	}
	u.SetApprovalState(rec.State)
	u.SetDecisionID(rec.DecisionId)
	u.SetExecutionState(rec.ExecutionState)
	u.SetExecutionRevision(rec.ExecutionRevision)
	if rec.State != "approved" || state != "applied" && state != "invalid" {
		return nil
	}
	r.InstanceID, r.Round, r.Sequence, r.DecisionID = rec.InstanceId, rec.Round, rec.Sequence, rec.DecisionId
	reason := ""
	if state == "invalid" {
		reason = "conditions_changed"
	}
	q, err := s.Execution(r, state, reason, businessRef, rec.ExecutionRevision+1)
	if err != nil {
		return err
	}
	u.SetExecutionState(state)
	u.SetExecutionRevision(q.Revision)
	return enqueue(q)
}

// DeliveryJob 的领取和确认均按原租约与尝试次数比较更新。回报失败只重投最小回执。
type DeliveryJob[T any] struct {
	Scan     func(context.Context, int64, int) ([]*T, error)
	Claim    func(context.Context, *T, int64) (bool, error)
	Deliver  func(context.Context, *T) error
	Finish   func(context.Context, *T, int64, int64) error
	Next     func(context.Context) (int64, error)
	Attempts func(*T) int64
	Report   func(error)
}

func (j DeliveryJob[T]) Tick(ctx context.Context) {
	if _, err := j.Advance(ctx); err != nil {
		j.Report(err)
	}
}

func (j DeliveryJob[T]) Advance(ctx context.Context) (time.Time, error) {
	rows, err := j.Scan(ctx, time.Now().UnixMilli(), BatchSize)
	if err != nil {
		return time.Time{}, err
	}
	for _, p := range rows {
		if ctx.Err() != nil {
			return time.Time{}, ctx.Err()
		}
		call, cancel := context.WithTimeout(ctx, 5*time.Second)
		until := time.Now().Add(45 * time.Second).UnixMilli()
		ok, e := j.Claim(call, p, until)
		if e != nil {
			cancel()
			return time.Time{}, e
		}
		if ok {
			e = j.Deliver(call, p)
			now := time.Now()
			confirmed, next := now.UnixMilli(), int64(0)
			if e != nil {
				delay := time.Second << min(max(j.Attempts(p), 0), 9)
				switch status.Code(e) {
				case codes.InvalidArgument, codes.PermissionDenied, codes.FailedPrecondition, codes.AlreadyExists:
					delay = time.Hour
				}
				confirmed, next = 0, now.Add(delay).UnixMilli()
			}
			if saveErr := j.Finish(ctx, p, confirmed, next); saveErr != nil {
				j.Report(saveErr)
			}
		}
		cancel()
		if e != nil {
			j.Report(e)
		}
	}
	return nextDue(ctx, j.Next)
}
