package objectstore

import (
	"context"
	"net/url"
	"path"
	"strings"

	"entgo.io/ent"
	"github.com/zhixingdx/public/api/fault"
	"github.com/zhixingdx/public/pkg/lang"
	"github.com/zhixingdx/public/pkg/s3url"
)

// 头像会在远端读取时重新签名。所有人员资料的写入路径（含批量、注册与同步）
// 都需核对最终持久化的对象，不能仅在申请直传或临时转正时校验。
type avatarMutation interface {
	ent.Mutation
	ID() (string, bool)
	Avatar() (string, bool)
	OldAvatar(context.Context) (string, error)
	SetAvatar(string)
}

type memberMutation interface {
	MemberID() (string, bool)
	OldMemberID(context.Context) (string, error)
}

type staffAvatarKey struct{}
type staffAvatar struct{ id, url string }
type staffAvatars map[staffAvatar]bool

// WithRestoredStaffAvatar 仅供 IAM 恢复受信归档中原员工已保存的平台代设头像。
func WithRestoredStaffAvatar(ctx context.Context, id, raw string) context.Context {
	return context.WithValue(ctx, staffAvatarKey{}, staffAvatars{{id, raw}: true})
}

// HasRestrictedReference 检查文字或链接中是否含临时上传或受管私有对象。未建立文件归属的字段禁止保存此类引用。
func HasRestrictedReference(raw string) bool {
	if hasTemporary(raw) {
		return true
	}
	if strings.Contains(raw, "%") {
		// 即使无关的查询参数不是有效百分号编码，也检查解码后的对象路径。
		for _, candidate := range append(s3url.ExtractURLs(raw), raw) {
			if u, err := url.Parse(candidate); err == nil && (privateOwner(u.Path) || IsTemporaryUploadURL(candidate)) {
				return true
			}
		}
	}
	return privateOwner(raw)
}

// privateOwner 判断引用是否指向私有对象范围。
func privateOwner(raw string) bool {
	return strings.Contains(raw, "/private/staff/") || strings.Contains(raw, "/private/member/") || strings.Contains(raw, "/private/module/")
}

// ownedAvatar 核对头像路径中的服务、身份类别与主体标识。
func ownedAvatar(raw, service, kind, id string) bool {
	u, err := url.Parse(raw)
	if err != nil || id == "" || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" || u.User != nil ||
		u.Fragment != "" || u.RawPath != "" || u.Path != path.Clean(u.Path) || strings.ContainsAny(u.Path, "\\%\r\n") || strings.Count(u.Path, "/private/") != 1 {
		return false
	}
	// 必须是单一 URL，不能通过普通字符串、嵌套网址或查询参数带入另一条地址。
	parts := s3url.ExtractURLs(raw)
	if len(parts) != 1 || parts[0] != raw || strings.Contains(u.RawQuery, "://") {
		return false
	}
	_, suffix, _ := strings.Cut(u.Path, "/private/")
	obj, ok := s3url.ParseManagedPath(suffix)
	if !ok || obj.Service != service {
		return false
	}
	dir := path.Dir(obj.Tail)
	switch kind {
	case "staff":
		return obj.Kind == kind && obj.Subject == id && dir == "avatar/staff_"+id
	case "member":
		return obj.Kind == kind && obj.Subject == id && dir == "avatar/m_"+id
	case "user":
		return obj.Kind == "module" && dir == "avatar/u_"+id
	}
	return false
}

// AvatarGuard 在业务表上注册。成员的归属是 member_id，不能使用可切换的身份行 ID。
func AvatarGuard(service, kind string, l *lang.CommonLang) ent.Hook {
	return func(next ent.Mutator) ent.Mutator {
		return ent.MutateFunc(func(ctx context.Context, mutation ent.Mutation) (ent.Value, error) {
			m, ok := mutation.(avatarMutation)
			if !ok {
				return nil, fault.ErrorForbidden("%s", l.GetNoPermissionMsg(ctx))
			}
			raw, changed := m.Avatar()
			if !changed || !HasRestrictedReference(raw) {
				return next.Mutate(ctx, mutation)
			}
			clean := s3url.StripAuthParams(raw)
			if !hasTemporary(raw) && !IsTemporaryUploadURL(raw) && avatarAllowed(ctx, m, service, kind, clean) {
				m.SetAvatar(clean)
				return next.Mutate(ctx, mutation)
			}
			return nil, fault.ErrorForbidden("%s", l.GetNoPermissionMsg(ctx))
		})
	}
}

// avatarAllowed 判定当前写入是否可保留已有头像或替换为合法引用。
func avatarAllowed(ctx context.Context, m avatarMutation, service, kind, raw string) bool {
	id, _ := m.ID()
	if kind == "member" {
		member, ok := m.(memberMutation)
		if !ok {
			return false
		}
		id, _ = member.MemberID()
		if m.Op().Is(ent.OpUpdateOne) {
			before, err := member.OldMemberID(ctx)
			if err != nil || id != "" && id != before {
				return false
			}
			id = before
		}
	}
	if ownedAvatar(raw, service, kind, id) {
		return true
	}
	if kind == "staff" {
		// 平台代设头像落在模块目录，只允许本次确认过的值；新建时尚无记录 ID。
		approved, _ := ctx.Value(staffAvatarKey{}).(staffAvatars)
		if approved[staffAvatar{id, raw}] || m.Op().Is(ent.OpCreate) && approved[staffAvatar{"", raw}] {
			return true
		}
	}
	if m.Op().Is(ent.OpUpdateOne) {
		before, err := m.OldAvatar(ctx)
		return err == nil && raw == before
	}
	return false
}
