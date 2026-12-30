// Package approval 为业务服务提供来源审批接入。所有决定均以审批中心回读为准。
package approval

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	common "github.com/zhixingdx/public/api/apicommon/v1"
	pb "github.com/zhixingdx/public/api/shared/approval/v1"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	"github.com/zhixingdx/public/pkg/objectstore"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var (
	ErrEvidence = errors.New("审批来源或轮次证据不匹配")
	ErrProcess  = errors.New("未找到唯一可用的审批绑定")
)

type Policy struct {
	Service, Action, ProcessCode, MaterialVersion string
	IndependentReview                             bool
	ApplyMode                                     string
}

// Ref 来自来源本地的冻结记录。RequestDigest 覆盖业务对象、目标、权限基准及待执行内容。
type Ref struct {
	Tenant, Realm, Applicant, ApplicantType, IdentityCode       string
	BusinessID, CommandID, InstanceID, RelatedInstanceID, State string
	DecisionID, RequestDigest, MaterialDigest                   string
	Round, Sequence, ExpiresAt                                  int64
	Binding                                                     *pb.SourceBinding
	Submitter                                                   *pb.AccountRef
}

type Source struct {
	Policy
	Client pb.ApprovalInternalServiceClient
}

func (s Source) valid() bool {
	return s.Client != nil && s.Service != "" && s.Action != "" && s.ProcessCode != "" && s.MaterialVersion != "" && (s.ApplyMode == "automatic" || s.ApplyMode == "manual")
}

func (s Source) scoped(ctx context.Context, tenant, realm string) context.Context {
	return meta.ForceInjectRealm(meta.SetClientServiceID(meta.ForceInjectTenantID(ctx, tenant), s.Service), realm)
}

func (s Source) validBinding(b *pb.SourceBinding) bool {
	return b.GetProcessId() != "" && b.ProcessVersionId != "" && b.SchemaVersionId != "" && b.BindingHash != "" && b.ApplyMode == s.ApplyMode && b.MaterialVersion == s.MaterialVersion && b.IndependentReview == s.IndependentReview
}

// Binding 仅在新申请时查询。重放和补正沿用本地已经冻结的版本。
func (s Source) Binding(ctx context.Context, tenant, realm string) (*pb.SourceBinding, error) {
	if !s.valid() || tenant == "" || realm == "" {
		return nil, ErrProcess
	}
	response, err := s.Client.ResolveBinding(s.scoped(ctx, tenant, realm), &pb.ResolveBindingRequest{Code: s.ProcessCode, Action: s.Action, MaterialVersion: s.MaterialVersion})
	if err != nil {
		return nil, err
	}
	b := response.AsSourceBinding()
	if !s.validBinding(b) {
		return nil, ErrProcess
	}
	return b, nil
}

func (s Source) command(r Ref, action string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join([]string{s.Service, s.Action, r.Tenant, r.Realm, action, r.CommandID}, "\x00"))))
}

// CommandID 让同一笔附件准备和提交使用相同的远端幂等命令。
func (s Source) CommandID(r Ref) string { return s.command(r, "submit") }

func (r Ref) account() *pb.AccountRef {
	return &pb.AccountRef{TenantId: r.Tenant, Type: r.ApplicantType, Id: r.Applicant, IdentityCode: r.IdentityCode}
}
func validAccount(a *pb.AccountRef, tenant string) bool {
	return a.GetId() != "" && a.TenantId == tenant && (a.Type == "staff" && a.IdentityCode == "" || a.Type == "member" && a.IdentityCode != "")
}
func validDigest(v string) bool {
	if len(v) != 64 || strings.ToLower(v) != v {
		return false
	}
	_, err := hex.DecodeString(v)
	return err == nil
}
func (s Source) key(r Ref) *pb.SourceDecisionKey {
	return &pb.SourceDecisionKey{BizCall: &common.BizCallRequest{Service: s.Service, Action: s.Action, BizId: r.BusinessID}, ApplicantId: r.Applicant, Applicant: r.account(), CommandId: s.CommandID(r), InstanceId: r.InstanceID, Round: r.Round}
}
func (s Source) bound(r Ref) bool {
	return s.valid() && s.validBinding(r.Binding) && r.Tenant != "" && r.Realm != "" && validAccount(r.account(), r.Tenant) && (r.Submitter == nil || validAccount(r.Submitter, r.Tenant)) && r.BusinessID != "" && r.CommandID != "" && validDigest(r.RequestDigest) &&
		(r.InstanceID == "" && r.Round == 0 && r.Sequence == 0 || r.InstanceID != "" && r.Round > 0 && r.Sequence > 0)
}

// Freeze 填写材料摘要，来源事务必须同时保存更新后的 Ref 和返回的原始请求。
func (s Source) Freeze(r *Ref, title string, material *structpb.Struct) ([]byte, error) {
	return s.FreezeRequest(r, &pb.SubmitApprovalRequest{Title: title, Material: material})
}

// FreezeRequest 只接受标题、材料和已经授权的附件。账号、命令和策略从受信来源记录填写。
func (s Source) FreezeRequest(r *Ref, in *pb.SubmitApprovalRequest) ([]byte, error) {
	if r == nil || !s.bound(*r) || strings.TrimSpace(in.GetTitle()) == "" || in.Material == nil || r.State != "sending" || r.InstanceID != "" && r.RelatedInstanceID != "" {
		return nil, ErrEvidence
	}
	var content any = in.Material.AsMap()
	if len(in.Attachments) > 0 {
		ids := map[string]bool{}
		items := make([]map[string]string, 0, len(in.Attachments))
		for _, a := range in.Attachments {
			if a.GetId() == "" || ids[a.Id] || !validDigest(a.Sha256) {
				return nil, ErrEvidence
			}
			ids[a.Id] = true
			items = append(items, map[string]string{"id": a.Id, "sha256": a.Sha256})
		}
		slices.SortFunc(items, func(a, b map[string]string) int { return strings.Compare(a["id"], b["id"]) })
		content = map[string]any{"material": content, "attachments": items}
	}
	data, err := json.Marshal(content)
	if err != nil {
		return nil, err
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(data))
	if r.MaterialDigest != "" && r.MaterialDigest != digest {
		return nil, ErrEvidence
	}
	q := &pb.SubmitApprovalRequest{CommandId: s.CommandID(*r), ProcessId: r.Binding.ProcessId, Binding: r.Binding, BizCall: s.key(*r).BizCall, Applicant: r.account(), Submitter: r.Submitter, Title: in.Title, Material: in.Material, Attachments: in.Attachments, IndependentReview: s.IndependentReview, PreviousInstanceId: r.InstanceID, PreviousRound: r.Round, ExpectedSequence: r.Sequence, RelatedInstanceId: r.RelatedInstanceID, RequestDigest: r.RequestDigest, MaterialDigest: digest}
	// 来源冻结记录以毫秒保存，未设置时由审批流程计算截止时刻。
	if r.ExpiresAt != 0 {
		q.ExpiresAt = timestamppb.New(time.UnixMilli(r.ExpiresAt))
		if r.ExpiresAt < 0 || !q.ExpiresAt.IsValid() {
			return nil, ErrEvidence
		}
	}
	if q.Submitter == nil {
		q.Submitter = q.Applicant
	}
	frozen, err := proto.MarshalOptions{Deterministic: true}.Marshal(q)
	if err != nil {
		return nil, err
	}
	r.MaterialDigest = digest
	return frozen, nil
}

type Result struct {
	Receipt *pb.ApprovalReceipt
	Err     error
	// Apply 只允许自动执行。人工执行先在领域入口重新鉴权，再回读并核对 Executable。
	Apply, Executable bool
}

func (s Source) verify(r Ref, k *pb.SourceDecisionKey, d *pb.SourceDecision) Result {
	rec := d.GetReceipt()
	bad := Result{Err: ErrEvidence}
	if !proto.Equal(d.GetKey(), k) || rec.GetInstanceId() == "" || rec.InstanceId != r.InstanceID || rec.Round != r.Round || rec.Sequence < r.Sequence ||
		!proto.Equal(r.Binding, d.Binding) || d.RequestDigest != r.RequestDigest || d.MaterialDigest != r.MaterialDigest || r.DecisionID != "" && r.DecisionID != d.DecisionId ||
		r.State == "approved" && rec.State != "approved" || r.State == "returned" && !ReturnUpdate(rec.State) || d.DecisionId != rec.DecisionId {
		return bad
	}
	switch rec.State {
	case "approved":
		if d.DecisionId == "" || d.EvidenceHash == "" || s.IndependentReview && !d.IndependentSatisfied {
			return bad
		}
	case "in_review", "blocked", "returned", "rejected", "withdrawn", "expired", "terminated":
		if d.ExecutionAllowed {
			return bad
		}
	default:
		return bad
	}
	can := rec.State == "approved" && d.ExecutionAllowed && rec.ExecutionState != "applied" && rec.ExecutionState != "invalid"
	return Result{Receipt: proto.CloneOf(rec), Apply: can && s.ApplyMode == "automatic", Executable: can}
}

const BatchSize = 50

// Read 对每个渠道和租户独立批查。无效条目、网络故障不会污染另一批的决定。
func (s Source) Read(ctx context.Context, refs []Ref) []Result {
	out := make([]Result, len(refs))
	type scope struct{ tenant, realm string }
	groups := map[scope][]int{}
	for i, r := range refs {
		out[i].Err = ErrEvidence
		if !s.bound(r) || !validDigest(r.MaterialDigest) || r.InstanceID == "" || r.State == "sending" {
			continue
		}
		k := scope{r.Tenant, r.Realm}
		groups[k] = append(groups[k], i)
	}
	read := func(ctx context.Context, k scope, indices []int) {
		for len(indices) > 0 {
			n := min(BatchSize, len(indices))
			batch := indices[:n]
			indices = indices[n:]
			q := &pb.BatchReadDecisionsRequest{}
			for _, i := range batch {
				q.Keys = append(q.Keys, s.key(refs[i]))
			}
			res, err := s.Client.BatchReadDecisions(s.scoped(ctx, k.tenant, k.realm), q)
			for j, i := range batch {
				if err != nil {
					out[i].Err = err
				} else if len(res.GetData()) == n {
					out[i] = s.verify(refs[i], q.Keys[j], res.Data[j])
				}
			}
		}
	}
	// 最多 50 项的后台页并行处理不同范围。前台请求沿用调用方的时间预算。
	if !Claimed(ctx) || len(groups) < 2 {
		for k, indices := range groups {
			read(ctx, k, indices)
		}
		return out
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, 10)
	for k, indices := range groups {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			call, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			read(call, k, indices)
		})
	}
	wg.Wait()
	return out
}

// Resolve 同步提交、重放或撤回。提交回执只能用来定位本轮，不能直接触发生效。
func (s Source) Resolve(ctx context.Context, r Ref, frozen []byte, withdraw bool) Result {
	bad := Result{Err: ErrEvidence}
	if !s.bound(r) || !validDigest(r.MaterialDigest) {
		return bad
	}
	call := s.asApplicant(ctx, r)
	if r.State == "sending" {
		q := new(pb.SubmitApprovalRequest)
		if proto.Unmarshal(frozen, q) != nil {
			return bad
		}
		want, err := s.FreezeRequest(&r, q)
		if err != nil || !bytes.Equal(want, frozen) {
			return bad
		}
		var rec *pb.ApprovalReceipt
		if r.InstanceID != "" {
			var response *pb.ResubmitResponse
			response, err = s.Client.Resubmit(call, q.AsResubmitRequest())
			rec = response.AsApprovalReceipt()
		} else {
			var response *pb.SubmitResponse
			response, err = s.Client.Submit(call, q.AsSubmitRequest())
			rec = response.AsApprovalReceipt()
		}
		if err != nil {
			switch status.Code(err) {
			case codes.InvalidArgument, codes.PermissionDenied, codes.NotFound:
				return Result{Receipt: &pb.ApprovalReceipt{InstanceId: r.InstanceID, Sequence: r.Sequence, Round: r.Round, State: "invalid"}}
			}
			return Result{Err: err}
		}
		if rec.GetInstanceId() == "" || r.InstanceID != "" && r.InstanceID != rec.InstanceId || rec.Round != r.Round+1 || rec.Sequence <= r.Sequence {
			return bad
		}
		r.InstanceID, r.Round, r.Sequence, r.State = rec.InstanceId, rec.Round, rec.Sequence, rec.State
	}
	if withdraw {
		if r.InstanceID == "" || !Withdrawable(r.State) {
			return bad
		}
		// 分派、提醒和已读会先于来源轮询推进序号。只在原来源键、原轮次及状态均未变时使用新序号。
		// 已转入补正或终态时仅同步结果，不替用户发起另一状态的撤回。
		current := s.Read(ctx, []Ref{r})[0]
		if current.Err != nil || current.Receipt.GetState() != r.State || current.Receipt.DecisionId != r.DecisionID {
			return current
		}
		_, err := s.Client.Withdraw(call, &pb.WithdrawRequest{Key: s.key(r), CommandId: s.command(r, "withdraw"), ExpectedSequence: current.Receipt.Sequence})
		if err != nil && status.Code(err) != codes.Aborted && status.Code(err) != codes.FailedPrecondition && status.Code(err) != codes.AlreadyExists {
			return Result{Err: err}
		}
	}
	return s.Read(ctx, []Ref{r})[0]
}

func validReportCode(s string, maxLen int) bool {
	if len(s) > maxLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		valid := ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '_' || ch == '.' || ch == '/' || ch == ':' || ch == '-'
		if !valid {
			return false
		}
	}
	return true
}

// Execution 构建最小回报。来源须在同一业务事务内保存，提交后再调用 Report。
func (s Source) Execution(r Ref, state, reasonCode, businessRef string, revision int64) (*pb.ExecutionReport, error) {
	if !s.bound(r) || r.InstanceID == "" || r.DecisionID == "" || revision < 1 || !validReportCode(reasonCode, 63) || !validReportCode(businessRef, 127) {
		return nil, ErrEvidence
	}
	switch state {
	case "pending", "manual", "staged", "applied", "invalid", "retry", "blocked":
	default:
		return nil, ErrEvidence
	}
	return &pb.ExecutionReport{Key: s.key(r), DecisionId: r.DecisionID, State: state, ReasonCode: reasonCode, BusinessRef: businessRef, RequestDigest: r.RequestDigest, Revision: revision}, nil
}

func (s Source) Report(ctx context.Context, tenant, realm string, q *pb.ExecutionReport) error {
	k := q.GetKey()
	if !s.valid() || tenant == "" || realm == "" || k.GetBizCall().GetService() != s.Service || k.BizCall.Action != s.Action || !validAccount(k.Applicant, tenant) || k.ApplicantId != k.Applicant.Id || k.InstanceId == "" || k.Round < 1 || q.DecisionId == "" || q.Revision < 1 || !validDigest(q.RequestDigest) {
		return ErrEvidence
	}
	rec, err := s.Client.ReportExecution(s.scoped(ctx, tenant, realm), q.AsReportExecutionRequest())
	if err != nil {
		return err
	}
	if rec.GetInstanceId() != k.InstanceId || rec.Round != k.Round || rec.DecisionId != q.DecisionId || rec.ExecutionRevision < q.Revision || rec.ExecutionRevision == q.Revision && rec.ExecutionState != q.State {
		return ErrEvidence
	}
	return nil
}

// Equal 比较锁内重读的来源轮次，避免把两个独立解码的 PB 按指针地址比较。
func (r Ref) Equal(other Ref) bool {
	if !proto.Equal(r.Binding, other.Binding) || !proto.Equal(r.Submitter, other.Submitter) {
		return false
	}
	r.Binding, other.Binding, r.Submitter, other.Submitter = nil, nil, nil, nil
	return r == other
}

// PrepareAttachment 绑定申请账号、目标流程、来源动作和原提交命令，不允许调用方指定目标服务或对象地址。
func (s Source) PrepareAttachment(ctx context.Context, r Ref, field, name, contentType string, sizeBytes int64) (*pb.AttachmentUploadReply, error) {
	if !s.bound(r) || r.State != "sending" || field == "" || name == "" || contentType == "" || sizeBytes <= 0 {
		return nil, ErrEvidence
	}
	q := &pb.PrepareAttachmentRequest{Type: contentType, SizeBytes: sizeBytes, ProcessId: r.Binding.ProcessId, CommandId: s.CommandID(r), Name: name, Field: field, InstanceId: r.InstanceID, BizCall: s.key(r).BizCall, Applicant: r.account()}
	v, err := s.Client.PrepareAttachment(s.asApplicant(ctx, r), q)
	if err != nil {
		return nil, objectstore.NormalizeUploadError(err)
	}
	if v.GetId() == "" || v.TemporaryUrl == "" || v.UploadUrl == "" {
		return nil, ErrEvidence
	}
	return v.AsAttachmentUploadReply(), nil
}

func (s Source) asApplicant(ctx context.Context, r Ref) context.Context {
	call := s.scoped(ctx, r.Tenant, r.Realm)
	if r.ApplicantType == "staff" {
		return meta.SetStaffID(call, r.Applicant)
	}
	return meta.SetIdentity(meta.SetMemberID(call, r.Applicant), r.IdentityCode)
}
