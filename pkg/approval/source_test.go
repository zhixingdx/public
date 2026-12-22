package approval

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zhixingdx/public/api/fault"
	pb "github.com/zhixingdx/public/api/shared/approval/v1"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

type fake struct {
	pb.SharedApprovalManagePlusClient
	t       *testing.T
	batches []int
	edits   func(*pb.SourceDecision)
	sent    *pb.SubmitApprovalRequest
	binding *pb.SourceBinding
	ack     *pb.ApprovalReceipt
}

func (f *fake) BatchReadDecisions(ctx context.Context, q *pb.SourceDecisionsRequest, _ ...grpc.CallOption) (*pb.SourceDecisionsReply, error) {
	tenant, e := meta.GetTenantID(ctx)
	require.NoError(f.t, e)
	realm, err := meta.GetRealm(ctx)
	require.Nil(f.t, err)
	f.batches = append(f.batches, len(q.Keys))
	res := new(pb.SourceDecisionsReply)
	for _, k := range q.Keys {
		require.Equal(f.t, tenant+"/"+realm, k.BizCall.BizId)
		d := &pb.SourceDecision{Binding: proto.CloneOf(f.binding), IndependentSatisfied: true, ExecutionAllowed: true, EvidenceHash: "proof", RequestDigest: strings.Repeat("a", 64), MaterialDigest: strings.Repeat("b", 64), DecisionID: "final", Key: proto.Clone(k).(*pb.SourceDecisionKey), Receipt: &pb.ApprovalReceipt{Round: k.Round, InstanceID: k.InstanceID, State: "approved", DecisionID: "final", RecordID: "last", Sequence: 7}, ProcessID: "proc", ProcessVersionID: "ver", IndependentReview: true, ActorKind: "staff", ActorID: "reviewer", Operation: "approve"}
		if f.sent != nil {
			d.MaterialDigest = f.sent.MaterialDigest
		}
		if f.edits != nil {
			f.edits(d)
		}
		res.Data = append(res.Data, d)
	}
	return res, nil
}
func (f *fake) Resubmit(ctx context.Context, q *pb.SubmitApprovalRequest, _ ...grpc.CallOption) (*pb.ApprovalReceipt, error) {
	staff, err := meta.GetRequiredStaffID(ctx)
	require.NoError(f.t, err)
	require.Equal(f.t, "author", staff)
	if f.sent == nil {
		f.sent = q
		return nil, status.Error(codes.Unavailable, "模拟提交成功后丢失回执")
	}
	require.True(f.t, proto.Equal(f.sent, q))
	return &pb.ApprovalReceipt{InstanceID: "case", Round: 2, State: "in_review", Sequence: 6}, nil
}

func example(t *testing.T) (Source, Ref, *fake) {
	f := &fake{t: t, binding: &pb.SourceBinding{ProcessID: "proc", ProcessVersionID: "ver", SchemaVersionID: "schema", BindingHash: "binding", MaterialVersion: "1", IndependentReview: true, ApplyMode: "automatic"}}
	return Source{Policy: Policy{Service: "shared-example", Action: "publish", ProcessCode: "example:publish", IndependentReview: true, MaterialVersion: "1", ApplyMode: "automatic", Callback: true}, Client: f},
		Ref{Tenant: "east", Realm: "demo", BusinessID: "east/demo", Applicant: "author", InstanceID: "case", Round: 2, Sequence: 6, CommandID: "key", ApplicantType: "staff", Binding: proto.CloneOf(f.binding), State: "in_review", RequestDigest: strings.Repeat("a", 64), MaterialDigest: strings.Repeat("b", 64)}, f
}

func TestRecoveryAndManualReview(t *testing.T) {
	s, r, f := example(t)
	r.State = "sending"
	r.Round = 1
	r.Sequence = 5
	r.MaterialDigest = ""
	raw, err := s.Freeze(&r, "材料", new(structpb.Struct))
	require.NoError(t, err)
	require.Error(t, s.Resolve(t.Context(), r, raw, false).Err)
	require.Equal(t, s.Service, f.sent.BizCall.Service)
	require.Equal(t, r.Round, f.sent.PreviousRound)
	require.True(t, s.Resolve(t.Context(), r, raw, false).Apply)
	s.ApplyMode = "manual"
	require.ErrorIs(t, s.Resolve(t.Context(), r, raw, false).Err, ErrEvidence)
	r.Binding.ApplyMode, f.binding.ApplyMode = "manual", "manual"
	r.State, r.Round, r.Sequence = "in_review", 2, 6
	v := s.Read(t.Context(), []Ref{r})[0]
	require.NoError(t, v.Err)
	require.Equal(t, "approved", v.Receipt.State)
	require.False(t, v.Apply)
	require.True(t, v.Executable)
	r.State = "sending"
	r.CommandID = "another"
	require.ErrorIs(t, s.Resolve(t.Context(), r, raw, false).Err, ErrEvidence)
}

type refuseSubmission struct {
	*fake
	err error
}

func (f *refuseSubmission) Submit(_ context.Context, q *pb.SubmitApprovalRequest, _ ...grpc.CallOption) (*pb.ApprovalReceipt, error) {
	require.Empty(f.t, q.PreviousInstanceID)
	return nil, f.err
}

func (f *refuseSubmission) Resubmit(_ context.Context, q *pb.SubmitApprovalRequest, _ ...grpc.CallOption) (*pb.ApprovalReceipt, error) {
	require.NotEmpty(f.t, q.PreviousInstanceID)
	return nil, f.err
}

func TestSubmissionConflictStaysRetryableUntilExplicitRefusal(t *testing.T) {
	for _, again := range []bool{false, true} {
		s, r, f := example(t)
		client := &refuseSubmission{fake: f}
		s.Client = client
		r.State, r.MaterialDigest = "sending", ""
		if !again {
			r.InstanceID, r.Sequence, r.Round = "", 0, 0
		}
		raw, err := s.Freeze(&r, "申请", new(structpb.Struct))
		require.NoError(t, err)
		for _, cause := range []error{fault.ErrorConflict("APPROVAL_VERSION_CONFLICT"), fault.ErrorConflict("APPROVAL_COMMAND_CONFLICT"), status.Error(codes.Unavailable, "临时故障")} {
			client.err = status.Convert(cause).Err()
			out := s.Resolve(t.Context(), r, raw, false)
			require.ErrorIs(t, out.Err, client.err)
			require.Nil(t, out.Receipt)
		}
		client.err = status.Convert(fault.ErrorBadRequest("APPROVAL_ACTION_INVALID")).Err()
		out := s.Resolve(t.Context(), r, raw, false)
		require.NoError(t, out.Err)
		require.Equal(t, "invalid", out.Receipt.State)
		require.Equal(t, r.InstanceID, out.Receipt.InstanceID)
		require.Equal(t, r.Round, out.Receipt.Round)
		require.False(t, out.Apply)
		require.False(t, out.Executable)
	}
}

func TestBatchBoundariesAndEvidence(t *testing.T) {
	s, r, f := example(t)
	rows := make([]Ref, 53)
	for i := range rows {
		rows[i] = r
	}
	rows[51].Tenant = "west"
	rows[51].BusinessID = "west/demo"
	rows[52].Realm = "other"
	rows[52].BusinessID = "east/other"
	for _, v := range s.Read(t.Context(), rows) {
		require.True(t, v.Apply)
	}
	require.ElementsMatch(t, []int{50, 1, 1, 1}, f.batches)
	for _, mutate := range []func(*pb.SourceDecision){
		func(d *pb.SourceDecision) { d.Key.Applicant.Type = "member" },
		func(d *pb.SourceDecision) { d.Key.Applicant.TenantID = "west" },
		func(d *pb.SourceDecision) { d.Key.Applicant.Id = "other" },
		func(d *pb.SourceDecision) { d.Key.BizCall.BizId = "other" },
		func(d *pb.SourceDecision) { d.Key.BizCall.Action = "other" },
		func(d *pb.SourceDecision) { d.IndependentSatisfied = false },
		func(d *pb.SourceDecision) { d.Binding.SchemaVersionID = "new" },
		func(d *pb.SourceDecision) { d.Binding.BindingHash = "other" },
		func(d *pb.SourceDecision) { d.MaterialDigest = "other" },
		func(d *pb.SourceDecision) { d.RequestDigest = "other" },
		func(d *pb.SourceDecision) { d.DecisionID = "foreign" },
		func(d *pb.SourceDecision) { d.EvidenceHash = "" },
		func(d *pb.SourceDecision) { d.Key.CommandID = "old" },
		func(d *pb.SourceDecision) { d.Key.BizCall.Service = "other" },
		func(d *pb.SourceDecision) { d.Receipt.Round-- },
		func(d *pb.SourceDecision) { d.Receipt.Sequence = 5 },
		func(d *pb.SourceDecision) { d.Receipt.DecisionID = "" },
		func(d *pb.SourceDecision) { d.Binding.IndependentReview = false },
		func(d *pb.SourceDecision) { d.Binding.ProcessID = "other" },
		func(d *pb.SourceDecision) { d.Binding.ProcessVersionID = "" },
		func(d *pb.SourceDecision) { d.Receipt.State = "applied" },
	} {
		f.edits = mutate
		v := s.Read(t.Context(), []Ref{r})[0]
		require.ErrorIs(t, v.Err, ErrEvidence)
		require.False(t, v.Apply)
	}
}
func TestCallbackRequiresReadAndScanRecovers(t *testing.T) {
	s, r, f := example(t)
	commits := 0
	job := Job[Ref]{Source: s, Scan: func(context.Context, int64, int) ([]*Ref, error) { return []*Ref{&r}, nil }, Bind: func(p *Ref) Ref { return *p }, Claim: func(context.Context, *Ref, int64) (bool, error) { return true, nil }, Commit: func(ctx context.Context, p *Ref, v Result) error {
		require.True(t, v.Apply)
		p.State = "applied"
		commits++
		return nil
	}, Report: func(err error) { t.Fatal(err) }}
	f.edits = func(d *pb.SourceDecision) {
		if d.Key.CallbackRecordID != "" {
			d.Key = nil
		}
	}
	require.ErrorIs(t, job.HandleCallback(t.Context(), &r, "east", "case", "old"), ErrEvidence)
	require.Zero(t, commits)
	job.Tick(t.Context())
	require.NoError(t, job.HandleCallback(t.Context(), &r, "east", "case", "last"))
	require.Equal(t, 1, commits)
}

func (f *fake) ReportExecution(ctx context.Context, q *pb.ExecutionReport, _ ...grpc.CallOption) (*pb.ApprovalReceipt, error) {
	tenant, e := meta.GetTenantID(ctx)
	require.NoError(f.t, e)
	require.Equal(f.t, q.Key.Applicant.TenantID, tenant)
	return f.ack, nil
}

func TestImmutableDecisionAndReport(t *testing.T) {
	s, r, f := example(t)
	f.edits = func(d *pb.SourceDecision) { d.Receipt.RecordID = "read"; d.ActorID = "author"; d.Operation = "read" }
	result := s.Read(t.Context(), []Ref{r})[0]
	require.True(t, result.Apply)
	require.Equal(t, "final", result.Receipt.DecisionID)
	r.DecisionID = "final"
	q, err := s.Execution(r, "applied", "", "version", 1)
	require.NoError(t, err)
	f.ack = proto.CloneOf(result.Receipt)
	f.ack.ExecutionState = "invalid"
	f.ack.ExecutionRevision = 1
	require.ErrorIs(t, s.Report(t.Context(), r.Tenant, r.Realm, q), ErrEvidence)
	f.ack.ExecutionState = "applied"
	require.NoError(t, s.Report(t.Context(), r.Tenant, r.Realm, q))
	require.ErrorIs(t, s.Report(t.Context(), "another", r.Realm, q), ErrEvidence)
	f.edits = func(d *pb.SourceDecision) { d.Receipt.ExecutionState = "applied" }
	require.False(t, s.Read(t.Context(), []Ref{r})[0].Apply)
	f.edits = func(d *pb.SourceDecision) { d.ExecutionAllowed = false }
	require.False(t, s.Read(t.Context(), []Ref{r})[0].Apply)
}

func TestIdentityAndFrozenMaterial(t *testing.T) {
	s, r, _ := example(t)
	r.State, r.MaterialDigest = "sending", ""
	r.ApplicantType = "member"
	_, err := s.Freeze(&r, "申请", new(structpb.Struct))
	require.ErrorIs(t, err, ErrEvidence)
	r.IdentityCode = "student"
	raw, err := s.Freeze(&r, "申请", new(structpb.Struct))
	require.NoError(t, err)
	r.ApplicantType, r.IdentityCode = "staff", ""
	require.ErrorIs(t, s.Resolve(t.Context(), r, raw, false).Err, ErrEvidence)
	r.Submitter = &pb.AccountRef{TenantID: "other", Id: "author", Type: "staff"}
	_, err = s.Freeze(&r, "申请", new(structpb.Struct))
	require.ErrorIs(t, err, ErrEvidence)
}

func TestAttachmentDigest(t *testing.T) {
	s, r, _ := example(t)
	r.State, r.MaterialDigest = "sending", ""
	a := &pb.AttachmentInput{Id: "b", Name: "2", Sha256: strings.Repeat("b", 64)}
	b := &pb.AttachmentInput{Id: "a", Name: "1", Sha256: strings.Repeat("a", 64)}
	input := &pb.SubmitApprovalRequest{Title: "材料", Material: new(structpb.Struct), Attachments: []*pb.AttachmentInput{a, b}}
	frozen, err := s.FreezeRequest(&r, input)
	require.NoError(t, err)
	require.Equal(t, "e7f7a30fd81b2f558a34e0176b9a48e85069dea96392529ef08961a6caf351fa", r.MaterialDigest)
	input.Attachments = []*pb.AttachmentInput{b, a}
	b.TemporaryURL = "temporary"
	_, err = s.FreezeRequest(&r, input)
	require.NoError(t, err)
	a.Sha256 = strings.Repeat("c", 64)
	_, err = s.FreezeRequest(&r, input)
	require.ErrorIs(t, err, ErrEvidence)
	a.Sha256 = ""
	r.MaterialDigest = ""
	_, err = s.FreezeRequest(&r, input)
	require.ErrorIs(t, err, ErrEvidence)
	input.Attachments = []*pb.AttachmentInput{b, b}
	_, err = s.FreezeRequest(&r, input)
	require.ErrorIs(t, err, ErrEvidence)
	require.NotEmpty(t, frozen)
}

func TestReturnedRoundCanOnlyClose(t *testing.T) {
	s, r, f := example(t)
	r.State, r.DecisionID = "returned", "final"
	require.False(t, Active(r.State))
	require.True(t, Withdrawable(r.State))
	require.Contains(t, ReconcileStates(), r.State)
	for _, state := range []string{"in_review", "approved", "blocked", "returned", "withdrawn", "expired", "terminated"} {
		f.edits = func(d *pb.SourceDecision) {
			d.Receipt.State = state
			d.ExecutionAllowed = state == "approved"
		}
		v := s.Read(t.Context(), []Ref{r})[0]
		require.False(t, v.Apply)
		require.False(t, v.Executable)
		switch state {
		case "returned", "withdrawn", "expired", "terminated":
			require.NoError(t, v.Err)
		default:
			require.ErrorIs(t, v.Err, ErrEvidence)
		}
	}
}

type withdrawalClient struct {
	*fake
	received []*pb.SourceWithdrawRequest
}

func (f *withdrawalClient) Withdraw(ctx context.Context, q *pb.SourceWithdrawRequest, _ ...grpc.CallOption) (*pb.ApprovalReceipt, error) {
	id, err := meta.GetRequiredStaffID(ctx)
	require.NoError(f.t, err)
	require.Equal(f.t, "author", id)
	f.received = append(f.received, proto.CloneOf(q))
	return &pb.ApprovalReceipt{InstanceID: q.Key.InstanceID, Round: q.Key.Round, State: "withdrawn", Sequence: q.ExpectedSequence + 1}, nil
}

func TestWithdrawRefreshesOnlyOriginalRound(t *testing.T) {
	s, r, f := example(t)
	client := &withdrawalClient{fake: f}
	s.Client = client
	f.edits = func(d *pb.SourceDecision) {
		d.Receipt.State = "in_review"
		d.Receipt.DecisionID, d.DecisionID = "", ""
		d.ExecutionAllowed = false
		if len(client.received) > 0 {
			d.Receipt.State = "withdrawn"
			d.Receipt.Sequence++
			d.Receipt.DecisionID, d.DecisionID = "closed", "closed"
		}
	}
	for range 2 {
		out := s.Resolve(t.Context(), r, nil, true)
		require.NoError(t, out.Err)
		require.Equal(t, "withdrawn", out.Receipt.State)
	}
	require.Len(t, client.received, 1)
	q := client.received[0]
	require.True(t, proto.Equal(s.key(r, ""), q.Key))
	require.Equal(t, s.command(r, "withdraw"), q.CommandID)
	require.EqualValues(t, 7, q.ExpectedSequence)
	for _, change := range []func(*pb.SourceDecision){
		func(d *pb.SourceDecision) { d.Receipt.Round++ },
		func(d *pb.SourceDecision) { d.Key.Round++ },
		func(d *pb.SourceDecision) { d.Key.Applicant.Id = "other" },
		func(d *pb.SourceDecision) { d.Key.CommandID = "different" },
	} {
		f.edits = func(d *pb.SourceDecision) {
			d.Receipt.State = "in_review"
			d.Receipt.DecisionID, d.DecisionID = "", ""
			d.ExecutionAllowed = false
			change(d)
		}
		require.ErrorIs(t, s.Resolve(t.Context(), r, nil, true).Err, ErrEvidence)
	}
	f.edits = func(d *pb.SourceDecision) {
		d.Receipt.State = "returned"
		d.ExecutionAllowed = false
	}
	require.Equal(t, "returned", s.Resolve(t.Context(), r, nil, true).Receipt.State)
	f.edits = nil
	require.Equal(t, "approved", s.Resolve(t.Context(), r, nil, true).Receipt.State)
	require.Len(t, client.received, 1)
}
