package evidence

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"
)

// ConditionVersion 只规定扁平标量的规范表示。允许的键、业务范围和单位由来源自行验证。
const ConditionVersion = "scalar@1"

// Condition 只接受一个有界对象。保留整数精度，禁止隐式覆盖、空值与嵌套指令。
func Condition(raw string) (string, bool) {
	if len(raw) == 0 || len(raw) > 512 || !utf8.ValidString(raw) || !json.Valid([]byte(raw)) {
		return "", false
	}
	d := json.NewDecoder(strings.NewReader(raw))
	d.UseNumber()
	if x, err := d.Token(); err != nil || x != json.Delim('{') {
		return "", false
	}
	fields := map[string]any{}
	for d.More() {
		key, err := d.Token()
		k, ok := key.(string)
		if err != nil || !ok || k == "" || len(k) > 64 || strings.ContainsAny(k, "\x00\uFFFD") || fields[k] != nil || len(fields) >= 16 {
			return "", false
		}
		value, err := d.Token()
		if err != nil {
			return "", false
		}
		switch v := value.(type) {
		case bool:
			fields[k] = v
		case string:
			if strings.ContainsAny(v, "\x00\uFFFD") {
				return "", false
			}
			fields[k] = v
		case json.Number:
			n, err := strconv.ParseInt(string(v), 10, 64)
			if err != nil {
				return "", false
			}
			fields[k] = n
		default:
			return "", false
		}
	}
	if end, err := d.Token(); err != nil || end != json.Delim('}') || d.Decode(new(any)) != io.EOF {
		return "", false
	}
	b, err := json.Marshal(fields)
	if err != nil || len(b) > 512 {
		return "", false
	}
	return string(b), true
}

// TicketDigest 与领取票据在评测侧的存储形式一致。只在已认证的两端使用，不能回传给执行端。
func TicketDigest(token string) string {
	b, _ := json.Marshal(token)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// DecisionRef 绑定本次随机工作票，避免按公开摘要跨题关联或猜测低熵条件。
func DecisionRef(ticketDigest, condition string) string {
	key, err := hex.DecodeString(ticketDigest)
	if err != nil || len(key) != sha256.Size {
		return ""
	}
	normalized, ok := Condition(condition)
	if !ok {
		return ""
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(ConditionVersion + "\x00" + normalized))
	return hex.EncodeToString(mac.Sum(nil))
}
