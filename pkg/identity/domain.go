package identity

// Domain 由账号目录绑定决定，不能从工作负载名、人员头或请求字段推断。
type Domain string

const (
	Passport Domain = "passport"
	Staff    Domain = "staff"
	Member   Domain = "member"
)

// ActorType 映射到既有账号表和访问令牌中的主体类型。服务身份不是账号域。
func (d Domain) ActorType() ActorType {
	switch d {
	case Passport:
		return ActorTypeUser
	case Staff:
		return ActorTypeStaff
	case Member:
		return ActorTypeMember
	}
	return ""
}

func (d Domain) Valid() bool { return d.ActorType() != "" }
