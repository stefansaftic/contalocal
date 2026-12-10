// Package auth emulates the VPS provider's Keycloak token endpoint and bearer checks.
package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/stefansaftic/contalocal/internal/config"
	"github.com/stefansaftic/contalocal/internal/httpx"
	"github.com/stefansaftic/contalocal/internal/store"
)

const (
	TokenPath = "/auth/realms/contalocal/protocol/openid-connect/token"
	tokenTTL  = 5 * time.Minute
)

var uuidRe = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// Auth issues and verifies HS256 tokens. The signing key is derived from the
// configured credentials rather than random, so tokens that clients cache
// (cntb, SDKs) stay valid across emulator restarts. This is a local dev tool:
// tokens are not a security boundary.
type Auth struct {
	cfg config.Config
	key []byte

	mu     sync.RWMutex
	secret string
}

func New(cfg config.Config) *Auth {
	k := sha256.Sum256([]byte("contalocal-token-key\x00" + cfg.ClientID + "\x00" + cfg.ClientSecret + "\x00" + cfg.APIPassword))
	return &Auth{cfg: cfg, key: k[:], secret: cfg.ClientSecret}
}

const (
	secretColl = "settings"
	secretKey  = "client-secret"
)

// Restore loads a rotated client secret from the store, if one was persisted.
// Tokens keep working across restarts because the signing key is derived from
// the configured credentials, not from the rotated secret.
func (a *Auth) Restore(st store.Store) {
	if d, ok, _ := st.Get(secretColl, secretKey); ok {
		if s, _ := d["secret"].(string); s != "" {
			a.mu.Lock()
			a.secret = s
			a.mu.Unlock()
		}
	}
}

// Secret returns the client secret currently in use.
func (a *Auth) Secret() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.secret
}

// Rotate generates, persists and returns a new client secret.
func (a *Auth) Rotate(st store.Store) (string, error) {
	s := newUUID()
	if err := st.Put(secretColl, secretKey, store.Doc{"secret": s}); err != nil {
		return "", err
	}
	a.mu.Lock()
	a.secret = s
	a.mu.Unlock()
	return s, nil
}

// Issue mints an access and refresh token for user, for switchAccount.
func (a *Auth) Issue(user string) (access, refresh string) {
	return a.sign(user, tokenTTL), a.sign(user, time.Hour)
}

// Subject returns the preferred_username (falling back to sub) of a valid
// bearer token, so services can attribute audit entries to the caller.
func (a *Auth) Subject(r *http.Request) (string, bool) {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return "", false
	}
	claims, ok := a.verify(tok)
	if !ok {
		return "", false
	}
	for _, k := range []string{"preferred_username", "sub"} {
		if s, ok := claims[k].(string); ok && s != "" {
			return s, true
		}
	}
	return "", false
}

func newUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmtUUID(b)
}

func fmtUUID(b []byte) string {
	const hex = "0123456789abcdef"
	dst := make([]byte, 36)
	p := 0
	for i, c := range b {
		if i == 4 || i == 6 || i == 8 || i == 10 {
			dst[p] = '-'
			p++
		}
		dst[p] = hex[c>>4]
		dst[p+1] = hex[c&0x0f]
		p += 2
	}
	return string(dst)
}

// TokenHandler implements the password, refresh_token and client_credentials grants.
func (a *Auth) TokenHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		httpx.Error(w, http.StatusMethodNotAllowed, "POST only")
		return
	}
	if err := r.ParseForm(); err != nil {
		httpx.Error(w, http.StatusBadRequest, "invalid form body")
		return
	}
	grant := r.PostForm.Get("grant_type")
	switch grant {
	case "password":
		if a.cfg.StrictAuth &&
			(r.PostForm.Get("client_id") != a.cfg.ClientID ||
				r.PostForm.Get("client_secret") != a.Secret() ||
				r.PostForm.Get("username") != a.cfg.APIUser ||
				r.PostForm.Get("password") != a.cfg.APIPassword) {
			invalid(w)
			return
		}
	case "refresh_token":
		if _, ok := a.verify(r.PostForm.Get("refresh_token")); !ok {
			invalid(w)
			return
		}
	case "client_credentials":
		if a.cfg.StrictAuth && (r.PostForm.Get("client_id") != a.cfg.ClientID || r.PostForm.Get("client_secret") != a.Secret()) {
			invalid(w)
			return
		}
	default:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "unsupported_grant_type", "error_description": "Unsupported grant_type"})
		return
	}
	user := r.PostForm.Get("username")
	if user == "" {
		user = a.cfg.APIUser
	}
	access, refresh := a.Issue(user)
	httpx.JSON(w, http.StatusOK, map[string]any{
		"access_token":       access,
		"expires_in":         int(tokenTTL.Seconds()),
		"refresh_expires_in": 3600,
		"refresh_token":      refresh,
		"token_type":         "Bearer",
		"not-before-policy":  0,
		"scope":              "profile email",
	})
}

func invalid(w http.ResponseWriter) {
	httpx.JSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_grant", "error_description": "Invalid user credentials"})
}

// Require wraps h so it needs a valid bearer token and a UUID x-request-id.
// It also echoes x-request-id / x-trace-id like the real API.
func (a *Auth) Require(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rid := r.Header.Get("x-request-id")
		w.Header().Set("x-request-id", rid)
		if tr := r.Header.Get("x-trace-id"); tr != "" {
			w.Header().Set("x-trace-id", tr)
		}
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok {
			httpx.Error(w, http.StatusUnauthorized, "Unauthorized")
			return
		}
		if _, valid := a.verify(tok); !valid {
			httpx.Error(w, http.StatusUnauthorized, "Unauthorized")
			return
		}
		if rid == "" {
			httpx.Error(w, http.StatusBadRequest, "Bad Request x-request-id header is missing, please include x-request-id header to request")
			return
		}
		if !uuidRe.MatchString(rid) {
			httpx.Error(w, http.StatusBadRequest, "Bad Request x-request-id header not valid, please provide valid uuid4 for x-request-id")
			return
		}
		h(w, r)
	}
}

func (a *Auth) sign(user string, ttl time.Duration) string {
	enc := base64.RawURLEncoding.EncodeToString
	hdr := enc([]byte(`{"alg":"HS256","typ":"JWT"}`))
	now := time.Now()
	body, _ := json.Marshal(map[string]any{
		"iss": "contalocal", "sub": user, "preferred_username": user,
		"iat": now.Unix(), "exp": now.Add(ttl).Unix(),
		"tenantId": a.cfg.TenantID, "customerId": a.cfg.CustomerID,
	})
	msg := hdr + "." + enc(body)
	return msg + "." + enc(a.mac(msg))
}

func (a *Auth) mac(msg string) []byte {
	m := hmac.New(sha256.New, a.key)
	m.Write([]byte(msg))
	return m.Sum(nil)
}

func (a *Auth) verify(tok string) (map[string]any, bool) {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return nil, false
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || !hmac.Equal(sig, a.mac(parts[0]+"."+parts[1])) {
		return nil, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, false
	}
	var claims map[string]any
	if json.Unmarshal(raw, &claims) != nil {
		return nil, false
	}
	if exp, _ := claims["exp"].(float64); int64(exp) < time.Now().Unix() {
		return nil, false
	}
	return claims, true
}
