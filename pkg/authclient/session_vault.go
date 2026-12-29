package authclient

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/zhixingdx/public/pkg/identity"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	"github.com/zhixingdx/public/pkg/privatefield"
)

var (
	ErrSessionExpired = errors.New("会话无效，请重新登录")
	ErrSessionBusy    = errors.New("当前会话正在续期")
	ErrSessionStorage = errors.New("会话存储暂不可用")
)

// SessionVault 由业务目录独占。浏览器仅持有受保护的随机定位符及代次，不能获取内部轮换引用。
// 项目、工作负载和逻辑目录由部署固定。每个入口使用独立保护密钥及受限 Redis 账号。
type SessionVault struct {
	db                          redis.UniversalClient
	keys                        privatefield.Protector
	project, service, directory string
	cookie                      CookieScope
}

// NewSessionVault 为指定目录初始化受保护的会话缓存。
func NewSessionVault(db redis.UniversalClient, keys privatefield.Protector, project, service, directory string, cookie CookieScope) (*SessionVault, error) {
	if db == nil || keys == nil || !identity.ValidID(project) || !identity.ValidID(directory) {
		return nil, ErrSessionStorage
	}
	if !meta.ValidWorkloadName(service) || !cookie.valid() {
		return nil, ErrSessionStorage
	}
	return &SessionVault{db: db, keys: keys, project: project, service: service, directory: directory, cookie: cookie}, nil
}

// SessionBinding 绑定账号所属租户与经入口验证的设备标识。平台员工切换管理单位不改变本值。
type SessionBinding struct{ TenantID, DeviceID string }

// LoginSource 是开户目录确认的第三方登录来源。普通会话不推断或继承旧绑定。
type LoginSource struct {
	Provider, ClientID, BindingID string
}

// valid 检查外部登录来源是否完整且可定位。
func (o LoginSource) valid() bool {
	return identity.ValidID(o.Provider) && identity.ValidID(o.ClientID) && identity.ValidID(o.BindingID)
}

// Grant 只允许目录在通过业务准入后写入。ExpiresAt 为 Auth 确认的绝对截止 Unix 秒。
type Grant struct {
	Source          LoginSource
	Reference       string `json:"-"`
	FamilyID        string
	AccountID       string
	Generation      uint64
	SubjectVersion  uint64
	AuthenticatedAt int64
	ExpiresAt       int64
}

// String 格式化诊断信息时隐藏授权材料。
func (Grant) String() string { return "[内部会话]" }

// GoString 避免详细调试输出泄露会话内容。
func (Grant) GoString() string { return "[内部会话]" }

// valid 核对授权记录中的主体、会话族和来源。
func (g Grant) valid() bool {
	id, err := uuid.Parse(g.FamilyID)
	return (g.Source == (LoginSource{}) || g.Source.valid()) && err == nil && id != uuid.Nil && id.String() == g.FamilyID && identity.ValidID(g.AccountID) &&
		g.Generation > 0 && g.SubjectVersion > 0 && len(g.Reference) > 0 && len(g.Reference) <= 4096 &&
		g.AuthenticatedAt > 0 && g.AuthenticatedAt <= time.Now().Unix() && g.ExpiresAt > time.Now().Unix() && g.ExpiresAt <= time.Now().Add(31*24*time.Hour).Unix()
}

type receipt struct {
	Realm    string
	ID       string
	Sequence uint64
}
type record struct {
	Internal string
	Sequence uint64
	Grant    Grant
}

// binding 将租户与设备绑定到当前账号域。
func (v *SessionVault) binding(ctx context.Context, b SessionBinding) (string, error) {
	if (v.cookie.Domain == identity.Passport && b.TenantID != "") || (v.cookie.Domain != identity.Passport && !meta.ValidTenantID(b.TenantID)) ||
		len(b.DeviceID) < 1 || len(b.DeviceID) > 128 || strings.IndexFunc(b.DeviceID, func(c rune) bool {
		valid := c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || strings.ContainsRune("-._~", c)
		return !valid
	}) >= 0 {
		return "", ErrSessionExpired
	}
	// 普通访问凭证可在业务另行授权后跨渠道使用。只有同源刷新句柄绑定发放渠道。
	encoded, err := json.Marshal([6]string{string(v.cookie.Domain), v.cookie.Namespace, v.service, v.directory, b.TenantID, b.DeviceID})
	if err != nil {
		return "", ErrSessionStorage
	}
	digest, err := v.keys.Index(ctx, privatefield.Scope{Tenant: v.project, Field: "authclient/session/v1"}, string(encoded))
	if err != nil || digest == "" {
		return "", ErrSessionStorage
	}
	return digest, nil
}

// scope 按目录和字段分隔保护范围。
func (v *SessionVault) scope(field string) privatefield.Scope {
	return privatefield.Scope{Tenant: v.project, Field: "authclient/session/v1/" + field}
}

type location struct {
	binding, key string
	ticket       receipt
}

// locate 通过浏览器句柄和当前绑定定位缓存记录。
func (v *SessionVault) locate(ctx context.Context, b SessionBinding, handle string) (location, error) {
	binding, err := v.binding(ctx, b)
	if err != nil {
		return location{}, err
	}
	if handle == "" || len(handle) > 1024 {
		return location{}, ErrSessionExpired
	}
	plain, err := v.keys.Open(ctx, v.scope("handle/"+binding), handle)
	var r receipt
	realm, realmErr := meta.GetRealm(ctx)
	if err != nil || realmErr != nil || json.Unmarshal([]byte(plain), &r) != nil || r.Realm != realm || r.Sequence == 0 || len(r.ID) != 64 {
		return location{}, ErrSessionExpired
	}
	return location{binding, "authclient:session:v1:" + binding + ":" + r.ID, r}, nil
}

// seal 保护会话内容后再交给缓存持久化。
func (v *SessionVault) seal(ctx context.Context, loc location, g Grant) (handle, value string, err error) {
	h, e := json.Marshal(loc.ticket)
	if e != nil {
		return "", "", ErrSessionStorage
	}
	data, e := json.Marshal(record{Internal: g.Reference, Sequence: loc.ticket.Sequence, Grant: g})
	if e != nil {
		return "", "", ErrSessionStorage
	}
	defer clear(data)
	handle, e = v.keys.Seal(ctx, v.scope("handle/"+loc.binding), string(h))
	if e != nil {
		return "", "", ErrSessionStorage
	}
	value, e = v.keys.Seal(ctx, v.scope("entry/"+loc.key), string(data))
	if e != nil {
		return "", "", ErrSessionStorage
	}
	return handle, value, nil
}

// 只根据已经验签的会话族定位，入口仍需核对设备、主体、版本及后台会话。
// 定位符使用专属保护密钥派生，Redis 不能看到令牌中的族标识。
func (v *SessionVault) family(ctx context.Context, b SessionBinding, familyID string) (location, error) {
	prefix, err := v.binding(ctx, b)
	if err != nil {
		return location{}, err
	}
	id, err := v.keys.Index(ctx, v.scope("family/"+prefix), familyID)
	if err != nil || len(id) != 64 {
		return location{}, ErrSessionStorage
	}
	return location{prefix, "authclient:session:v1:" + prefix + ":" + id, receipt{ID: id}}, nil
}

// lookup 依据当前设备和会话族读取或一次性取走授权。
func (v *SessionVault) lookup(ctx context.Context, b SessionBinding, familyID string, take bool) (Grant, error) {
	l, err := v.family(ctx, b, familyID)
	if err != nil {
		return Grant{}, err
	}
	g, _, err := v.load(ctx, l, take)
	if err != nil {
		return Grant{}, err
	}
	if g.FamilyID != familyID {
		return Grant{}, ErrSessionExpired
	}
	return g, nil
}

// Create 为新授权创建独立浏览器句柄和限时记录。
func (v *SessionVault) Create(ctx context.Context, b SessionBinding, g Grant) (string, error) {
	if !g.valid() {
		return "", ErrSessionExpired
	}
	loc, err := v.family(ctx, b, g.FamilyID)
	if err != nil {
		return "", err
	}
	realm, realmErr := meta.GetRealm(ctx)
	if realmErr != nil {
		return "", ErrSessionExpired
	}
	loc.ticket.Realm = realm
	loc.ticket.Sequence = 1
	handle, value, err := v.seal(ctx, loc, g)
	if err != nil {
		return "", err
	}
	ok, err := v.db.SetArgs(ctx, loc.key, value, redis.SetArgs{Mode: "NX", ExpireAt: time.Unix(g.ExpiresAt, 0)}).Result()
	if errors.Is(err, redis.Nil) {
		return "", ErrSessionExpired
	}
	if err != nil || ok != "OK" {
		return "", ErrSessionStorage
	}
	return handle, nil
}

// 保留同一族的记录直至轮换完成。进程在提交后失联时禁止再次用原引用发起轮换。
const pending = "!rotating!"

// load 校验存储记录并恢复绑定的授权内容。
func (v *SessionVault) load(ctx context.Context, l location, take bool) (Grant, string, error) {
	var raw string
	var err error
	if take {
		raw, err = v.db.GetDel(ctx, l.key).Result()
	} else {
		raw, err = v.db.Get(ctx, l.key).Result()
	}
	if errors.Is(err, redis.Nil) {
		return Grant{}, "", ErrSessionExpired
	}
	if err != nil {
		return Grant{}, "", ErrSessionStorage
	}
	if strings.HasPrefix(raw, pending) && !take {
		return Grant{}, "", ErrSessionBusy
	}
	body, err := v.keys.Open(ctx, v.scope("entry/"+l.key), strings.TrimPrefix(raw, pending))
	var rec record
	if err != nil || json.Unmarshal([]byte(body), &rec) != nil {
		return Grant{}, "", ErrSessionStorage
	}
	rec.Grant.Reference = rec.Internal
	// 任一已签发代次都可以退出同一族，只有当前代次可继续使用。
	// 零只在本包按已验签会话族读取时使用，外部提交的句柄在 locate 中必须有代次。
	if !rec.Grant.valid() || rec.Sequence == 0 || rec.Sequence < l.ticket.Sequence || (!take && l.ticket.Sequence != 0 && rec.Sequence != l.ticket.Sequence) {
		return Grant{}, "", ErrSessionExpired
	}
	return rec.Grant, raw, nil
}

// Read 读取当前句柄对应的授权但不提前消费。
func (v *SessionVault) Read(ctx context.Context, b SessionBinding, handle string) (Grant, error) {
	l, err := v.locate(ctx, b, handle)
	if err != nil {
		return Grant{}, err
	}
	g, _, err := v.load(ctx, l, false)
	return g, err
}

// Take 原子取走并删除引用，调用方须向 Auth 关闭会话族。即使轮换已在途也不得重新建键。
func (v *SessionVault) Take(ctx context.Context, b SessionBinding, handle string) (Grant, error) {
	l, err := v.locate(ctx, b, handle)
	if err != nil {
		return Grant{}, err
	}
	g, _, err := v.load(ctx, l, true)
	return g, err
}

var swapSession = redis.NewScript(`
local current=redis.call('GET',KEYS[1])
if not current then return 0 end
if current ~= ARGV[1] then return -1 end
if ARGV[2] == '' then return redis.call('DEL',KEYS[1]) end
redis.call('SET',KEYS[1],ARGV[2],'KEEPTTL')
return 1`)

// swap 仅在旧值仍匹配时替换记录，防止并发覆盖。
func (v *SessionVault) swap(ctx context.Context, key, old, next string) error {
	n, err := swapSession.Run(ctx, v.db, []string{key}, old, next).Int()
	if err != nil {
		return ErrSessionStorage
	}
	if n < 0 {
		return ErrSessionBusy
	}
	if n == 0 {
		return ErrSessionExpired
	}
	return nil
}

// Rotate 仅在显式续期且已重新核对业务状态后调用。回调只能轮换原族，不改变主体、时限或绑定。
// 结果未知时销毁本地引用，要求重新认证。外层还须用已持有的原引用向 Auth 尝试关族。
func (v *SessionVault) Rotate(ctx context.Context, b SessionBinding, handle string, renew func(context.Context, Grant) (string, error)) (string, error) {
	if renew == nil {
		return "", ErrSessionStorage
	}
	l, err := v.locate(ctx, b, handle)
	if err != nil {
		return "", err
	}
	if l.ticket.Sequence == math.MaxUint64 {
		return "", ErrSessionExpired
	}
	g, old, err := v.load(ctx, l, false)
	if err != nil {
		return "", err
	}
	reserved := pending + old
	if err := v.swap(ctx, l.key, old, reserved); err != nil {
		return "", err
	}
	committed := false
	defer func() {
		if !committed {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
			_ = v.swap(cleanup, l.key, reserved, "")
		}
	}()
	ref, err := renew(ctx, g)
	if err != nil {
		return "", err
	}
	if ref == g.Reference {
		return "", ErrSessionExpired
	}
	g.Reference = ref
	if !g.valid() {
		return "", ErrSessionExpired
	}
	l.ticket.Sequence++
	next, value, err := v.seal(ctx, l, g)
	if err != nil {
		return "", err
	}
	if err := v.swap(ctx, l.key, reserved, value); err != nil {
		return "", err
	}
	committed = true
	return next, nil
}
