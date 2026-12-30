// Package rule 保存审计生成器与运行库共用的字段规则，首次生成前无需业务协议。
package rule

import "strings"

// Field 固定生成时批准的物理列和编码方式，运行时不接受请求决定字段范围。
type Field struct {
	Name   string
	Column string
	Kind   string
	System bool
}

var separators = strings.NewReplacer("_", "", "-", "")

// CredentialName 匹配已分类凭据的字段名，不能用于推断普通字段已加密。
func CredentialName(name string) bool {
	switch strings.ToLower(separators.Replace(name)) {
	case "password", "passwd", "passwordnonce", "passwordcipher", "secret", "secretkey",
		"clientsecret", "secretaccesskey", "accesskey", "authorization", "cookie", "token",
		"accesstoken", "refreshtoken", "privatekey", "verificationcode", "captcha",
		"passwordhash", "passwordsalt", "apikey", "otp":
		return true
	}
	return false
}
