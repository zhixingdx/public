package interaction

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"

	apicommon "github.com/zhixingdx/public/api/apicommon/v1"
	pb "github.com/zhixingdx/public/api/base/stat/v1"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	"google.golang.org/grpc"
)

type counterFunc func(*pb.CountMapOpRequest) error

func (f counterFunc) CountMapOp(_ context.Context, req *pb.CountMapOpRequest, _ ...grpc.CallOption) (*apicommon.Bool, error) {
	return &apicommon.Bool{Value: true}, f(req)
}

func TestRefreshUsesCommittedCountsAndZero(t *testing.T) {
	var calls, loads int
	client := counterFunc(func(req *pb.CountMapOpRequest) error {
		calls++
		if req.Service != "shared-content" || req.Action != "article" || len(req.Ops) != 1 || len(req.Ops[0].Ops) != 2 {
			t.Fatal(req)
		}
		ops := req.Ops[0].Ops
		if ops[0].Ops[0].Type != "reset" || ops[1].Ops[0].Type != "reset" {
			t.Fatal(req)
		}
		if calls == 1 {
			return errors.New("timeout")
		}
		if calls == 3 && (ops[0].Ops[0].Value != 0 || ops[1].Ops[0].Value != 2) {
			t.Fatal(req)
		}
		return nil
	})
	err := Refresh(t.Context(), client, "a", "shared-content", "article", []string{"id"}, []string{"like", "dislike"}, func(context.Context) (Counts, error) {
		loads++
		if loads < 3 {
			return Counts{"id": {"like": 1}}, nil
		}
		return Counts{"id": {"dislike": 2}}, nil
	})
	if err != nil || calls != 3 || loads != 5 {
		t.Fatal(err, calls, loads)
	}
}

func TestRefreshBoundedOnOutage(t *testing.T) {
	calls := 0
	err := Refresh(t.Context(), counterFunc(func(*pb.CountMapOpRequest) error { calls++; return errors.New("offline") }), "a", "svc", "entry", []string{"x"}, []string{"favorite"}, func(context.Context) (Counts, error) { return Counts{}, nil })
	if err == nil || calls != 3 {
		t.Fatal(err, calls)
	}
}

// 同租户同绝对值可合并，跨租户、不同数值和浏览增量各自独立。
func TestSharedCounterOnlyMergesIdenticalResets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		release := make(chan struct{})
		client := &SharedCounter{Client: counterFunc(func(*pb.CountMapOpRequest) error {
			calls.Add(1)
			<-release
			return nil
		})}
		submit := func(tenant, op string, n int64) {
			ctx := meta.ForceInjectTenantID(t.Context(), tenant)
			req := &pb.CountMapOpRequest{Service: "shared-content", Action: "article", Ops: []*pb.CountMapKeyOpItem{
				{Key: "article1", Ops: []*pb.CountKeyOpItem{{Key: "item", Ops: []*pb.CountOpItem{{Type: op, Value: n}}}}},
			}}
			go func() {
				if _, err := client.CountMapOp(ctx, req); err != nil {
					t.Error(err)
				}
			}()
		}
		submit("a", "reset", 1)
		submit("a", "reset", 1)
		submit("a", "reset", 2)
		submit("b", "reset", 1)
		submit("a", "incr", 1)
		submit("a", "incr", 1)
		synctest.Wait()
		close(release)
		synctest.Wait()
		if n := calls.Load(); n != 5 {
			t.Errorf("统计写入次数 %d，期望 5", n)
		}
	})
}
