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

var separators = strings.NewReplacer("_", "", "-", "", ".", "", " ", "")

// CredentialName 匹配已分类凭据的字段名，不能用于推断普通字段已加密。
func CredentialName(name string) bool {
	name = strings.ToLower(separators.Replace(name))
	// 动态 JSON 没有表注解。凭据的伴生列与原字段同样禁采，保留 tokenCount 等业务指标。
	for _, suffix := range []string{"cipher", "nonce", "index", "hash", "salt"} {
		if root, ok := strings.CutSuffix(name, suffix); ok && credential(root) {
			return true
		}
	}
	return credential(name)
}

func credential(name string) bool {
	switch name {
	case "password", "passwd", "secret", "secretkey",
		"clientsecret", "secretaccesskey", "accesskey", "authorization", "cookie", "token",
		"accesstoken", "refreshtoken", "privatekey", "verificationcode", "captcha",
		"apikey", "otp", "credential", "credentials", "credentialref", "sessionkey",
		"sessiontoken", "idtoken", "bearertoken", "signingkey", "privatekeypem", "clientkey", "webhooksecret",
		"appsecret", "checkinsecret", "authkey", "discoverycredential", "passphrase":
		return true
	}
	return false
}
