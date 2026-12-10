package iam

import (
	"net/http"
	"net/mail"
	"strings"

	"github.com/stefansaftic/contalocal/internal/httpx"
	"github.com/stefansaftic/contalocal/internal/server"
	"github.com/stefansaftic/contalocal/internal/store"
)

type Users struct{ core }

func NewUsers() *Users { return &Users{core{mu: &mu}} }

func (*Users) Name() string { return "users" }

func (s *Users) Register(r *server.Router, d server.Deps) {
	s.d = d
	r.Handle("GET", "/v1/users", s.list)
	r.Handle("POST", "/v1/users", s.create)
	r.Handle("GET", "/v1/users/client", s.client)
	r.Handle("PUT", "/v1/users/client/secret", s.rotateSecret)
	r.Handle("POST", "/v1/users/sso-token", s.ssoToken)
	r.Handle("GET", "/v1/users/is-password-set", s.isPasswordSet)
	r.Handle("GET", "/v1/users/{userId}", s.get)
	r.Handle("PATCH", "/v1/users/{userId}", s.update)
	r.Handle("DELETE", "/v1/users/{userId}", s.delete)
	for _, p := range []string{"reset-password", "resend-email-verification", "mail-change-requests", "recovery-codes-reset-requests"} {
		r.Handle("POST", "/v1/users/{userId}/"+p, s.noopAction)
	}
}

var locales = map[string]bool{"de-DE": true, "de": true, "en-US": true, "en": true, "es": true, "es-ES": true, "pt-BR": true, "pt": true}

type userBody struct {
	FirstName        *string  `json:"firstName"`
	LastName         *string  `json:"lastName"`
	Email            *string  `json:"email"`
	Enabled          *bool    `json:"enabled"`
	TOTP             *bool    `json:"totp"`
	SecondaryEmail   *bool    `json:"secondaryEmail"`
	Locale           *string  `json:"locale"`
	Roles            *[]int64 `json:"roles"`
	SendInvoiceEmail *bool    `json:"sendInvoiceEmail"`
}

func badName(p *string) bool { return p != nil && (len(*p) < 1 || len(*p) > 255) }

func (s *Users) checkRoles(rs *[]int64) string {
	if rs == nil {
		return ""
	}
	for _, id := range *rs {
		if _, ok, _ := s.d.Store.Get(collRoles, key(id)); !ok {
			return "unknown role id " + key(id)
		}
	}
	return ""
}

func (s *Users) view(d store.Doc) map[string]any {
	out := httpx.Public(d)
	roles := []any{}
	rs := &Roles{s.core}
	for _, id := range ids(d, "_roles") {
		if rd, ok, _ := s.d.Store.Get(collRoles, key(id)); ok {
			roles = append(roles, rs.view(rd))
		}
	}
	out["roles"] = roles
	return out
}

func (s *Users) find(w http.ResponseWriter, r *http.Request) (store.Doc, bool) {
	if err := s.seed(); err != nil {
		httpx.Error(w, 500, err.Error())
		return nil, false
	}
	raw := r.PathValue("userId")
	d, ok, _ := s.d.Store.Get(collUsers, raw)
	if !ok {
		httpx.Error(w, 404, "Entry User not found by userId = "+raw)
		return nil, false
	}
	return d, true
}

func (s *Users) list(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.seed(); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	docs, err := s.d.Store.List(collUsers)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	q := r.URL.Query()
	var out []map[string]any
	for _, d := range docs {
		if v := q.Get("email"); v != "" && !strings.EqualFold(str(d["email"]), v) {
			continue
		}
		skip := false
		for _, f := range [][2]string{{"enabled", "enabled"}, {"owner", "owner"}, {"default", "_default"}} {
			if v := q.Get(f[0]); v != "" {
				b, _ := d[f[1]].(bool)
				skip = skip || (v == "true") != b
			}
		}
		if v := strings.ToLower(q.Get("search")); v != "" {
			hay := strings.ToLower(str(d["firstName"]) + " " + str(d["lastName"]) + " " + str(d["email"]))
			skip = skip || !strings.Contains(hay, v)
		}
		if !skip {
			out = append(out, s.view(d))
		}
	}
	httpx.List(w, r, out)
}

func (s *Users) create(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.seed(); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	var b userBody
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	switch {
	case b.FirstName == nil || b.LastName == nil || badName(b.FirstName) || badName(b.LastName):
		httpx.Error(w, 400, "firstName and lastName must be between 1 and 255 characters")
	case b.Email == nil || len(*b.Email) > 255 || !validEmail(*b.Email):
		httpx.Error(w, 400, "email must be a valid email address")
	case b.Enabled == nil || b.TOTP == nil:
		httpx.Error(w, 400, "enabled and totp are required")
	case b.Locale == nil || !locales[*b.Locale]:
		httpx.Error(w, 400, "locale must be one of: de-DE, de, en-US, en, es, es-ES, pt-BR, pt")
	default:
		if m := s.checkRoles(b.Roles); m != "" {
			httpx.Error(w, 400, m)
			return
		}
		users, _ := s.d.Store.List(collUsers)
		for _, u := range users {
			if strings.EqualFold(str(u["email"]), *b.Email) {
				httpx.Error(w, 409, "a user with this email already exists")
				return
			}
		}
		id := newUUID()
		doc := store.Doc{
			"tenantId": s.d.Cfg.TenantID, "customerId": s.d.Cfg.CustomerID, "userId": id,
			"firstName": *b.FirstName, "lastName": *b.LastName, "email": *b.Email, "emailVerified": false,
			"enabled": *b.Enabled, "totp": *b.TOTP, "secondaryEmail": flag(b.SecondaryEmail), "secondaryEmailAddress": nil,
			"locale": *b.Locale, "owner": false, "sendInvoiceEmail": flag(b.SendInvoiceEmail),
		}
		setRoles(doc, b.Roles)
		if err := s.d.Store.Put(collUsers, id, doc); err != nil {
			httpx.Error(w, 500, err.Error())
			return
		}
		httpx.Single(w, 201, map[string]any{"tenantId": doc["tenantId"], "customerId": doc["customerId"], "userId": id}, "/v1/users/"+id)
	}
}

func flag(p *bool) bool { return p != nil && *p }

func validEmail(e string) bool {
	a, err := mail.ParseAddress(e)
	return err == nil && a.Address == e && strings.Contains(e[strings.Index(e, "@"):], ".")
}

func setRoles(d store.Doc, rs *[]int64) {
	arr := []any{}
	if rs != nil {
		for _, id := range *rs {
			arr = append(arr, id)
		}
	}
	d["_roles"] = arr
}

func (s *Users) get(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.find(w, r)
	if !ok {
		return
	}
	httpx.Single(w, 200, s.view(d), "/v1/users/"+str(d["userId"]))
}

func (s *Users) update(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.find(w, r)
	if !ok {
		return
	}
	var b userBody
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	if badName(b.FirstName) || badName(b.LastName) {
		httpx.Error(w, 400, "firstName and lastName must be between 1 and 255 characters")
		return
	}
	if b.Locale != nil && !locales[*b.Locale] {
		httpx.Error(w, 400, "locale must be one of: de-DE, de, en-US, en, es, es-ES, pt-BR, pt")
		return
	}
	if m := s.checkRoles(b.Roles); m != "" {
		httpx.Error(w, 400, m)
		return
	}
	if d["owner"] == true && b.Enabled != nil && !*b.Enabled {
		httpx.Error(w, 403, "the owner cannot be disabled")
		return
	}
	set := func(k string, v any, ok bool) {
		if ok {
			d[k] = v
		}
	}
	if b.FirstName != nil {
		d["firstName"] = *b.FirstName
	}
	if b.LastName != nil {
		d["lastName"] = *b.LastName
	}
	if b.Locale != nil {
		d["locale"] = *b.Locale
	}
	set("enabled", flag(b.Enabled), b.Enabled != nil)
	set("totp", flag(b.TOTP), b.TOTP != nil)
	set("secondaryEmail", flag(b.SecondaryEmail), b.SecondaryEmail != nil)
	set("sendInvoiceEmail", flag(b.SendInvoiceEmail), b.SendInvoiceEmail != nil)
	if b.Roles != nil {
		setRoles(d, b.Roles)
	}
	id := str(d["userId"])
	if err := s.d.Store.Put(collUsers, id, d); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.JSON(w, 200, map[string]any{"_links": map[string]string{"self": "/v1/users/" + id}})
}

func (s *Users) delete(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.find(w, r)
	if !ok {
		return
	}
	if d["owner"] == true {
		httpx.Error(w, 403, "the owner cannot be deleted")
		return
	}
	if _, err := s.d.Store.Delete(collUsers, str(d["userId"])); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.NoContent(w)
}

// noopAction covers the e-mail driven flows (password reset, verification,
// mail change, recovery codes): no mail is sent, the request is only accepted.
func (s *Users) noopAction(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.find(w, r); ok {
		httpx.NoContent(w)
	}
}

func (s *Users) client(w http.ResponseWriter, r *http.Request) {
	httpx.Single(w, 200, map[string]any{
		"tenantId": s.d.Cfg.TenantID, "customerId": s.d.Cfg.CustomerID,
		"id": "00000000-0000-4000-8000-0000000000bb", "clientId": s.d.Cfg.ClientID, "secret": s.d.Auth.Secret(),
	}, "/v1/users/client")
}

// rotateSecret generates a new client secret, persists it, and returns it.
// The signing key is unaffected, so existing tokens stay valid.
func (s *Users) rotateSecret(w http.ResponseWriter, r *http.Request) {
	secret, err := s.d.Auth.Rotate(s.d.Store)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.Single(w, 200, map[string]any{
		"tenantId": s.d.Cfg.TenantID, "customerId": s.d.Cfg.CustomerID, "secret": secret,
	}, "/v1/users/client/secret")
}

func (s *Users) ssoToken(w http.ResponseWriter, r *http.Request) {
	tok := newUUID()
	httpx.Single(w, 200, map[string]any{
		"tenantId": s.d.Cfg.TenantID, "customerId": s.d.Cfg.CustomerID, "ssoToken": tok,
		"url": "https://my.contalocal.com/account/sso/" + tok,
	}, "/v1/users/sso-token")
}

// isPasswordSet reports true for the owner; users created through the API have not set one yet.
func (s *Users) isPasswordSet(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.seed(); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	id := r.URL.Query().Get("userId")
	d, ok, _ := s.d.Store.Get(collUsers, id)
	if !ok {
		httpx.Error(w, 404, "User not found")
		return
	}
	httpx.Single(w, 200, map[string]any{
		"tenantId": s.d.Cfg.TenantID, "customerId": s.d.Cfg.CustomerID, "isPasswordSet": d["owner"] == true,
	}, "/v1/users/is-password-set")
}
