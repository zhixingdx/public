// Package meta member
package meta

import (
	"context"

	"github.com/go-kratos/kratos/v3/errors"
	"github.com/go-kratos/kratos/v3/metadata"
	"github.com/zhixingdx/public/api/fault"
)

// GetMemberID 获取租户成员 ID。
func GetMemberID(ctx context.Context) (string, *errors.Error) {
	return GetValue(ctx, memberIDKey)
}

// SetMemberID 设置租户成员 ID。
func SetMemberID(ctx context.Context, memberID string) context.Context {
	return SetValue(ctx, memberIDKey, memberID)
}

// GetRequiredMemberID 读取并严格校验唯一非空的租户成员身份元数据。
func GetRequiredMemberID(ctx context.Context) (string, error) {
	md, _ := metadata.FromServerContext(ctx)
	values := md.Values(MemberIDHeader)
	if len(values) != 1 || !ValidMetadataID(values[0]) {
		return "", fault.ErrorUnauthorized("expected one valid member identity")
	}
	return values[0], nil
}

// GetIdentity 获取当前请求指定或已解析生效的成员身份代码（如 default、rider）。
func GetIdentity(ctx context.Context) (string, *errors.Error) {
	return GetValue(ctx, identityKey)
}

// SetIdentity 在上下文中设置已解析生效的成员身份代码。
func SetIdentity(ctx context.Context, identityCode string) context.Context {
	return SetValue(ctx, identityKey, identityCode)
}
