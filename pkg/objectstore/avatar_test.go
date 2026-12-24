package objectstore

import (
	"context"
	"strings"
	"testing"

	"entgo.io/ent"
	"github.com/stretchr/testify/require"
	"github.com/zhixingdx/public/api/fault"
	"github.com/zhixingdx/public/pkg/lang"
)

type testAvatarMutation struct {
	ent.Mutation
	id, avatar, old, member, priorMember string
	op                                   ent.Op
}

func (m *testAvatarMutation) Op() ent.Op                                  { return m.op }
func (m *testAvatarMutation) ID() (string, bool)                          { return m.id, m.id != "" }
func (m *testAvatarMutation) Avatar() (string, bool)                      { return m.avatar, m.avatar != "" }
func (m *testAvatarMutation) OldAvatar(context.Context) (string, error)   { return m.old, nil }
func (m *testAvatarMutation) SetAvatar(raw string)                        { m.avatar = raw }
func (m *testAvatarMutation) MemberID() (string, bool)                    { return m.member, m.member != "" }
func (m *testAvatarMutation) OldMemberID(context.Context) (string, error) { return m.priorMember, nil }

func TestAvatarGuard(t *testing.T) {
	const root = "https://bucket.example/tenant/t/private/"
	const staff = root + "staff/a/base-iam/avatar/staff_a/f.png"
	const member = root + "member/ab/a/shared-member/avatar/m_a/f.png"
	const user = root + "module/user/202612/base-user/avatar/u_a/f.png"
	const admin = root + "module/iam/202612/base-iam/staff_avatar/f.png"
	const other = root + "staff/b/base-iam/avatar/staff_b/f.png"
	const hidden = root + "staff/a/shared-resource/f.png"
	for _, tc := range []struct {
		kind, raw, old string
		permit         bool
	}{
		{"staff", staff, "", true},
		{"staff", staff + "?X-Amz-Signature=xxx", "", true},
		{"staff", strings.Replace(staff, "staff_a", "staff_b", 1), "", false},
		{"staff", other, "", false},
		{"staff", hidden, "", false},
		{"staff", admin, "", false},
		{"staff", admin, admin, true},
		{"staff", testTemp, testTemp, false},
		{"staff", strings.Replace(other, "/private/", "/%70rivate/", 1) + "?q=%xx", "", false},
		{"staff", "https://example.com/pub.jpg " + other, "", false},
		{"staff", staff + "?url=" + other, "", false},
		{"staff", strings.Replace(other, "/private/", "/public/", 1), "", true},
		{"member", member, "", true},
		{"member", staff, "", false},
		{"member", strings.Replace(member, "/ab/a/", "/ab/identity-row/", 1), "", false},
		{"member", strings.Replace(member, "/m_a/", "/m_b/", 1), "", false},
		{"user", user, "", true},
		{"user", strings.Replace(user, "u_a", "u_b", 1), "", false},
		{"user", admin, "", false},
		{"user", "https://user.example/avatar.png", "", true},
	} {
		t.Run(tc.kind+"/"+tc.raw, func(t *testing.T) {
			m := &testAvatarMutation{op: ent.OpUpdateOne, id: "a", avatar: tc.raw, old: tc.old}
			if tc.kind == "member" {
				m.id = "identity-row"
				m.priorMember = "a"
			}
			called := false
			guard := AvatarGuard(tc.kind, lang.NewCommonLang(nil, nil))(ent.MutateFunc(func(ctx context.Context, v ent.Mutation) (ent.Value, error) { called = true; return nil, nil }))
			_, err := guard.Mutate(t.Context(), m)
			require.Equal(t, tc.permit, called)
			if tc.permit {
				require.NoError(t, err)
				require.NotContains(t, m.avatar, "X-Amz-Signature")
			} else {
				require.True(t, fault.IsForbidden(err))
			}
		})
	}
	m := &testAvatarMutation{op: ent.OpCreate, id: "restored", avatar: admin}
	require.True(t, avatarAllowed(WithRestoredStaffAvatar(t.Context(), "restored", admin), m, "staff", admin))
	require.False(t, avatarAllowed(WithRestoredStaffAvatar(t.Context(), "other", admin), m, "staff", admin))
	require.False(t, avatarAllowed(WithRestoredStaffAvatar(t.Context(), "restored", admin), m, "staff", other))
}

func TestAvatarGuardRejectsReassigningIdentity(t *testing.T) {
	raw := "https://bucket.example/private/member/ab/a/shared-member/avatar/m_a/f.png"
	m := &testAvatarMutation{op: ent.OpUpdateOne, id: "row", avatar: raw, old: raw, priorMember: "a", member: "b"}
	require.False(t, avatarAllowed(t.Context(), m, "member", raw))
	m.op = ent.OpCreate
	m.member = "a"
	require.True(t, avatarAllowed(t.Context(), m, "member", raw))
}
