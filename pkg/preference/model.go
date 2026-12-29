// Package preference 在已获准的本人作用域内校验、读取、保存和重置个人偏好。
// 各账号目录负责会话核验、归属校验、主库事务及审计，不能使用请求正文选择所有者。
package preference

import (
	"context"
	"errors"

	"github.com/zhixingdx/public/pkg/identity"
	"google.golang.org/protobuf/types/known/structpb"
)

var (
	// ErrInvalid 表示未登记的配置或不满足约束的请求。
	ErrInvalid = errors.New("个人偏好参数不符合约定")
	// ErrForbidden 表示主体、应用、端类型或对象范围不符合准入条件。
	ErrForbidden = errors.New("当前身份不允许访问个人偏好")
	// ErrConflict 表示写入基准已失效，必须先回读最新版本。
	ErrConflict = errors.New("个人偏好修订冲突")
	// ErrUnavailable 表示无法取得经过验证的权威记录，不能按默认值处理。
	ErrUnavailable = errors.New("个人偏好暂不可用")
)

// Owner 仅由可信会话、目录和站点配置生成，身份代码与设备实例均不能充当主键。
type Owner struct {
	// Kind 区分员工、通行证和成员目录。
	Kind identity.Domain
	// Directory 进一步区分平台员工和单位员工。
	Directory string
	// Realm 是站点所属业务渠道。
	Realm string
	// AppKey 是按可信站点归一的逻辑应用标识。
	AppKey string
	// TenantID 为本人所属单位，通行证必须为空。
	TenantID string
	// ActorID 是当前账号记录标识。
	ActorID string
	// AccountGeneration 是账号开通代次，不能由会话版本代替。
	AccountGeneration uint64
	// IdentityID 是已验证的当前成员身份记录标识，账号级数据不按它分区。
	IdentityID string
}

// Key 完整定位同一所有者的一个偏好对象。客户端仅可提交类型和业务键。
type Key struct {
	// Kind 决定对象结构和同步规则。
	Kind string
	// PreferenceKey 是注册的稳定业务键。
	PreferenceKey string
	// ChannelScope 为跨端的 all 或可信端类型。
	ChannelScope string
	// ScopeKind 表示账号范围或成员身份范围。
	ScopeKind string
	// ScopeKey 是账号固定值或当前身份记录标识。
	ScopeKey string
}

// Record 是可信仓储与协调层交换的完整记录。空缺不造行，重置保留版本。
type Record struct {
	// Owner 必须以持久化主体和账号代次复核请求归属。
	Owner Owner
	// Key 必须取自实际记录，不能把其他对象的内容挂到请求键上。
	Key Key
	// Revision 从一开始单调递增。
	Revision int64
	// SchemaVersion 表示内容协议版本，与修订无关。
	SchemaVersion int32
	// Payload 是验证过的 JSON 对象，重置后为空。
	Payload []byte
	// Reset 指示无个人覆盖且已有修订。
	Reset bool
}

// Repo 由各服务实现。必须在主库限定完整主体和精确的键组合。
type Repo interface {
	// LoadPreferences 批量返回存在的行，真实缺失省略，无权限和查询失败必须返回错误。
	LoadPreferences(ctx context.Context, owner Owner, keys []Key) ([]Record, error)
	// WritePreference 在同一事务复核授权和 expectedRevision，审计成功提交后返回权威行。
	// 并发首写和版本不符返回 ErrConflict。同内容可保留原修订，重置不可物理删除。
	WritePreference(ctx context.Context, next Record, expectedRevision int64) (Record, error)
}

// Query 仅在客户端仍持有同作用域已确认快照时携带 KnownRevision。
type Query struct {
	// Kind 指定本次读取的已登记类型。
	Kind string
	// PreferenceKey 标识同类型下的业务对象。
	PreferenceKey string
	// KnownRevision 为已确认快照的版本，缺省时返回完整值。
	KnownRevision *int64
}

// SaveInput 整体替换一个对象，ExpectedRevision 显式为零表示首次写入。
type SaveInput struct {
	// Kind 指定已登记的对象结构和作用范围。
	Kind string
	// PreferenceKey 指向需要替换的单个偏好对象。
	PreferenceKey string
	// SchemaVersion 是外层协议版本，当前仅支持一。
	SchemaVersion int32
	// ExpectedRevision 必须显式提交，用于主库比较。
	ExpectedRevision *int64
	// Payload 为空不代表重置，清空偏好必须调用 Reset。
	Payload *structpb.Struct
}

// ResetInput 恢复默认设置，仍需显式提交原修订。
type ResetInput struct {
	// Kind 指定目标类型，不跨类型清空。
	Kind string
	// PreferenceKey 仅定位当前已核验范围内的一个对象。
	PreferenceKey string
	// ExpectedRevision 是重置前已经确认的修订。
	ExpectedRevision *int64
}

// Snapshot 按请求顺序返回，只有 VALUE 携带内容。DEFAULT 允许非零修订。
type Snapshot struct {
	// Kind 与请求项目的类型一致。
	Kind string
	// PreferenceKey 与请求项目的业务键一致。
	PreferenceKey string
	// ChannelScope 由服务器计算，不接受客户端指定。
	ChannelScope string
	// Status 区分 VALUE、DEFAULT 和 UNCHANGED。
	Status string
	// Revision 的零值只表示从未创建。
	Revision int64
	// SchemaVersion 是当前内容协议版本。
	SchemaVersion int32
	// Payload 只在确实存在待返回覆盖值时填充。
	Payload *structpb.Struct
}
