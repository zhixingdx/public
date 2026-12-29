package preference

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/zhixingdx/public/pkg/dict"
	"github.com/zhixingdx/public/pkg/identity"
	"github.com/zhixingdx/public/pkg/middleware/meta"
)

const (
	// MaxBatch 是一次批量读取中互不重复的偏好对象上限。
	MaxBatch      = 16
	schemaVersion = 1
	units         = "governance.access.units"
	realms        = "governance.config.realms"
	subscriptions = "governance.organization.subscriptions"
	joins         = "settings.services.tenant.joins"
)

var (
	identifier = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)
	fieldName  = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]{0,63}$`)
	localPath  = regexp.MustCompile(`^(/[a-zA-Z0-9_-]+)+$`)
)

// valid 确认本人范围完整，拒绝无主记录、伪租户及无有效身份的成员。
func (o Owner) valid() bool {
	if !identifier.MatchString(o.Realm) || !identifier.MatchString(o.AppKey) || o.AccountGeneration == 0 || !accountID(o.ActorID) {
		return false
	}
	switch o.Kind {
	case identity.Passport:
		return o.Directory == "passport" && o.TenantID == "" && o.IdentityID == ""
	case identity.Staff:
		return (o.Directory == "platform" || o.Directory == "staff") && meta.ValidUnitID(o.TenantID) && o.IdentityID == ""
	case identity.Member:
		return o.Directory == "member" && meta.ValidUnitID(o.TenantID) && accountID(o.IdentityID)
	default:
		return false
	}
}

// accountID 校验目录中的账号和身份标识，拒绝系统域。
func accountID(id string) bool {
	return len(id) <= 15 && id != "0" && identifier.MatchString(id)
}

// resolve 只接受已登记的对象。可信端类型即使读取跨端 UI 也要核对，不能用 all 充当真实端。
func resolve(o Owner, channel, kind, name string) (Key, error) {
	if !o.valid() || !slices.Contains(dict.ChannelValues(), channel) {
		return Key{}, ErrForbidden
	}
	k := Key{Kind: kind, PreferenceKey: name, ScopeKind: "account", ScopeKey: "account", ChannelScope: channel}
	switch kind {
	case "ui", "workspace":
		if name != "shell" {
			return Key{}, ErrInvalid
		}
		if kind == "ui" {
			k.ChannelScope = "all"
		} else if o.Kind == identity.Member {
			k.ScopeKind, k.ScopeKey = "identity", o.IdentityID
		}
	case "table":
		if o.Kind != identity.Staff || o.Directory != "platform" {
			return Key{}, ErrForbidden
		}
		switch name {
		case units, realms, subscriptions, subscriptions + ".changes", subscriptions + ".packs", joins, realms + ".versions":
		default:
			return Key{}, ErrInvalid
		}
	default:
		return Key{}, ErrInvalid
	}
	return k, nil
}

// CacheKey 用不可混淆的字段边界生成不含个人明文的逻辑键。Redis 前缀由表缓存统一处理。
// 当前身份仅通过已核实的 ScopeKey 参与，成员账号级偏好跨身份共享。
func (r Record) CacheKey() string {
	o, k := r.Owner, r.Key
	parts := []string{string(o.Kind), o.Directory, o.Realm, o.AppKey, o.TenantID, o.ActorID,
		strconv.FormatUint(o.AccountGeneration, 10), k.ScopeKind, k.ScopeKey, k.ChannelScope, k.Kind, k.PreferenceKey}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return "preference:v1:" + hex.EncodeToString(sum[:])
}
