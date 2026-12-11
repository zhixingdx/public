package mixin

import (
	"fmt"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/mixin"
	"github.com/zhixingdx/public/ent/ann"
	"github.com/zhixingdx/public/pkg/dict"
	"github.com/zhixingdx/public/pkg/identity"
)

const (
	MemberScopePBIndex     = 251
	IdentityCodesPBIndex   = 252
	maxMemberIdentityCodes = 64
)

// MemberVisibilityScope 保存一个门户动作的准入策略，identity 按已登录成员的当前身份代码匹配。
type MemberVisibilityScope struct{ mixin.Schema }

// Fields 提供默认关闭的准入模式和当前身份代码集合，管理端维护策略。
func (MemberVisibilityScope) Fields() []ent.Field {
	codes := field.Strings("identityCodes").Optional().Default([]string{}).
		Comment("允许的成员当前身份代码").
		Annotations(ann.Field{
			PbIndex:             IdentityCodesPBIndex,
			IndexJSONArrItemLen: 63,
			NotPortalAdd:        true,
			NotPortalEdit:       true,
			Validate:            fmt.Sprintf("{max_items:%d,unique:true,items:{string:{pattern:%q}}}", maxMemberIdentityCodes, identity.MemberIdentityCodePattern),
		})
	codes.Descriptor().Validators = append(codes.Descriptor().Validators, validateMemberIdentityCodes)
	return []ent.Field{
		field.Enum("memberScope").GoType(dict.MemberVisibilityScopeNone).
			Default(dict.MemberVisibilityScopeNone.String()).Optional().Comment("成员门户动作准入模式").
			Annotations(ann.Field{
				PbIndex:       MemberScopePBIndex,
				Query:         ann.FieldQuery{In: true, NotIn: true},
				NotPortalAdd:  true,
				NotPortalEdit: true,
			}),
		codes,
	}
}

func validateMemberIdentityCodes(codes []string) error {
	if len(codes) > maxMemberIdentityCodes {
		return fmt.Errorf("成员身份代码最多 %d 个", maxMemberIdentityCodes)
	}
	seen := make(map[string]struct{}, len(codes))
	for _, code := range codes {
		if !identity.ValidMemberIdentityCode(code) {
			return fmt.Errorf("成员身份代码格式无效")
		}
		if _, ok := seen[code]; ok {
			return fmt.Errorf("成员身份代码重复")
		}
		seen[code] = struct{}{}
	}
	return nil
}
