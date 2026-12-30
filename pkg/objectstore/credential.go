package objectstore

import (
	"context"
	"fmt"

	static "github.com/zhixingdx/public/api/base/static/v1"
	"google.golang.org/protobuf/proto"
)

type uploadScopeKey struct{}

// WithUploadScope 将本次业务授权固化到字段确认上下文。不同字段不能共用一个可变的请求。
func WithUploadScope(ctx context.Context, scope *static.UploadScope) context.Context {
	return context.WithValue(ctx, uploadScopeKey{}, proto.CloneOf(scope))
}

// UploadScopeFromContext 只读取本地签发或保存流程写入的受信范围。
func UploadScopeFromContext(ctx context.Context) *static.UploadScope {
	scope, _ := ctx.Value(uploadScopeKey{}).(*static.UploadScope)
	return proto.CloneOf(scope)
}

// IssueTemporaryUpload 仅允许由支持受限临时上传的后端签发，禁止退回直写正式区。
func IssueTemporaryUpload(ctx context.Context, store ObjectStore, in *static.GetUploadCredentialRequest) (*static.GetUploadCredentialResponse, error) {
	issuer, ok := store.(interface {
		IssueTemporaryUpload(context.Context, *static.GetUploadCredentialRequest) (*static.GetUploadCredentialResponse, error)
	})
	if !ok {
		return nil, fmt.Errorf("对象存储未接入临时上传签发")
	}
	return issuer.IssueTemporaryUpload(ctx, in)
}

// IssueTemporaryUpload 以存储客户端配置的服务和目标签发，防止透传业务参数改写服务身份。
func (s *StaticStore) IssueTemporaryUpload(ctx context.Context, in *static.GetUploadCredentialRequest) (*static.GetUploadCredentialResponse, error) {
	if in == nil || in.SizeBytes <= 0 || in.Scope == nil || s.service == "" {
		return nil, fmt.Errorf("缺少受信上传范围或文件大小")
	}
	req := proto.CloneOf(in)
	req.Bucket, req.Service = s.bucket, s.service
	manage, tenantID, callCtx := staticCallScope(ctx, true)
	if manage {
		reply, err := s.client.GetPlatformUploadCredential(callCtx, &static.GetPlatformUploadCredentialRequest{TenantId: tenantID, Request: req})
		if err != nil || reply == nil {
			return nil, NormalizeUploadError(err)
		}
		return &static.GetUploadCredentialResponse{UploadUrl: reply.UploadUrl, AccessUrl: reply.AccessUrl}, nil
	}
	reply, err := s.client.GetUploadCredential(callCtx, req)
	return reply, NormalizeUploadError(err)
}
