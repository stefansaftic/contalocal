package iam

import (
	"net/http"
	"strings"

	"github.com/stefansaftic/contalocal/internal/httpx"
	"github.com/stefansaftic/contalocal/internal/server"
	"github.com/stefansaftic/contalocal/internal/store"
)

// Accounts implements /v1/me/accounts and the account switching endpoints.
// The emulator has a single tenant and customer, so these endpoints describe
// that account and mint tokens for its users.
type Accounts struct{ core }

func NewAccounts() *Accounts { return &Accounts{core{mu: &mu}} }

func (*Accounts) Name() string { return "me" }

func (s *Accounts) Register(r *server.Router, d server.Deps) {
	s.d = d
	r.Handle("GET", "/v1/me/accounts", s.list)
	r.Handle("PATCH", "/v1/me/account/{tenantId}/{customerId}", s.makeDefault)
	r.Handle("POST", "/v1/me/action/switchAccount", s.switchAccount)
}

// owner returns the seeded owner user document.
func (s *Accounts) owner(w http.ResponseWriter) (store.Doc, bool) {
	if err := s.seed(); err != nil {
		httpx.Error(w, 500, err.Error())
		return nil, false
	}
	d, ok, err := s.d.Store.Get(collUsers, ownerID)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return nil, false
	}
	if !ok {
		users, _ := s.d.Store.List(collUsers)
		if len(users) == 0 {
			httpx.Error(w, 404, "Account not found")
			return nil, false
		}
		return users[0], true
	}
	return d, true
}

// account renders one account in the shape /v1/me/accounts returns.
func (s *Accounts) account(d store.Doc) map[string]any {
	role := "Full Access"
	if rs := ids(d, "_roles"); len(rs) > 0 {
		if rd, ok, _ := s.d.Store.Get(collRoles, key(rs[0])); ok {
			if n := str(rd["name"]); n != "" {
				role = n
			}
		}
	}
	return map[string]any{
		"tenantId": d["tenantId"], "customerId": d["customerId"], "userId": d["userId"],
		"firstName": d["firstName"], "lastName": d["lastName"], "email": d["email"],
		"owner": d["owner"], "totp": d["totp"], "default": true,
		"accountDetails": "", "roleName": role, "locale": d["locale"],
	}
}

func (s *Accounts) list(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.owner(w)
	if !ok {
		return
	}
	q := r.URL.Query()
	out := []map[string]any{}
	if v := q.Get("email"); v != "" && !strings.Contains(strings.ToLower(str(d["email"])), strings.ToLower(v)) {
		httpx.List(w, r, out)
		return
	}
	if q.Get("default") == "false" {
		httpx.List(w, r, out)
		return
	}
	out = append(out, s.account(d))
	httpx.List(w, r, out)
}

func (s *Accounts) makeDefault(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !strings.EqualFold(r.PathValue("tenantId"), s.d.Cfg.TenantID) ||
		r.PathValue("customerId") != s.d.Cfg.CustomerID {
		httpx.Error(w, 404, "Account not found")
		return
	}
	var b struct {
		Default *bool `json:"default"`
	}
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	if b.Default == nil {
		httpx.Error(w, 400, "default is required")
		return
	}
	d, ok := s.owner(w)
	if !ok {
		return
	}
	httpx.Single(w, 200, s.account(d),
		"/v1/me/account/"+s.d.Cfg.TenantID+"/"+s.d.Cfg.CustomerID)
}

func (s *Accounts) switchAccount(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var b struct {
		TenantID   *string `json:"tenantId"`
		CustomerID *string `json:"customerId"`
		Email      *string `json:"email"`
	}
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	switch {
	case b.TenantID == nil || b.CustomerID == nil || b.Email == nil:
		httpx.Error(w, 400, "tenantId, customerId and email are required")
		return
	case !strings.EqualFold(*b.TenantID, s.d.Cfg.TenantID) || *b.CustomerID != s.d.Cfg.CustomerID:
		httpx.Error(w, 404, "Account not found")
		return
	}
	if err := s.seed(); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	users, err := s.d.Store.List(collUsers)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	found := false
	for _, u := range users {
		if strings.EqualFold(str(u["email"]), *b.Email) {
			found = true
			break
		}
	}
	if !found {
		httpx.Error(w, 404, "Account not found")
		return
	}
	access, refresh := s.d.Auth.Issue(*b.Email)
	httpx.JSON(w, 200, map[string]any{
		"data": []any{map[string]any{
			"tenantId": s.d.Cfg.TenantID, "customerId": s.d.Cfg.CustomerID,
			"token": access, "refreshToken": refresh,
		}},
		"_links": map[string]string{"self": "/v1/me/action/switchAccount"},
	})
}
