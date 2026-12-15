package thirdlogin

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
	"google.golang.org/protobuf/types/known/structpb"
)

type tickets struct{ sync.Map }

func (s *tickets) PutEphemeralTicket(_ context.Context, key, val string, ttl time.Duration) error {
	if ttl != 10*time.Minute {
		return ErrState
	}
	s.Store(key, val)
	return nil
}
func (s *tickets) TakeEphemeralTicket(_ context.Context, key string) (string, error) {
	v, ok := s.LoadAndDelete(key)
	if !ok {
		return "", ErrState
	}
	return v.(string), nil
}

func TestStateScopeAndReplay(t *testing.T) {
	ctx := t.Context()
	store := new(tickets)
	scope := Context{Domain: "staff", TenantID: "school", Realm: "one", Provider: "sso", ClientID: "web", Issuer: "https://sso.example.edu", DeviceID: "phone", Purpose: "login"}
	for _, change := range []func(*Context){
		func(c *Context) { c.TenantID = "other" }, func(c *Context) { c.Domain = "member" }, func(c *Context) { c.ClientID = "app" },
		func(c *Context) { c.DeviceID = "second" }, func(c *Context) { c.Issuer += "/" }, func(c *Context) { c.Provider = "other" },
		func(c *Context) { c.Purpose = "bind"; c.ActorID = "abc" }, func(c *Context) { c.Realm = "other" },
	} {
		state, _, err := Begin(ctx, store, scope, "https://site.example.edu/cb")
		require.NoError(t, err)
		bad := scope
		change(&bad)
		_, err = Consume(ctx, store, bad, state)
		require.ErrorIs(t, err, ErrState)
		_, err = Consume(ctx, store, scope, state)
		require.ErrorIs(t, err, ErrState)
	}
	state, expected, err := Begin(ctx, store, scope, "https://site.example.edu/cb")
	require.NoError(t, err)
	var won atomic.Int32
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			a, err := Consume(ctx, store, scope, state)
			if err == nil && a == expected {
				won.Add(1)
			}
		})
	}
	wg.Wait()
	require.Equal(t, int32(1), won.Load())
}

func TestUniversityClaims(t *testing.T) {
	base, err := structpb.NewStruct(map[string]any{"name": "initial", "school": map[string]any{"code": "00123", "staff/id": "007"}, "groups": []any{"faculty"}, "large": float64(1 << 53)})
	require.NoError(t, err)
	real, err := structpb.NewStruct(map[string]any{"name": "verified"})
	require.NoError(t, err)
	for path, want := range map[string]string{"/school/code": "00123", "/school/staff~1id": "007", "/groups/0": "faculty", "name": "verified", "large": "", "missing": "", "/school/bad~3": ""} {
		require.Equal(t, want, MappedField([]*structpb.Struct{base, real}, path), path)
	}
	n, ok := Field(map[string]any{"id": json.Number("9223372036854775807")}, "id")
	require.True(t, ok)
	require.Equal(t, "9223372036854775807", n)
}

// 测试发行方只监听本机，注入受信任测试证书，不放宽生产端点限制。
func TestOIDCExchange(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithHeader("kid", "one"))
	require.NoError(t, err)
	a := Attempt{Context: Context{ClientID: "web"}, Verifier: oauth2.GenerateVerifier(), Nonce: "nonce", RedirectURI: "https://portal.example.edu/callback"}
	mux := http.NewServeMux()
	srv := httptest.NewTLSServer(mux)
	defer srv.Close()
	a.Issuer = srv.URL
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"issuer": srv.URL, "authorization_endpoint": srv.URL + "/authorize", "token_endpoint": srv.URL + "/token", "jwks_uri": srv.URL + "/keys", "userinfo_endpoint": srv.URL + "/me", "id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "one", Algorithm: "RS256", Use: "sig"}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("code_verifier") != a.Verifier || r.FormValue("redirect_uri") != a.RedirectURI {
			w.WriteHeader(400)
			return
		}
		now := time.Now()
		claims := map[string]any{"iss": srv.URL, "sub": "001", "aud": "web", "nonce": "nonce", "iat": now.Unix(), "exp": now.Add(time.Minute).Unix()}
		code := r.FormValue("code")
		switch code {
		case "iss", "aud", "azp", "nonce":
			claims[code] = "bad"
		case "exp":
			claims["exp"] = now.Add(-time.Hour).Unix()
		}
		payload, _ := json.Marshal(claims)
		signed, _ := signer.Sign(payload)
		raw, _ := signed.CompactSerialize()
		if code == "signature" {
			raw += "broken"
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"access_token": code, "token_type": "Bearer", "id_token": raw})
	})
	mux.HandleFunc("/me", func(w http.ResponseWriter, r *http.Request) {
		subject := "001"
		if r.Header.Get("Authorization") == "Bearer mismatch" {
			subject = "002"
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"sub": subject, "name": "student"})
	})
	c, err := discover(t.Context(), a, "profile email", "test", srv.Client())
	require.NoError(t, err)
	target, err := url.Parse(c.AuthorizeURL("state"))
	require.NoError(t, err)
	require.Equal(t, oauth2.S256ChallengeFromVerifier(a.Verifier), target.Query().Get("code_challenge"))
	require.Equal(t, a.Nonce, target.Query().Get("nonce"))
	require.Contains(t, target.Query().Get("scope"), "openid")
	p, err := c.Exchange(t.Context(), "ok")
	require.NoError(t, err)
	require.Equal(t, "001", p.Subject)
	require.Equal(t, "student", p.Claims["name"])
	for _, code := range []string{"iss", "aud", "azp", "nonce", "exp", "signature", "mismatch"} {
		_, err = c.Exchange(t.Context(), code)
		require.ErrorIs(t, err, ErrProvider, code)
	}
}
