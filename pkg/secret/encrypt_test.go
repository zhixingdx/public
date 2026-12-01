package secret

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCredentialCipher(t *testing.T) {
	const key = "0123456789abcdef0123456789abcdef"
	first, err := Encrypt("example", key)
	require.NoError(t, err)
	second, err := Encrypt("example", key)
	require.NoError(t, err)
	require.NotEqual(t, first, second)
	got, err := Decrypt(first, key)
	require.NoError(t, err)
	require.Equal(t, "example", got)
	for _, bad := range []string{"plaintext", prefix, prefix + "x" + first[len(prefix)+1:]} {
		if bad == first {
			bad = first + "AA"
		}
		_, err := Decrypt(bad, key)
		require.Error(t, err)
	}
}
