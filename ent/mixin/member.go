package mixin

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/mixin"
	"github.com/zhixingdx/public/ent/ann"
)

// CreatorByMember 保存创建记录的已认证成员。
type CreatorByMember struct {
	mixin.Schema
}

// Fields 创建时从成员会话写入不可变的账号 ID。
func (CreatorByMember) Fields() []ent.Field {
	return []ent.Field{
		field.String("creatorByMember").
			Comment("创建成员 ID").
			MaxLen(15).
			NotEmpty().
			Immutable().
			Annotations(ann.Field{
				PbIndex:              253,
				MyOwnerKind:          "member",
				Validate:             "{max_bytes:15}",
				AutoCreate:           true,
				NotPortalAdd:         true,
				NotPortalEdit:        true,
				NotPortalQuery:       true,
				NotPortalQueryReply:  true,
				NotPortalDetailReply: true,
				DefaultFn: &ann.FieldFunc{
					PkgPath: []string{"github.com/zhixingdx/public/pkg/middleware/memberauth"},
					Place:   ann.PlaceService,
					GetStr: `memberID, memberErr := memberauth.GetID(ctx, s.lang.Common)
if memberErr != nil {return nil,memberErr}`,
					SetStr: `b.CreatorByMember = &memberID`,
				},
				Query: ann.FieldQuery{
					NotEq: true,
					In:    true,
					NotIn: true,
				},
			}),
	}
}
