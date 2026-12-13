package identity

// StaffOrMemberRef 标识业务角色的租户账号。零值用于业务允许的匿名提交。
type StaffOrMemberRef struct {
	TenantID string
	Type     string
	ID       string
}
