// Package meta ctx
package meta

import (
	"context"
	"regexp"
	"strings"

	"github.com/go-kratos/kratos/v3/metadata"
	"github.com/zhixingdx/public/api/fault"
)

// 元数据可承载系统租户、行业标识及角色范围。登记单位的主键与 Tenant 表一致。
const (
	MaxMetadataIDBytes = 63
	MaxUnitIDBytes     = 15
)

// ValidMetadataID 校验可打印 ASCII 标识，拒绝空串、控制字符和首尾空格。
func ValidMetadataID(id string) bool {
	if len(id) == 0 || len(id) > MaxMetadataIDBytes || id[0] == ' ' || id[len(id)-1] == ' ' {
		return false
	}
	for i := 0; i < len(id); i++ {
		if id[i] < 0x20 || id[i] > 0x7e {
			return false
		}
	}
	return true
}

// ValidTenantID 校验资源租户在跨服务元数据中的语法，保留系统域和外部租户。
func ValidTenantID(id string) bool { return ValidMetadataID(id) }

var (
	unitName      = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	workloadName  = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	callerProfile = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.@-]*$`)
)

// ValidWorkloadName 只接受部署工作负载主名，不能用配置子域代替授权主体。
func ValidWorkloadName(name string) bool {
	return len(name) <= MaxMetadataIDBytes && workloadName.MatchString(name)
}

// ValidCallerID 校验逐跳服务名及最多一个配置子域。语法校验不证明调用方身份。
func ValidCallerID(id string) bool {
	if len(id) > MaxMetadataIDBytes {
		return false
	}
	name, profile, scoped := strings.Cut(id, ":")
	return ValidWorkloadName(name) && (!scoped || callerProfile.MatchString(profile))
}

// ValidUnitID 只接受可在单位表登记的租户。格式合规不代表已获准访问该单位。
func ValidUnitID(id string) bool {
	return len(id) <= MaxUnitIDBytes && id != "0" && unitName.MatchString(id)
}

// GetTenantID 读取跨服务传播的唯一资源租户，拒绝重复或空的 metadata。
func GetTenantID(ctx context.Context) (string, error) {
	md, _ := metadata.FromServerContext(ctx)
	values := md.Values(TenantIDHeader)
	if len(values) != 1 || !ValidTenantID(values[0]) {
		return "", fault.ErrorBadRequest("expected one resource tenant")
	}
	return values[0], nil
}

// GetServiceID 读取跨服务传播的唯一调用方服务标识，拒绝缺失、重复或格式非法的 metadata。
func GetServiceID(ctx context.Context) (string, error) {
	md, _ := metadata.FromServerContext(ctx)
	values := md.Values(ServiceIDHeader)
	if len(values) != 1 || !ValidCallerID(values[0]) {
		return "", fault.ErrorForbidden("expected one valid caller service")
	}
	return values[0], nil
}

// GetRequiredStaffID 读取并严格校验唯一非空的员工身份元数据，阻断缺失、空值、重复或格式非法的头注入。
func GetRequiredStaffID(ctx context.Context) (string, error) {
	md, _ := metadata.FromServerContext(ctx)
	values := md.Values(globalPrefix + staffIDKey)
	if len(values) != 1 || !ValidMetadataID(values[0]) {
		return "", fault.ErrorUnauthorized("expected one valid staff identity")
	}
	return values[0], nil
}

// SetClientServiceID 在出站客户端上下文中设置唯一调用方服务标识（覆盖已有同名键，避免重复追加）。
func SetClientServiceID(ctx context.Context, serviceID string) context.Context {
	var clean metadata.Metadata
	if existing, ok := metadata.FromClientContext(ctx); ok {
		clean = existing.Clone()
		delete(clean, ServiceIDHeader)
	} else {
		clean = metadata.Metadata{}
	}
	clean.Set(ServiceIDHeader, serviceID)
	return metadata.NewClientContext(ctx, clean)
}

// GetNewCtx _
func GetNewCtx(ctx context.Context) context.Context {
	newCtx := context.Background()
	md, ok := metadata.FromServerContext(ctx)
	if ok {
		// 克隆 metadata，避免新旧 ctx 共享同一个 map 引用
		newCtx = metadata.NewServerContext(newCtx, md.Clone())
	}
	return newCtx
}

// InjectTenantID 在上下文中注入租户 ID
// 用于处理 Temporal Activity 等回调场景中 ctx 可能不存在 metadata 的情况
// 如果 ctx 中已存在有效的 tenantID，则直接返回原 ctx
// 如果 ctx 中没有 metadata，则创建 metadata 并设置 tenantID
// 如果 ctx 中有 metadata 但 tenantID 为空，则在现有 metadata 上设置 tenantID
func InjectTenantID(ctx context.Context, tenantID string) context.Context {
	// 判断能否获取到租户 ID，回调 ctx 可能不存在 metadata（如 Temporal Activity）
	mTenantID, gErr := GetValue(ctx, tenantIDKey)
	if gErr == nil && mTenantID != "" {
		// 已存在有效的 tenantID，直接返回
		return ctx
	}

	// 检查 ctx 中是否存在 metadata
	if _, ok := metadata.FromServerContext(ctx); !ok {
		// ctx 中没有 metadata，需要先创建
		ctx = metadata.NewServerContext(ctx, metadata.Metadata{})
	}

	// 在现有或新建的 metadata 上设置 tenantID
	return SetValue(ctx, tenantIDKey, tenantID)
}

// ForceInjectTenantID 在上下文中强行写入租户 ID（覆盖已有值）
// 用于必须按调用方指定租户执行的内部场景（如跨租户运维、回调里重绑租户等）
// 若 ctx 无 metadata，会先创建再写入；其他 metadata 键保持不变
func ForceInjectTenantID(ctx context.Context, tenantID string) context.Context {
	md, _ := metadata.FromServerContext(ctx)
	clean := md.Clone()
	// Kratos 的 Set 会忽略空串。先移除旧值，防止空目标意外继承上一个单位。
	delete(clean, TenantIDHeader)
	clean.Set(TenantIDHeader, tenantID)
	return metadata.NewServerContext(ctx, clean)
}
