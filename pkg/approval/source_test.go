package approval

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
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
}

func (f *fake) BatchReadSourceDecisions(ctx context.Context, q *pb.SourceDecisionsRequest, _ ...grpc.CallOption) (*pb.SourceDecisionsReply, error) {
	tenant, e := meta.GetTenantID(ctx)
	require.NoError(f.t, e)
	realm, err := meta.GetRealm(ctx)
	require.Nil(f.t, err)
	f.batches = append(f.batches, len(q.Keys))
	res := new(pb.SourceDecisionsReply)
	for _, k := range q.Keys {
		require.Equal(f.t, tenant+"/"+realm, k.BizCall.BizId)
		d := &pb.SourceDecision{Key: proto.Clone(k).(*pb.SourceDecisionKey), Receipt: &pb.ApprovalReceipt{Round: k.Round, InstanceID: k.InstanceID, State: "approved", RecordID: "last", Sequence: 7}, ProcessID: "proc", ProcessVersionID: "ver", IndependentReview: true, ActorKind: "staff", ActorID: "reviewer", Operation: "approve"}
		if f.edits != nil {
			f.edits(d)
		}
		res.Data = append(res.Data, d)
	}
	return res, nil
}
func (f *fake) SubmitApproval(ctx context.Context, q *pb.SubmitApprovalRequest, _ ...grpc.CallOption) (*pb.ApprovalReceipt, error) {
	staff, err := meta.GetRequiredStaffID(ctx)
	require.NoError(f.t, err)
	require.Equal(f.t, "author", staff)
	if f.sent == nil {
		f.sent = q
		return nil, status.Error(codes.Unavailable, "模拟提交成功后丢失回执")
	}
	require.True(f.t, proto.Equal(f.sent, q))
	return &pb.ApprovalReceipt{InstanceID: "case", Round: 2, State: "in", Sequence: 6}, nil
}

func example(t *testing.T) (Source, Ref, *fake) {
	f := &fake{t: t}
	return Source{Policy: Policy{Service: "shared-example", Action: "publish", ProcessCode: "example:publish", IndependentReview: true, ApplyMode: "automatic", Callback: true}, Client: f},
		Ref{Tenant: "east", Realm: "demo", BusinessID: "east/demo", Applicant: "author", InstanceID: "case", Round: 2, Sequence: 6, CommandID: "key", ProcessID: "proc", State: "in"}, f
}

func TestRecoveryAndManualReview(t *testing.T) {
	s, r, f := example(t)
	r.State = "sending"
	r.Round = 1
	r.Sequence = 5
	raw, err := s.Freeze(r, "材料", new(structpb.Struct))
	require.NoError(t, err)
	require.Error(t, s.Resolve(t.Context(), r, raw, false).Err)
	require.Equal(t, s.Service, f.sent.Callback.TaskQueue.Name)
	require.True(t, s.Resolve(t.Context(), r, raw, false).Apply)
	s.ApplyMode = "manual"
	v := s.Resolve(t.Context(), r, raw, false)
	require.NoError(t, v.Err)
	require.Equal(t, "approved", v.Receipt.State)
	require.False(t, v.Apply)
	r.CommandID = "another"
	require.ErrorIs(t, s.Resolve(t.Context(), r, raw, false).Err, ErrEvidence)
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
		func(d *pb.SourceDecision) { d.ActorID = "author" },
		func(d *pb.SourceDecision) { d.ActorKind = "service" },
		func(d *pb.SourceDecision) { d.Operation = "auto_approve" },
		func(d *pb.SourceDecision) { d.Key.CommandID = "old" },
		func(d *pb.SourceDecision) { d.Key.BizCall.Service = "other" },
		func(d *pb.SourceDecision) { d.Receipt.Round-- },
		func(d *pb.SourceDecision) { d.Receipt.Sequence = 5 },
		func(d *pb.SourceDecision) { d.Receipt.RecordID = "" },
		func(d *pb.SourceDecision) { d.IndependentReview = false },
		func(d *pb.SourceDecision) { d.ProcessID = "other" },
		func(d *pb.SourceDecision) { d.ProcessVersionID = "" },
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
