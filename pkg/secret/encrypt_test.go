package secret

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEncryptDecryptBindsAADAndVersionPrefix(t *testing.T) {
	key := "0123456789abcdef0123456789abcdef"
	require.NoError(t, ValidateKey(key))
	require.Error(t, ValidateKey("short"))

	cipherA, err := Encrypt("sk-secret-value", key, "base/notify/v1/MailConfig.password")
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(cipherA, "sec1:"))

	cipherB, err := Encrypt("sk-secret-value", key, "base/notify/v1/MailConfig.password")
	require.NoError(t, err)
	require.NotEqual(t, cipherA, cipherB, "相同明文应使用随机 nonce 生成不同密文")

	plain, err := Decrypt(cipherA, key, "base/notify/v1/MailConfig.password")
	require.NoError(t, err)
	require.Equal(t, "sk-secret-value", plain)

	// 跨表/跨字段搬运密文必须因 AAD 不匹配拒绝解密。
	_, err = Decrypt(cipherA, key, "base/notify/v1/SmsConfig.secretKey")
	require.Error(t, err)

	// 空 AAD 必须拒绝。
	_, err = Encrypt("sk-secret-value", key, " ")
	require.Error(t, err)
	_, err = Decrypt(cipherA, key, "")
	require.Error(t, err)
}
