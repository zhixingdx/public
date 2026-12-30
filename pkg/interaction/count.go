package interaction

import (
	"context"
	"errors"
	"slices"
	"time"

	pb "github.com/zhixingdx/public/api/base/stat/v1"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	"golang.org/x/sync/singleflight"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
)

// Counter 是 base-stat 复合计数的最小写入接口。
type Counter interface {
	ApplyCountMapOperations(context.Context, *pb.ApplyCountMapOperationsRequest, ...grpc.CallOption) (*pb.ApplyCountMapOperationsResponse, error)
}

// SharedCounter 只合并同一后端、同租户且绝对值完全相同的在途请求。
// 每个写入方仍独立从主库复核，提交不同数字的并发操作不能被旧请求吞掉。
type SharedCounter struct {
	Client Counter
	group  singleflight.Group
}

func (c *SharedCounter) ApplyCountMapOperations(ctx context.Context, req *pb.ApplyCountMapOperationsRequest, opts ...grpc.CallOption) (*pb.ApplyCountMapOperationsResponse, error) {
	// 增量操作每次都要生效，带有独立调用选项的请求也须分别执行。
	if len(opts) > 0 || !onlyResets(req) {
		return c.Client.ApplyCountMapOperations(ctx, req, opts...)
	}
	tenant, err := meta.GetTenantID(ctx)
	if err != nil {
		return nil, err
	}
	payload, err := proto.Marshal(req)
	if err != nil {
		return nil, err
	}
	done := c.group.DoChan(tenant+"\x00"+string(payload), func() (any, error) {
		return c.Client.ApplyCountMapOperations(ctx, req, opts...)
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case result := <-done:
		if result.Err != nil {
			return nil, result.Err
		}
		return result.Val.(*pb.ApplyCountMapOperationsResponse), nil
	}
}

func onlyResets(req *pb.ApplyCountMapOperationsRequest) bool {
	for _, resource := range req.GetOps() {
		for _, field := range resource.GetOps() {
			for _, op := range field.GetOps() {
				if op.GetType() != "reset" {
					return false
				}
			}
		}
	}
	return true
}

// Counts 表示一组目标各操作码的主库计数。映射中缺失的操作按零值清除。
type Counts map[string]map[string]int64

// Refresh 使用已提交的关系重算绝对值。失败后只重读主库，不重放过期数字。
func Refresh(ctx context.Context, client Counter, tenant, service, action string, ids, codes []string, load func(context.Context) (Counts, error)) error {
	if client == nil {
		return errors.New("统计服务不可用")
	}
	ctx, cancel := context.WithTimeout(meta.ForceInjectTenantID(ctx, tenant), 3*time.Second)
	defer cancel()
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		counts, err := load(ctx)
		if err != nil {
			return err
		}
		req := &pb.ApplyCountMapOperationsRequest{Service: service, Action: action}
		for _, id := range ids {
			item := &pb.CountMapKeyOpItem{Key: id}
			for _, code := range codes {
				item.Ops = append(item.Ops, &pb.CountKeyOpItem{Key: code, Ops: []*pb.CountOpItem{{Type: "reset", Value: counts[id][code]}}})
			}
			req.Ops = append(req.Ops, item)
		}
		reply, callErr := client.ApplyCountMapOperations(ctx, req)
		lastErr = callErr
		if lastErr == nil && !reply.GetValue() {
			lastErr = errors.New("统计服务未确认更新")
		}
		if lastErr != nil {
			if ctx.Err() != nil {
				return lastErr
			}
			continue
		}
		after, err := load(ctx)
		if err != nil {
			return err
		}
		changed := slices.ContainsFunc(ids, func(id string) bool {
			return slices.ContainsFunc(codes, func(code string) bool { return after[id][code] != counts[id][code] })
		})
		if !changed {
			return nil
		}
		lastErr = errors.New("互动计数持续变动，等待下一轮对账")
	}
	return lastErr
}
