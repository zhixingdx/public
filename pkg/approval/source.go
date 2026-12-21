// Package approval 为业务服务提供来源审批接入。所有状态均以审批中心回读为准。
package approval

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"

	common "github.com/zhixingdx/public/api/apicommon/v1"
	pb "github.com/zhixingdx/public/api/shared/approval/v1"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	taskqueue "go.temporal.io/api/taskqueue/v1"
	workflowservice "go.temporal.io/api/workflowservice/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

var (
	ErrEvidence = errors.New("审批来源或轮次证据不匹配")
	ErrProcess  = errors.New("未找到唯一的审批流程")
)

type Policy struct {
	Service, Action, ProcessCode string
	IndependentReview, Callback  bool
	ApplyMode                    string
}

type Ref struct {
	Tenant, Realm, Applicant, BusinessID, CommandID, ProcessID, InstanceID, State string
	Round, Sequence, ExpiresAt                                                    int64
}

type Source struct {
	Policy
	Client pb.SharedApprovalManagePlusClient
}

func (s Source) valid() bool {
	return s.Client != nil && s.Service != "" && s.Action != "" && s.ProcessCode != "" && (s.ApplyMode == "automatic" || s.ApplyMode == "manual")
}

func (s Source) scoped(ctx context.Context, tenant, realm string) context.Context {
	return meta.ForceInjectRealm(meta.SetClientServiceID(meta.ForceInjectTenantID(ctx, tenant), s.Service), realm)
}

// Process 只允许精确选择渠道中指定所有者的唯一流程。
func (s Source) Process(ctx context.Context, tenant, realm, owner string) (string, error) {
	if !s.valid() || tenant == "" || realm == "" {
		return "", ErrProcess
	}
	if owner == "" {
		owner = tenant
	}
	res, err := s.Client.ListSourceProcesses(s.scoped(ctx, tenant, realm), &pb.ProcessCatalogRequest{Page: 1, PageSize: 2, Code: s.ProcessCode, OwnerTenantID: owner})
	if err != nil {
		return "", err
	}
	if len(res.GetData()) != 1 || res.HasMore || res.Data[0].GetCode() != s.ProcessCode || res.Data[0].OwnerTenantID != owner || res.Data[0].Id == "" {
		return "", ErrProcess
	}
	return res.Data[0].Id, nil
}

func (s Source) command(r Ref, action string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(s.Service+"\x00"+s.Action+"\x00"+r.Tenant+"\x00"+r.Realm+"\x00"+action+"\x00"+r.CommandID)))
}
func (s Source) key(r Ref, callback string) *pb.SourceDecisionKey {
	return &pb.SourceDecisionKey{BizCall: &common.BizCallRequest{Service: s.Service, Action: s.Action, BizId: r.BusinessID}, ApplicantID: r.Applicant, CommandID: s.command(r, "create"), InstanceID: r.InstanceID, Round: r.Round, CallbackRecordID: callback}
}

func (s Source) bound(r Ref) bool {
	return s.valid() && r.Tenant != "" && r.Realm != "" && r.Applicant != "" && r.BusinessID != "" && r.ProcessID != "" && r.CommandID != "" && r.Round >= 0 && r.Sequence >= 0 && (r.InstanceID == "" && r.Round == 0 && r.Sequence == 0 || r.InstanceID != "" && r.Round > 0 && r.Sequence > 0)
}

// Freeze 在本地事务中保存返回的请求，丢回执时原样重放，不重新组装材料。
func (s Source) Freeze(r Ref, title string, material *structpb.Struct) ([]byte, error) {
	if !s.bound(r) || title == "" || material == nil || r.State != "sending" {
		return nil, ErrEvidence
	}
	q := &pb.SubmitApprovalRequest{CommandID: s.command(r, "create"), ProcessID: r.ProcessID, BizCall: s.key(r, "").BizCall, Title: title, Material: material, IndependentReview: s.IndependentReview, ExpiresAt: r.ExpiresAt, PreviousInstanceID: r.InstanceID, ExpectedSequence: r.Sequence}
	if s.Callback {
		q.Callback = &workflowservice.StartWorkflowExecutionRequest{TaskQueue: &taskqueue.TaskQueue{Name: s.Service}}
	}
	return proto.MarshalOptions{Deterministic: true}.Marshal(q)
}

type Result struct {
	Receipt *pb.ApprovalReceipt
	Err     error
	// Apply 仅在本轮已通过且允许自动生效时为真。人工执行由业务端另外鉴权。
	Apply bool
}

func (s Source) verify(r Ref, k *pb.SourceDecisionKey, d *pb.SourceDecision) Result {
	rec := d.GetReceipt()
	bad := Result{Err: ErrEvidence}
	if !proto.Equal(d.GetKey(), k) || rec.GetInstanceID() == "" || rec.InstanceID != r.InstanceID || rec.RecordID == "" || rec.Round != r.Round || rec.Sequence < r.Sequence || d.ProcessID != r.ProcessID || d.ProcessVersionID == "" || d.IndependentReview != s.IndependentReview || d.Operation == "" {
		return bad
	}
	if r.State == "approved" && rec.State != "approved" {
		return bad
	}
	switch rec.State {
	case "approved":
		if d.Operation != "approve" || d.ActorID == "" || s.IndependentReview && (d.ActorKind != "staff" || d.ActorID == r.Applicant) {
			return bad
		}
	case "pending", "in", "suspended", "rejected", "returned", "withdrawn", "expired", "cancelled":
	default:
		return bad
	}
	return Result{Receipt: proto.Clone(rec).(*pb.ApprovalReceipt), Apply: rec.State == "approved" && s.ApplyMode == "automatic"}
}

const BatchSize = 50

// Read 对每个渠道和租户独立批查。无效条目、网络故障不会污染另一批的决定。
func (s Source) Read(ctx context.Context, refs []Ref) []Result {
	return s.read(ctx, refs, "")
}
func (s Source) read(ctx context.Context, refs []Ref, callback string) []Result {
	out := make([]Result, len(refs))
	type scope struct{ tenant, realm string }
	groups := map[scope][]int{}
	for i, r := range refs {
		out[i].Err = ErrEvidence
		if !s.bound(r) || r.InstanceID == "" || r.State == "sending" {
			continue
		}
		k := scope{r.Tenant, r.Realm}
		groups[k] = append(groups[k], i)
	}
	for k, indices := range groups {
		for len(indices) > 0 {
			n := min(BatchSize, len(indices))
			batch := indices[:n]
			indices = indices[n:]
			q := &pb.SourceDecisionsRequest{}
			for _, i := range batch {
				q.Keys = append(q.Keys, s.key(refs[i], callback))
			}
			res, err := s.Client.BatchReadSourceDecisions(s.scoped(ctx, k.tenant, k.realm), q)
			for j, i := range batch {
				if err != nil {
					out[i].Err = err
				} else if len(res.GetData()) == n {
					out[i] = s.verify(refs[i], q.Keys[j], res.Data[j])
				}
			}
		}
	}
	return out
}

// Resolve 首次发送和主动撤回均需回读，不能将提交回执作为批准依据。
func (s Source) Resolve(ctx context.Context, r Ref, frozen []byte, withdraw bool) Result {
	if !s.bound(r) {
		return Result{Err: ErrEvidence}
	}
	if r.State == "sending" {
		q := new(pb.SubmitApprovalRequest)
		if proto.Unmarshal(frozen, q) != nil {
			return Result{Err: ErrEvidence}
		}
		want, err := s.Freeze(r, q.Title, q.Material)
		if err != nil || string(want) != string(frozen) {
			return Result{Err: ErrEvidence}
		}
		rec, err := s.Client.SubmitApproval(meta.SetStaffID(s.scoped(ctx, r.Tenant, r.Realm), r.Applicant), q)
		if err != nil {
			switch status.Code(err) {
			case codes.InvalidArgument, codes.PermissionDenied, codes.NotFound:
				return Result{Receipt: &pb.ApprovalReceipt{InstanceID: r.InstanceID, Sequence: r.Sequence, Round: r.Round, State: "invalid"}}
			}
			return Result{Err: err}
		}
		if rec.GetInstanceID() == "" || r.InstanceID != "" && r.InstanceID != rec.InstanceID || rec.Round != r.Round+1 || rec.Sequence <= r.Sequence {
			return Result{Err: ErrEvidence}
		}
		r.InstanceID, r.Round, r.Sequence, r.State = rec.InstanceID, rec.Round, rec.Sequence, rec.State
	}
	return s.advance(ctx, r, s.Read(ctx, []Ref{r})[0], withdraw)
}

func (s Source) advance(ctx context.Context, r Ref, v Result, withdraw bool) Result {
	for attempt := 0; attempt < 2; attempt++ {
		if v.Err != nil || v.Receipt.State != "pending" && !(withdraw && v.Receipt.State == "in") {
			return v
		}
		action := "submit"
		if withdraw {
			action = "withdraw"
		}
		r.Sequence = v.Receipt.Sequence
		_, err := s.Client.ActOnSourceApproval(meta.SetStaffID(s.scoped(ctx, r.Tenant, r.Realm), r.Applicant), &pb.ApprovalCommand{InstanceID: r.InstanceID, ExpectedSequence: r.Sequence, CommandID: s.command(r, action), Action: action})
		if err != nil && status.Code(err) != codes.Aborted && status.Code(err) != codes.FailedPrecondition {
			return Result{Err: err}
		}
		v = s.Read(ctx, []Ref{r})[0]
	}
	if withdraw && v.Err == nil && (v.Receipt.State == "in" || v.Receipt.State == "pending") {
		return Result{Err: ErrEvidence}
	}
	return v
}
