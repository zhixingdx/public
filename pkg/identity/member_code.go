package identity

import "regexp"

// MemberIdentityCodePattern 是成员身份档案与资源受众使用的规范代码格式。
const MemberIdentityCodePattern = "^[a-z0-9][a-z0-9_-]{0,62}$"

var memberIdentityCodeRegexp = regexp.MustCompile(MemberIdentityCodePattern)

// ValidMemberIdentityCode 校验已规范化的身份代码。
func ValidMemberIdentityCode(code string) bool {
	return memberIdentityCodeRegexp.MatchString(code)
}
