package passwordenvelope

import (
	"context"

	safe "github.com/zhixingdx/public/api/base/safe/v1"
	user "github.com/zhixingdx/public/api/base/user/v1"
	"github.com/zhixingdx/public/api/fault"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	"google.golang.org/grpc"
)

type Challenges interface {
	SealValue(context.Context, *safe.SealValueRequest, ...grpc.CallOption) (*safe.SealValueResponse, error)
	OpenValue(context.Context, *safe.OpenValueRequest, ...grpc.CallOption) (*safe.OpenValueResponse, error)
}

// Challenge 在认证服务指定的用途下签发一次性挑战，客户端用返回的公钥加密挑战和口令。
func (k *Keys) Challenge(ctx context.Context, remote Challenges, purpose string) (*user.PasswordKeyReply, error) {
	return k.ChallengeWith(ctx, purpose, func(ctx context.Context, req *safe.SealValueRequest) (*safe.SealValueResponse, error) {
		return remote.SealValue(ctx, req)
	})
}

// ChallengeWith 复用标准公钥和设备绑定，允许业务目录按用途签发独立的一次性挑战。
func (k *Keys) ChallengeWith(ctx context.Context, purpose string, seal func(context.Context, *safe.SealValueRequest) (*safe.SealValueResponse, error)) (*user.PasswordKeyReply, error) {
	binding, err := binding(ctx)
	if err != nil {
		return nil, err
	}
	ticket, err := seal(ctx, &safe.SealValueRequest{Binding: binding, Purpose: purpose, Value: []byte{1}})
	if err != nil {
		return nil, err
	}
	kid, x, y := k.Public()
	return &user.PasswordKeyReply{Kid: kid, X: x, Y: y, Challenge: ticket.Envelope}, nil
}

// Consume 核对设备与用途并消费本次口令挑战。
func (k *Keys) Consume(ctx context.Context, remote Challenges, purpose, envelope string) (string, error) {
	return k.ConsumeWith(ctx, purpose, envelope, func(ctx context.Context, req *safe.OpenValueRequest) error {
		_, err := remote.OpenValue(ctx, req)
		return err
	})
}

// ConsumeWith 解开信封后交由目录核销绑定，只有核销成功才交付口令。
func (k *Keys) ConsumeWith(ctx context.Context, purpose, envelope string, consume func(context.Context, *safe.OpenValueRequest) error) (string, error) {
	binding, err := binding(ctx)
	if err != nil {
		return "", err
	}
	payload, err := k.Open(envelope)
	if err != nil {
		return "", fault.ErrorBadRequest("口令信封无效")
	}
	err = consume(ctx, &safe.OpenValueRequest{Binding: binding, Purpose: purpose, Envelope: payload.Challenge})
	if err != nil {
		return "", err
	}
	return payload.Value, nil
}

// binding 从请求上下文取得挑战所需的客户端绑定。
func binding(ctx context.Context) (*safe.ClientBinding, error) {
	id, err := meta.GetClientID(ctx)
	if err != nil {
		return nil, err
	}
	return &safe.ClientBinding{ClientId: id, UserAgent: meta.GetUserAgent(ctx)}, nil
}
