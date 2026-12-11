// Package tags implements /v1/tags and tag assignments.
package tags

import (
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/stefansaftic/contalocal/internal/httpx"
	"github.com/stefansaftic/contalocal/internal/server"
	"github.com/stefansaftic/contalocal/internal/store"
)

const (
	collTags    = "tags"
	collAssigns = "tag_assignments"
	defColor    = "#0A78C3"
)

// Tag assignments are not validated against real resources yet (compute and
// other services land in later phases); resourceName falls back to the id.
var resourceTypes = map[string]bool{
	"instance": true, "image": true, "object-storage": true,
	"private-network": true, "vip": true, "firewall": true, "dns-zone": true,
}

type Service struct{ d server.Deps }

func New() *Service { return &Service{} }

func (*Service) Name() string { return "tags" }

func (s *Service) Register(r *server.Router, d server.Deps) {
	s.d = d
	r.Handle("GET", "/v1/tags", s.list)
	r.Handle("POST", "/v1/tags", s.create)
	r.Handle("GET", "/v1/tags/{tagId}", s.get)
	r.Handle("PATCH", "/v1/tags/{tagId}", s.update)
	r.Handle("DELETE", "/v1/tags/{tagId}", s.delete)
	r.Handle("GET", "/v1/tags/{tagId}/assignments", s.listAssignments)
	r.Handle("GET", "/v1/tags/{tagId}/assignments/{resourceType}/{resourceId}", s.getAssignment)
	r.Handle("POST", "/v1/tags/{tagId}/assignments/{resourceType}/{resourceId}", s.createAssignment)
	r.Handle("DELETE", "/v1/tags/{tagId}/assignments/{resourceType}/{resourceId}", s.deleteAssignment)
}

type body struct {
	Name        *string `json:"name"`
	Color       *string `json:"color"`
	Description *string `json:"description"`
}

var colorRe = regexp.MustCompile(`^#(?:[0-9a-fA-F]{3}){1,2}$`)

func (b body) validate(requireName bool) []string {
	var out []string
	if b.Name == nil {
		if requireName {
			out = append(out,
				"name must be shorter than or equal to 255 characters",
				"name must be longer than or equal to 1 characters",
				"name must be a string",
			)
		}
	} else {
		name := *b.Name
		if len(name) > 255 {
			out = append(out, "name must be shorter than or equal to 255 characters")
		}
		if len(name) < 1 {
			out = append(out, "name must be longer than or equal to 1 characters")
		}
	}
	if b.Color != nil && !colorRe.MatchString(*b.Color) {
		out = append(out, "color must match ^#(?:[0-9a-fA-F]{3}){1,2}$ regular expression")
	}
	return out
}

// nameTaken reports whether another tag already uses name. Tag names are
// unique and case-sensitive, like the live API.
func (s *Service) nameTaken(name string, except int64) bool {
	docs, _ := s.d.Store.List(collTags)
	for _, d := range docs {
		if fmt.Sprint(d["name"]) != name {
			continue
		}
		if id, ok := d["tagId"].(float64); ok && int64(id) == except {
			continue
		}
		return true
	}
	return false
}

func (s *Service) list(w http.ResponseWriter, r *http.Request) {
	docs, err := s.d.Store.List(collTags)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	if n := r.URL.Query().Get("name"); n != "" {
		kept := docs[:0]
		for _, t := range docs {
			if strings.Contains(strings.ToLower(fmt.Sprint(t["name"])), strings.ToLower(n)) {
				kept = append(kept, t)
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
	if msgs := b.validate(true); len(msgs) > 0 {
		httpx.ErrorMessages(w, 400, msgs)
		return
	}
	if s.nameTaken(*b.Name, 0) {
		httpx.Error(w, 409, "Entry Tag is not unique by name = "+*b.Name)
		return
	}
	id, err := s.d.Store.NextID(collTags)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	color, desc := defColor, any(nil)
	if b.Color != nil {
		color = *b.Color
	}
	if b.Description != nil {
		desc = *b.Description
	}
	doc := store.Doc{
		"tenantId": s.d.Cfg.TenantID, "customerId": s.d.Cfg.CustomerID,
		"tagId": id, "name": *b.Name, "color": color, "description": desc,
	}
	if err := s.d.Store.Put(collTags, key(id), doc); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.Single(w, 201, ref(doc), "/v1/tags/"+key(id))
}

func (s *Service) get(w http.ResponseWriter, r *http.Request) {
	id, doc, ok := s.find(w, r)
	if !ok {
		return
	}
	httpx.Single(w, 200, doc, "/v1/tags/"+key(id))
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
	if msgs := b.validate(false); len(msgs) > 0 {
		httpx.ErrorMessages(w, 400, msgs)
		return
	}
	if b.Name != nil && s.nameTaken(*b.Name, id) {
		httpx.Error(w, 409, "Entry Tag is not unique by name = "+*b.Name)
		return
	}
	if b.Name != nil {
		doc["name"] = *b.Name
	}
	if b.Color != nil {
		doc["color"] = *b.Color
	}
	if b.Description != nil {
		doc["description"] = *b.Description
	}
	if err := s.d.Store.Put(collTags, key(id), doc); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.JSON(w, 200, map[string]any{"_links": map[string]string{"self": "/v1/tags/" + key(id)}})
}

func (s *Service) delete(w http.ResponseWriter, r *http.Request) {
	id, _, ok := s.find(w, r)
	if !ok {
		return
	}
	// remove the tag's assignments too
	all, _ := s.d.Store.List(collAssigns)
	for _, a := range all {
		if int64(a["tagId"].(float64)) == id {
			_, _ = s.d.Store.Delete(collAssigns, assignKey(id, a["resourceType"].(string), a["resourceId"].(string)))
		}
	}
	if _, err := s.d.Store.Delete(collTags, key(id)); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.NoContent(w)
}

func (s *Service) listAssignments(w http.ResponseWriter, r *http.Request) {
	id, tag, ok := s.find(w, r)
	if !ok {
		return
	}
	all, err := s.d.Store.List(collAssigns)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	out := []map[string]any{}
	for _, a := range all {
		if int64(a["tagId"].(float64)) == id {
			out = append(out, s.assignView(tag, a))
		}
	}
	httpx.List(w, r, out)
}

func (s *Service) getAssignment(w http.ResponseWriter, r *http.Request) {
	id, tag, ok := s.find(w, r)
	if !ok {
		return
	}
	rt, rid := r.PathValue("resourceType"), r.PathValue("resourceId")
	a, found, _ := s.d.Store.Get(collAssigns, assignKey(id, rt, rid))
	if !found {
		httpx.Error(w, 404, "Tag assignment not found")
		return
	}
	httpx.JSON(w, 200, map[string]any{
		"data":   []any{s.assignView(tag, a)},
		"_links": assignLinks(id, rt, rid),
	})
}

func (s *Service) createAssignment(w http.ResponseWriter, r *http.Request) {
	id, _, ok := s.find(w, r)
	if !ok {
		return
	}
	rt, rid := r.PathValue("resourceType"), r.PathValue("resourceId")
	if !resourceTypes[rt] {
		httpx.Error(w, 400, "resourceType must be one of instance, image, object-storage, private-network, vip, firewall, dns-zone")
		return
	}
	k := assignKey(id, rt, rid)
	if _, exists, _ := s.d.Store.Get(collAssigns, k); exists {
		httpx.Error(w, 409, "Tag is already assigned to this resource")
		return
	}
	doc := store.Doc{
		"tenantId": s.d.Cfg.TenantID, "customerId": s.d.Cfg.CustomerID,
		"tagId": id, "resourceType": rt, "resourceId": rid, "resourceName": rid,
	}
	if err := s.d.Store.Put(collAssigns, k, doc); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.JSON(w, 201, map[string]any{"_links": assignLinks(id, rt, rid)})
}

func (s *Service) deleteAssignment(w http.ResponseWriter, r *http.Request) {
	id, _, ok := s.find(w, r)
	if !ok {
		return
	}
	found, err := s.d.Store.Delete(collAssigns, assignKey(id, r.PathValue("resourceType"), r.PathValue("resourceId")))
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	if !found {
		httpx.Error(w, 404, "Tag assignment not found")
		return
	}
	httpx.NoContent(w)
}

// find loads the tag named by the {tagId} path value, writing a 404 if absent.
func (s *Service) find(w http.ResponseWriter, r *http.Request) (int64, store.Doc, bool) {
	raw := r.PathValue("tagId")
	notFound := "Entry Tag not found by tagId = " + raw
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		httpx.Error(w, 404, notFound)
		return 0, nil, false
	}
	doc, ok, err := s.d.Store.Get(collTags, key(id))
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

func (s *Service) assignView(tag, a store.Doc) map[string]any {
	v := map[string]any{}
	for k, val := range a {
		v[k] = val
	}
	v["tagName"] = tag["name"]
	return v
}

func assignLinks(id int64, rt, rid string) map[string]string {
	l := map[string]string{
		"self": fmt.Sprintf("/v1/tags/%d/assignments/%s/%s", id, rt, rid),
		"tag":  fmt.Sprintf("/v1/tags/%d", id),
	}
	if rt == "instance" {
		l["_resource"] = "/v1/compute/instances/" + rid
	} else {
		l["_resource"] = "/v1/" + rt + "s/" + rid
	}
	return l
}

func key(id int64) string { return strconv.FormatInt(id, 10) }

func assignKey(id int64, rt, rid string) string { return fmt.Sprintf("%d/%s/%s", id, rt, rid) }

// ref is the create/update response payload: just the identifying fields.
func ref(d store.Doc) map[string]any {
	return map[string]any{"tenantId": d["tenantId"], "customerId": d["customerId"], "tagId": d["tagId"]}
}
