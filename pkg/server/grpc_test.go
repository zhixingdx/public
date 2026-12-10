package server

import (
	"context"
	"io"
	"net"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zhixingdx/public/api/config"
	log "github.com/zhixingdx/public/pkg/logger/kratoslog"
	googlegrpc "google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
)

type sliceTestServer interface {
	Allowed(context.Context, *emptypb.Empty) (*emptypb.Empty, error)
	HTTPOnly(context.Context, *emptypb.Empty) (*emptypb.Empty, error)
}

type sliceTestImpl struct{}

func (sliceTestImpl) Allowed(context.Context, *emptypb.Empty) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (sliceTestImpl) HTTPOnly(context.Context, *emptypb.Empty) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

var sliceTestDesc = googlegrpc.ServiceDesc{
	ServiceName: "test.SliceService",
	HandlerType: (*sliceTestServer)(nil),
	Methods: []googlegrpc.MethodDesc{
		{
			MethodName: "Allowed",
			Handler: func(srv any, ctx context.Context, dec func(any) error, _ googlegrpc.UnaryServerInterceptor) (any, error) {
				in := new(emptypb.Empty)
				if err := dec(in); err != nil {
					return nil, err
				}
				return srv.(sliceTestServer).Allowed(ctx, in)
			},
		},
		{
			MethodName: "HTTPOnly",
			Handler: func(srv any, ctx context.Context, dec func(any) error, _ googlegrpc.UnaryServerInterceptor) (any, error) {
				in := new(emptypb.Empty)
				if err := dec(in); err != nil {
					return nil, err
				}
				return srv.(sliceTestServer).HTTPOnly(ctx, in)
			},
		},
	},
}

func TestRegisterGRPCMethodsSlicesAndRejectsUnknownMethod(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv, err := NewGRPCServer(&config.ServerItem{Addr: lis.Addr().String()}, log.NewStdLogger(io.Discard), nil)
	require.NoError(t, err)

	require.PanicsWithValue(t, `test.SliceService: 未知的 gRPC 白名单方法 "TypoMethod"`, func() {
		RegisterGRPCMethods(srv, &sliceTestDesc, sliceTestImpl{}, "Allowed", "TypoMethod")
	})

	RegisterGRPCMethods(srv, &sliceTestDesc, sliceTestImpl{}, "Allowed")
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() { _ = srv.Stop(context.Background()) })

	conn, err := googlegrpc.NewClient(lis.Addr().String(), googlegrpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	out := new(emptypb.Empty)
	require.NoError(t, conn.Invoke(context.Background(), "/test.SliceService/Allowed", &emptypb.Empty{}, out))
	err = conn.Invoke(context.Background(), "/test.SliceService/HTTPOnly", &emptypb.Empty{}, out)
	require.Equal(t, codes.Unimplemented, status.Code(err))
}
