package external

import (
	"github.com/stretchr/testify/require"
	"testing"
)

// 固定向量取自 OpenSSL 对 UTF-8 JSON 的独立编码，限第三方协议适配器。
func TestQdeduProfile(t *testing.T) {
	key := []byte("0123456789abcdef")
	plain, err := Decode(QdeduProfile, "sp0Of0u8+Pv2Ink39UgKKQ==", key)
	require.NoError(t, err)
	require.Equal(t, `{"id":"sample"}`, plain)
	for _, in := range []string{"bad", "", "AA=="} {
		_, err := Decode(QdeduProfile, in, key)
		require.Error(t, err)
	}
	_, err = Decode("unknown", "sp0Of0u8+Pv2Ink39UgKKQ==", key)
	require.Error(t, err)
}
