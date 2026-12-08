package iam

import (
	_ "embed"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/stefansaftic/contalocal/internal/httpx"
	"github.com/stefansaftic/contalocal/internal/server"
	"github.com/stefansaftic/contalocal/internal/store"
)

// apiPermissionsJSON is the real GET /v1/roles/api-permissions list.
//
//go:embed api_permissions.json
var apiPermissionsJSON []byte

var mu sync.Mutex // one lock for users and roles: they reference each other

type Roles struct{ core }

func NewRoles() *Roles { return &Roles{core{mu: &mu}} }

func (*Roles) Name() string { return "roles" }

func (s *Roles) Register(r *server.Router, d server.Deps) {
	s.d = d
	r.Handle("GET", "/v1/roles", s.list)
	r.Handle("POST", "/v1/roles", s.create)
	r.Handle("GET", "/v1/roles/api-permissions", s.apiPermissions)
	r.Handle("GET", "/v1/roles/{roleId}", s.get)
	r.Handle("PUT", "/v1/roles/{roleId}", s.update)
	r.Handle("DELETE", "/v1/roles/{roleId}", s.delete)
}

var actionSet = map[string]bool{"CREATE": true, "READ": true, "UPDATE": true, "DELETE": true}

type permission struct {
	APIName   *string  `json:"apiName"`
	Actions   []string `json:"actions"`
	Resources []int64  `json:"resources"`
}

type roleBody struct {
	Name               *string      `json:"name"`
	Admin              *bool        `json:"admin"`
	AccessAllResources *bool        `json:"accessAllResources"`
	Permissions        []permission `json:"permissions"`
}

// build validates a create/replace body and produces the stored permissions.
func (s *Roles) build(b roleBody) ([]any, string) {
	if b.Name == nil || *b.Name == "" || len(*b.Name) > 255 {
		return nil, "name must be between 1 and 255 characters"
	}
	if b.Admin == nil || b.AccessAllResources == nil {
		return nil, "admin and accessAllResources are required"
	}
	perms := []any{}
	for i, p := range b.Permissions {
		at := "permissions[" + strconv.Itoa(i) + "]: "
		if p.APIName == nil || *p.APIName == "" || len(*p.APIName) > 255 {
			return nil, at + "apiName must be between 1 and 255 characters"
		}
		if len(p.Actions) == 0 {
			return nil, at + "actions should not be empty"
		}
		acts := make([]any, 0, len(p.Actions))
		for _, a := range p.Actions {
			if !actionSet[a] {
				return nil, at + "actions must be one of: CREATE, READ, UPDATE, DELETE"
			}
			acts = append(acts, a)
		}
		res := make([]any, 0, len(p.Resources))
		for _, t := range p.Resources {
			if _, ok, _ := s.d.Store.Get(collTags, key(t)); !ok {
				return nil, at + "unknown tag id " + key(t)
			}
			res = append(res, t)
		}
		perms = append(perms, map[string]any{"apiName": *p.APIName, "actions": acts, "_tags": res})
	}
	return perms, ""
}

// view expands each permission's tag ids into {tagId, tagName}.
func (s *Roles) view(d store.Doc) map[string]any {
	out := httpx.Public(d)
	perms := []any{}
	arr, _ := d["permissions"].([]any)
	for _, p := range arr {
		pm, _ := p.(map[string]any)
		res := []any{}
		for _, t := range ids(pm, "_tags") {
			if tag, ok, _ := s.d.Store.Get(collTags, key(t)); ok {
				res = append(res, map[string]any{"tagId": t, "tagName": tag["name"]})
			}
		}
		view := map[string]any{"apiName": pm["apiName"], "actions": pm["actions"]}
		if len(res) > 0 {
			view["resources"] = res
		}
		perms = append(perms, view)
	}
	if len(perms) == 0 {
		delete(out, "permissions")
	} else {
		out["permissions"] = perms
	}
	return out
}

func (s *Roles) find(w http.ResponseWriter, r *http.Request) (int64, store.Doc, bool) {
	if err := s.seed(); err != nil {
		httpx.Error(w, 500, err.Error())
		return 0, nil, false
	}
	raw := r.PathValue("roleId")
	id, err := strconv.ParseInt(raw, 10, 64)
	if err == nil {
		if d, ok, _ := s.d.Store.Get(collRoles, key(id)); ok {
			return id, d, true
		}
	}
	httpx.Error(w, 404, "Entry Role not found by roleId = "+raw)
	return 0, nil, false
}

func (s *Roles) list(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.seed(); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	docs, err := s.d.Store.List(collRoles)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	q := r.URL.Query()
	has := func(sub, v string) bool { return strings.Contains(strings.ToLower(sub), strings.ToLower(v)) }
	var out []map[string]any
	for _, d := range docs {
		v := s.view(d)
		if n := q.Get("name"); n != "" && !has(str(d["name"]), n) {
			continue
		}
		if t := q.Get("type"); t != "" && d["type"] != t {
			continue
		}
		if a := q.Get("apiName"); a != "" || q.Get("tagName") != "" {
			hit := false
			perms, _ := v["permissions"].([]any)
			for _, p := range perms {
				pm := p.(map[string]any)
				if a != "" && !has(str(pm["apiName"]), a) {
					continue
				}
				if tn := q.Get("tagName"); tn != "" {
					tagHit := false
					resources, _ := pm["resources"].([]any)
					for _, rs := range resources {
						tagHit = tagHit || has(str(rs.(map[string]any)["tagName"]), tn)
					}
					if !tagHit {
						continue
					}
				}
				hit = true
			}
			if !hit {
				continue
			}
		}
		out = append(out, v)
	}
	httpx.List(w, r, out)
}

func (s *Roles) create(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.seed(); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	var b roleBody
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	perms, msg := s.build(b)
	if msg != "" {
		httpx.Error(w, 400, msg)
		return
	}
	n, err := s.d.Store.NextID(collRoles)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	id := customRoleIDs + n
	doc := store.Doc{
		"tenantId": s.d.Cfg.TenantID, "customerId": s.d.Cfg.CustomerID, "roleId": id,
		"name": *b.Name, "admin": *b.Admin, "accessAllResources": *b.AccessAllResources,
		"type": "custom", "permissions": perms,
	}
	if err := s.d.Store.Put(collRoles, key(id), doc); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.Single(w, 201, map[string]any{"tenantId": doc["tenantId"], "customerId": doc["customerId"], "roleId": id}, "/v1/roles/"+key(id))
}

func (s *Roles) get(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, d, ok := s.find(w, r)
	if !ok {
		return
	}
	httpx.Single(w, 200, s.view(d), "/v1/roles/"+key(id))
}

func (s *Roles) update(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, d, ok := s.find(w, r)
	if !ok {
		return
	}
	if d["type"] == "default" {
		httpx.Error(w, 403, "default roles cannot be modified")
		return
	}
	var b roleBody
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	perms, msg := s.build(b)
	if msg != "" {
		httpx.Error(w, 400, msg)
		return
	}
	d["name"], d["admin"], d["accessAllResources"], d["permissions"] = *b.Name, *b.Admin, *b.AccessAllResources, perms
	if err := s.d.Store.Put(collRoles, key(id), d); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.JSON(w, 200, map[string]any{"_links": map[string]string{"self": "/v1/roles/" + key(id)}})
}

func (s *Roles) delete(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, d, ok := s.find(w, r)
	if !ok {
		return
	}
	if d["type"] == "default" {
		httpx.Error(w, 403, "default roles cannot be deleted")
		return
	}
	users, _ := s.d.Store.List(collUsers)
	for _, u := range users {
		for _, rid := range ids(u, "_roles") {
			if rid == id {
				httpx.Error(w, 409, "role is still assigned to user "+str(u["userId"]))
				return
			}
		}
	}
	if _, err := s.d.Store.Delete(collRoles, key(id)); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.NoContent(w)
}

func (s *Roles) apiPermissions(w http.ResponseWriter, r *http.Request) {
	q := strings.ToLower(r.URL.Query().Get("apiName"))
	var all []struct {
		APIName string   `json:"apiName"`
		Actions []string `json:"actions"`
	}
	if err := json.Unmarshal(apiPermissionsJSON, &all); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	out := []map[string]any{}
	for _, p := range all {
		if q == "" || strings.Contains(strings.ToLower(p.APIName), q) {
			out = append(out, map[string]any{"apiName": p.APIName, "actions": p.Actions})
		}
	}
	httpx.List(w, r, out)
}
