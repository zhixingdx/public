package preference

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"time"

	safe "github.com/zhixingdx/public/api/base/safe/v1"
	"github.com/zhixingdx/public/pkg/identity"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	"google.golang.org/grpc"
)

// QuotaClient 只使用安全服务的滑动窗口，不授予偏好逻辑清空计数或锁定账号的能力。
type QuotaClient interface {
	TakeQuota(context.Context, *safe.TakeQuotaRequest, ...grpc.CallOption) (*safe.TakeQuotaResponse, error)
}

// WithCreateQuota 在请求副本上绑定当前服务的安全客户端，缓存和回源并发控制仍由各请求共享。
func (s *Service) WithCreateQuota(client QuotaClient) *Service {
	bound := *s
	bound.quota = client
	return &bound
}

// CreateRateLimit 携带安全服务返回的剩余等待秒数。
type CreateRateLimit struct {
	RetryAfterSeconds uint32
}

// Error 只说明新增频率超限，不包含账号或业务键。
func (*CreateRateLimit) Error() string { return "新增偏好过于频繁" }

// admitCreate 在账号写锁内、主库写事务前核对首次保存或重置。旧的零修订应回读，不占新增次数。
func (s *Service) admitCreate(ctx context.Context, next Record) error {
	owner := next.Owner
	rows, err := s.load(ctx, owner, []Key{next.Key})
	if err != nil {
		return err
	}
	if len(rows) != 0 {
		s.invalidate(ctx, owner, next.Key)
		return ErrConflict
	}
	if s.quota == nil {
		return ErrUnavailable
	}

	// 普通出站证书决定命名空间。通行证由 base-user 客户端固定平台租户。
	var namespace string
	switch owner.Kind {
	case identity.Staff:
		namespace = "base-iam"
	case identity.Passport:
		namespace = "base-user"
	case identity.Member:
		namespace = "shared-member"
	default:
		return ErrForbidden
	}
	if owner.TenantID != "" {
		ctx = meta.ForceInjectTenantID(ctx, owner.TenantID)
	}
	// 同一目录账号在各应用、渠道、端、成员身份和偏好类型间共享窗口。
	digest := sha256.Sum256([]byte(owner.Directory + "\x00" + owner.TenantID + "\x00" + owner.ActorID))
	call, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	decision, err := s.quota.TakeQuota(call, &safe.TakeQuotaRequest{
		Key:   &safe.GuardKey{Namespace: namespace, Action: "preference-create", Subject: hex.EncodeToString(digest[:])},
		Limit: 60, WindowSeconds: 3600,
	})
	// 结果不明时不重试扣次。省略 LockSeconds，只限新增，不触发动作锁。
	if err != nil || decision == nil {
		return ErrUnavailable
	}
	if !decision.Allowed {
		return &CreateRateLimit{RetryAfterSeconds: decision.RetryAfterSeconds}
	}
	return nil
}
