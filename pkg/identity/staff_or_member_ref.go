package identity

import "regexp"

var directoryAccountID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,15}$`)

// ValidDirectoryAccountID 校验员工和成员目录的账号键。表列最多 15 字节，容纳生成的
// 13 位主键和指定的种子编号。系统占位和空值不能用来核实账号归属。
func ValidDirectoryAccountID(id string) bool {
	return id != "0" && directoryAccountID.MatchString(id)
}

// StaffOrMemberRef 标识业务角色的租户账号。零值用于业务允许的匿名提交。
type StaffOrMemberRef struct {
	TenantID string
	Type     string
	ID       string
}
