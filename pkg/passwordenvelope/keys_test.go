package passwordenvelope

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/stretchr/testify/require"
)

func TestRotationAndEnvelopePolicy(t *testing.T) {
	keyPEM := func() []byte {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		require.NoError(t, err)
		der, err := x509.MarshalPKCS8PrivateKey(k)
		require.NoError(t, err)
		return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	}
	path := filepath.Join(t.TempDir(), "keys.pem")
	first, next := keyPEM(), keyPEM()
	require.NoError(t, os.WriteFile(path, first, 0600))
	old, err := Load(path)
	require.NoError(t, err)
	payload := Payload{Challenge: strings.Repeat("a", 43), Value: "跨语言口令"}
	body, err := json.Marshal(payload)
	require.NoError(t, err)
	seal := func(alg jose.ContentEncryption, compression jose.CompressionAlgorithm) string {
		enc, err := jose.NewEncrypter(alg, jose.Recipient{Algorithm: jose.ECDH_ES, Key: &old.keys[old.active].PublicKey, KeyID: old.active}, &jose.EncrypterOptions{Compression: compression})
		require.NoError(t, err)
		obj, err := enc.Encrypt(body)
		require.NoError(t, err)
		compact, err := obj.CompactSerialize()
		require.NoError(t, err)
		return compact
	}
	envelope := seal(jose.A256GCM, jose.NONE)
	require.NoError(t, os.WriteFile(path, append(next, first...), 0600))
	rotation, err := Load(path)
	require.NoError(t, err)
	require.NotEqual(t, old.active, rotation.active)
	got, err := rotation.Open(envelope)
	require.NoError(t, err)
	require.Equal(t, payload, got)
	for _, invalid := range []string{"plaintext", seal(jose.A128GCM, jose.NONE), seal(jose.A256GCM, jose.DEFLATE)} {
		_, err = rotation.Open(invalid)
		require.ErrorIs(t, err, ErrInvalid)
	}
	require.NoError(t, os.WriteFile(path, next, 0600))
	retired, err := Load(path)
	require.NoError(t, err)
	_, err = retired.Open(envelope)
	require.ErrorIs(t, err, ErrInvalid)
}
