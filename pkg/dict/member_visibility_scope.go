package dict

// MemberVisibilityScope 表示成员门户某个动作的准入模式。
type MemberVisibilityScope string

const (
	MemberVisibilityScopeNone     MemberVisibilityScope = "none"
	MemberVisibilityScopePublic   MemberVisibilityScope = "public"
	MemberVisibilityScopeInternal MemberVisibilityScope = "internal"
	MemberVisibilityScopeIdentity MemberVisibilityScope = "identity"
)

// Values 按稳定顺序向 Ent 和协议生成器提供合法枚举。
func (MemberVisibilityScope) Values() []string {
	return []string{
		string(MemberVisibilityScopeNone),
		string(MemberVisibilityScopePublic),
		string(MemberVisibilityScopeInternal),
		string(MemberVisibilityScopeIdentity),
	}
}

func (s MemberVisibilityScope) String() string {
	return string(s)
}
