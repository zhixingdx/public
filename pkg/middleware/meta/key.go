// Package meta key
package meta

const (
	globalPrefix = "x-md-global-"
	localPrefix  = "x-md-local-"
)

const staffIDKey = "staff-id"
const userIDKey = "user-id"
const memberIDKey = "member-id"
const identityKey = "identity"
const studentIDKey = "student-id"

// MemberIDHeader 是跨服务传递租户成员 ID 的标准 gRPC metadata 键。
const MemberIDHeader = globalPrefix + memberIDKey

// IdentityHeader 是前端指定或跨服务传递当前成员身份代码的请求头与 metadata 键。
const IdentityHeader = globalPrefix + identityKey

// 租户 ID
const tenantIDKey = "tenantid"

// TenantIDHeader 是跨服务传递资源租户的 gRPC metadata 键。
const TenantIDHeader = globalPrefix + tenantIDKey

// 服务 ID
const serviceIDKey = "service-id"

// ServiceIDHeader 是跨服务传递调用方服务标识的唯一标准 gRPC metadata 键。
const ServiceIDHeader = globalPrefix + serviceIDKey

// 客户端 ID
const clientIDKey = "client-id"

// 签名
const signKey = "sign"

// 认证信息
const authKey = "auth"

// 平台
const platformKey = "platform"

// 渠道
const channelKey = "channel"

// 业务渠道
const realmKey = "realm"

// 用户类型
const userTypeKey = "user-type"

// 业务
const businessKey = "business"

// 微信小程序 appid
const wechatMiniAppIDKey = "wechat-mini-appid"

// 微信小程序 openid
const wechatMiniOpenIDKey = "wechat-mini-openid"

// 微信公众号 appid
const wechatOfficialAccountAppIDKey = "wechat-offiaccount-appid"

// 微信公众号 openid
const wechatOfficialAccountOpenIDKey = "wechat-offiaccount-openid"

// 微信开放平台 appid
const wechatPlatformAppIDKey = "wechat-platform-appid"

// 微信开放平台 openid
const wechatPlatformOpenIDKey = "wechat-platform-openid"

// 企业微信 appid
const wechatWorkAppIDKey = "wechat-work-appid"

// 企业微信 openid
const wechatWorkOpenIDKey = "wechat-work-openid"

// 支付宝小程序 appid
const alipayMiniAppIDKey = "alipay-mini-appid"

// 支付宝小程序 openid
const alipayMiniOpenIDKey = "alipay-mini-openid"
