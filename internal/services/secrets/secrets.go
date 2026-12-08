// Package secrets implements /v1/secrets (passwords and SSH public keys).
package secrets

import (
	"net/http"
	"strconv"
	"strings"
	"unicode"

	"github.com/stefansaftic/contalocal/internal/httpx"
	"github.com/stefansaftic/contalocal/internal/server"
	"github.com/stefansaftic/contalocal/internal/store"
)

const coll = "secrets"

// Coll is the store collection name, shared with services that reference secrets.
const Coll = coll

type Service struct{ d server.Deps }

func New() *Service { return &Service{} }

func (*Service) Name() string { return "secrets" }

func (s *Service) Register(r *server.Router, d server.Deps) {
	s.d = d
	r.Handle("GET", "/v1/secrets", s.list)
	r.Handle("POST", "/v1/secrets", s.create)
	r.Handle("GET", "/v1/secrets/{secretId}", s.get)
	r.Handle("PATCH", "/v1/secrets/{secretId}", s.update)
	r.Handle("DELETE", "/v1/secrets/{secretId}", s.delete)
}

type body struct {
	Name  *string `json:"name"`
	Value *string `json:"value"`
	Type  *string `json:"type"`
}

func (s *Service) list(w http.ResponseWriter, r *http.Request) {
	docs, err := s.d.Store.List(coll)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	// The list endpoint never exposes secret values.
	for _, d := range docs {
		delete(d, "value")
	}
	if n := r.URL.Query().Get("name"); n != "" {
		kept := docs[:0]
		for _, d := range docs {
			if strings.Contains(strings.ToLower(d["name"].(string)), strings.ToLower(n)) {
				kept = append(kept, d)
			}
		}
		docs = kept
	}
	if t := r.URL.Query().Get("type"); t != "" {
		kept := docs[:0]
		for _, d := range docs {
			if d["type"] == t {
				kept = append(kept, d)
			}
		}
		docs = kept
	}
	httpx.List(w, r, docs)
}

func (s *Service) create(w http.ResponseWriter, r *http.Request) {
	var b body
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	if b.Name == nil || b.Value == nil || b.Type == nil {
		httpx.Error(w, 400, "name, value and type are required")
		return
	}
	if m := validName(*b.Name); m != "" {
		httpx.Error(w, 400, m)
		return
	}
	if *b.Type != "password" && *b.Type != "ssh" {
		httpx.Error(w, 400, "type must be one of: password, ssh")
		return
	}
	if m := validValue(*b.Type, *b.Value); m != "" {
		httpx.Error(w, 400, m)
		return
	}
	id, err := s.d.Store.NextID(coll)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	now := s.d.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	doc := store.Doc{
		"tenantId": s.d.Cfg.TenantID, "customerId": s.d.Cfg.CustomerID,
		"secretId": id, "name": *b.Name, "type": *b.Type, "value": *b.Value,
		"createdAt": now, "updatedAt": nil,
	}
	if err := s.d.Store.Put(coll, key(id), doc); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	// The real API omits the value on create and links to the collection.
	created := make(store.Doc, len(doc))
	for k, v := range doc {
		if k != "value" {
			created[k] = v
		}
	}
	httpx.Single(w, 201, created, "/v1/secrets")
}

func (s *Service) get(w http.ResponseWriter, r *http.Request) {
	id, doc, ok := s.find(w, r)
	if !ok {
		return
	}
	httpx.Single(w, 200, doc, "/v1/secrets/"+key(id))
}

func (s *Service) update(w http.ResponseWriter, r *http.Request) {
	id, doc, ok := s.find(w, r)
	if !ok {
		return
	}
	var b body
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	if b.Name != nil {
		if m := validName(*b.Name); m != "" {
			httpx.Error(w, 400, m)
			return
		}
		doc["name"] = *b.Name
	}
	if b.Value != nil {
		if m := validValue(doc["type"].(string), *b.Value); m != "" {
			httpx.Error(w, 400, m)
			return
		}
		doc["value"] = *b.Value
	}
	doc["updatedAt"] = s.d.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	if err := s.d.Store.Put(coll, key(id), doc); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.JSON(w, 200, map[string]any{"_links": map[string]string{"self": "/v1/secrets/" + key(id)}})
}

func (s *Service) delete(w http.ResponseWriter, r *http.Request) {
	id, _, ok := s.find(w, r)
	if !ok {
		return
	}
	if _, err := s.d.Store.Delete(coll, key(id)); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.NoContent(w)
}

func (s *Service) find(w http.ResponseWriter, r *http.Request) (int64, store.Doc, bool) {
	raw := r.PathValue("secretId")
	notFound := "Entry Secret not found by secretId = " + raw
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		httpx.Error(w, 404, notFound)
		return 0, nil, false
	}
	doc, ok, err := s.d.Store.Get(coll, key(id))
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return 0, nil, false
	}
	if !ok {
		httpx.Error(w, 404, notFound)
		return 0, nil, false
	}
	return id, doc, true
}

func validName(n string) string {
	if len(n) < 1 || len(n) > 255 {
		return "name must be between 1 and 255 characters"
	}
	return ""
}

func validValue(typ, v string) string {
	if len(v) < 8 {
		return "value must be at least 8 characters"
	}
	if typ == "password" && !strongPassword(v) {
		return "password must contain upper and lower case characters, and either one digit with two special characters (!@#$^&*?_~) or three digits with one special character"
	}
	return ""
}

// strongPassword mirrors the documented rule: upper+lower, and (>=1 digit and
// >=2 specials) or (>=3 digits and >=1 special), specials from !@#$^&*?_~.
func strongPassword(p string) bool {
	var upper, lower bool
	digits, specials := 0, 0
	for _, c := range p {
		switch {
		case unicode.IsUpper(c):
			upper = true
		case unicode.IsLower(c):
			lower = true
		case unicode.IsDigit(c):
			digits++
		case strings.ContainsRune("!@#$^&*?_~", c):
			specials++
		}
	}
	return upper && lower && ((digits >= 1 && specials >= 2) || (digits >= 3 && specials >= 1))
}

func key(id int64) string { return strconv.FormatInt(id, 10) }
