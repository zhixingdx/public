package tenanttoken

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func keyPair(t *testing.T) (priv, pub string) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	pkcs8, err := x509.MarshalPKCS8PrivateKey(private)
	require.NoError(t, err)
	pkix, err := x509.MarshalPKIXPublicKey(public)
	require.NoError(t, err)
	return pemBlock("PRIVATE KEY", pkcs8), pemBlock("PUBLIC KEY", pkix)
}

func pemBlock(kind string, data []byte) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: data}))
}

func scopeBlock(t *testing.T) string {
	t.Helper()
	var key scopeKey
	_, err := rand.Read(key[:])
	require.NoError(t, err)
	return pemBlock("OIPIVOT TENANT SCOPE KEY", key[:])
}

func TestBundleRejectsInvalidCredentials(t *testing.T) {
	priv, pub := keyPair(t)
	scope := scopeBlock(t)
	extraPriv, _ := keyPair(t)
	for _, value := range [][]byte{nil, make([]byte, 31), make([]byte, 32), make([]byte, 33)} {
		block := pemBlock("OIPIVOT TENANT SCOPE KEY", value)
		_, err := LoadVerifier(pub + block)
		require.Error(t, err)
		_, err = LoadSigner(priv + block)
		require.Error(t, err)
	}

	for name, input := range map[string]string{
		"empty": "", "only-scope": scope, "only-private": priv, "only-public": pub,
		"duplicate-private": priv + priv + scope, "extra-private": priv + extraPriv + scope,
		"duplicate-public": pub + pub + scope,
		"duplicate-scope":  pub + scope + scope, "extra-scope": priv + scope + scopeBlock(t),
		"mixed": priv + pub + scope, "unexpected": pub + scope + pemBlock("CERTIFICATE", []byte{0}),
		"private-malformed": pemBlock("PRIVATE KEY", []byte("confidential")) + scope,
		"public-malformed":  pemBlock("PUBLIC KEY", []byte("confidential")) + scope,
		"prefix":            "confidential\n" + pub + scope, "suffix": priv + scope + "confidential",
		"skipped":     "-----BEGIN PRIVATE KEY-----\nconfidential\n" + pub + scope,
		"pem-headers": strings.Replace(priv, "-----\n", "-----\nHeader: confidential\n\n", 1) + scope,
	} {
		t.Run(name, func(t *testing.T) {
			_, signerErr := LoadSigner(input)
			_, verifierErr := LoadVerifier(input)
			for _, err := range []error{signerErr, verifierErr} {
				require.Error(t, err)
				require.NotContains(t, err.Error(), "confidential")
				require.NotContains(t, err.Error(), "-----BEGIN")
			}
		})
	}
	_, err := LoadSigner(pub + scope)
	require.Error(t, err)
	_, err = LoadVerifier(priv + scope)
	require.Error(t, err)
}

func TestScopeKeyRequiredAndIndependent(t *testing.T) {
	priv, pub := keyPair(t)
	scope := scopeBlock(t)
	s, err := LoadSigner(priv + scope)
	require.NoError(t, err)
	v, err := LoadVerifier(pub + scope)
	require.NoError(t, err)
	raw, err := s.Sign("private-project", "edu", "west-unit", 100, 200, 5, 0)
	require.NoError(t, err)
	payload, err := base64.RawURLEncoding.DecodeString(strings.Split(raw, ".")[1])
	require.NoError(t, err)
	var fields map[string]any
	require.NoError(t, json.Unmarshal(payload, &fields))
	c, err := v.Verify(raw, "private-project", "edu", "west-unit", 100)
	require.NoError(t, err)
	require.Regexp(t, "^[a-zA-Z0-9_-]{43}$", c.Scope)
	require.Equal(t, map[string]any{"iss": issuer, "aud": audience, "scope": c.Scope, "iat": float64(100), "exp": float64(200), "rev": "5"}, fields)
	require.NotContains(t, string(payload), "west-unit")
	require.NotContains(t, string(payload), "private-project")
	require.Equal(t, "__Host-oipivot-tv-"+c.Scope, v.CookieName("private-project", "edu", "west-unit"))
	require.NotEqual(t, v.CookieName("ab", "cd", "e"), v.CookieName("a", "bcd", "e"))

	// 保持公钥不变，仅更换范围密钥。签名真实也不能通过错误范围的到期自动补签。
	other, err := LoadVerifier(pub + scopeBlock(t))
	require.NoError(t, err)
	for _, now := range []int64{101, 201} {
		_, err = other.Verify(raw, "private-project", "edu", "west-unit", now)
		require.ErrorIs(t, err, ErrInvalid)
	}
	_, err = v.Verify(raw, "private-project", "edu", "west-unit", 101)
	require.NoError(t, err)
}

func TestBundleRejectsKeyReuse(t *testing.T) {
	priv, pub := keyPair(t)
	block, _ := pem.Decode([]byte(priv))
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	require.NoError(t, err)
	ed := key.(ed25519.PrivateKey)
	samePublic := pemBlock("OIPIVOT TENANT SCOPE KEY", ed.Public().(ed25519.PublicKey))
	_, err = LoadSigner(priv + pemBlock("OIPIVOT TENANT SCOPE KEY", ed.Seed()))
	require.Error(t, err)
	_, err = LoadSigner(priv + samePublic)
	require.Error(t, err)
	_, err = LoadVerifier(pub + samePublic)
	require.Error(t, err)
}

func TestRotationAndLifetime(t *testing.T) {
	priv1, pub1 := keyPair(t)
	priv2, pub2 := keyPair(t)
	scope := scopeBlock(t)
	verifier, err := LoadVerifier(strings.ReplaceAll(pub1+pub2+scope, "\n", "\r\n"))
	require.NoError(t, err)
	for _, priv := range []string{priv1, priv2} {
		signer, err := LoadSigner(strings.TrimSpace(priv + scope))
		require.NoError(t, err)
		for _, tc := range []struct {
			ttl           uint32
			end, expected int64
		}{
			{0, 0, 700},
			{600, 900, 700},
			{1, 0, 101},
			{120, 110, 110},
			{120, 500, 220},
		} {
			raw, err := signer.Sign("p", "r", "t", 100, tc.end, 1, tc.ttl)
			require.NoError(t, err)
			claims, err := verifier.Verify(raw, "p", "r", "t", tc.expected-1)
			require.NoError(t, err)
			require.Equal(t, tc.expected, claims.ExpiresAt)
			_, err = verifier.Verify(raw, "p", "r", "t", tc.expected)
			require.ErrorIs(t, err, ErrExpired)
		}
		_, err = signer.Sign("p", "r", "t", 100, 0, 1, 601)
		require.ErrorIs(t, err, ErrInvalid)
		_, err = signer.Sign("p", "r", "t", 100, 100, 1, 60)
		require.ErrorIs(t, err, ErrExpired)
	}
}
