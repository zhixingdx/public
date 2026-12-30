/* cSpell:disable */
package dict

import "github.com/zhixingdx/public/pkg/lang"

type GrantType string

// 业务应用可登记的两种授权。设备码的协议标识由认证服务映射。
const (
	GrantTypeAuthorizationCode GrantType = "authorization_code"
	GrantTypeDeviceCode        GrantType = "device_code"
)

// GrantTypeValues 返回所有授权类型的值
func GrantTypeValues() []string {
	return []string{
		string(GrantTypeAuthorizationCode),
		string(GrantTypeDeviceCode),
	}
}

// GrantTypeLabels 返回所有授权类型的标签
func GrantTypeLabels() map[string]string {
	return map[string]string{
		"authorization_code": "Authorization Code",
		"device_code":        "Device Code",
	}
}

// 多语言支持
var grantTypeLangMap = map[string]map[string]string{
	"zh": {
		"authorization_code": "授权码",
		"device_code":        "设备码",
	},
	"ru": {
		"authorization_code": "Авторизация",
		"device_code":        "Код устройства",
	},
}

func GrantTypeLangLabels(langs ...string) (map[string]string, bool) {
	return lang.MatchContent(grantTypeLangMap, langs)
}

// String 返回字符串
func (g GrantType) String() string {
	return string(g)
}

// Label 返回标签
func (g GrantType) Label() string {
	return GrantTypeLabels()[g.String()]
}

// Values 返回所有授权类型的值
func (g GrantType) Values() []string {
	return GrantTypeValues()
}

// LangLabel 返回指定语言的授权类型标签
func (g GrantType) LangLabel(langs ...string) (string, bool) {
	labels, b := GrantTypeLangLabels(langs...)
	if !b {
		return g.Label(), false
	}
	return labels[g.String()], true
}
