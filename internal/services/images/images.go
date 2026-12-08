// Package images implements /v1/compute/images (standard and custom images).
package images

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/stefansaftic/contalocal/internal/catalog"
	"github.com/stefansaftic/contalocal/internal/httpx"
	"github.com/stefansaftic/contalocal/internal/server"
	"github.com/stefansaftic/contalocal/internal/store"
)

const (
	Coll                = "images"
	defaultImageQuotaMb = 25600
	timeFmt             = "2006-01-02T15:04:05.000Z"
)

type Service struct{ d server.Deps }

func New() *Service { return &Service{} }

func (*Service) Name() string { return "images" }

func (s *Service) Register(r *server.Router, d server.Deps) {
	s.d = d
	r.Handle("GET", "/v1/compute/images", s.list)
	r.Handle("POST", "/v1/compute/images", s.create)
	// "stats" is a literal segment, more specific than {imageId}.
	r.Handle("GET", "/v1/compute/images/stats", s.stats)
	r.Handle("GET", "/v1/compute/images/{imageId}", s.get)
	r.Handle("PATCH", "/v1/compute/images/{imageId}", s.update)
	r.Handle("DELETE", "/v1/compute/images/{imageId}", s.delete)
}

// Lookup finds a standard or custom image by id.
func Lookup(st store.Store, id string) (store.Doc, bool) {
	if i, ok := catalog.FindImage(id); ok {
		return standardDoc(i), true
	}
	d, ok, _ := st.Get(Coll, id)
	return d, ok
}

func standardDoc(i catalog.Image) store.Doc {
	return store.Doc{
		"imageId": i.ID, "tenantId": "DE", "customerId": "",
		"name": i.Name, "description": i.Description, "url": "",
		"sizeMb": i.SizeMb, "uploadedSizeMb": i.SizeMb,
		"osType": i.OSType, "version": i.Version, "format": "qcow2",
		"status": "", "errorMessage": "", "standardImage": true, "gpu": i.GPU,
		"creationDate": "2020-01-01T00:00:00.000Z", "lastModifiedDate": "2020-01-01T00:00:00.000Z",
		"tags": []any{},
	}
}

func (s *Service) all() ([]store.Doc, error) {
	out := make([]store.Doc, 0, len(catalog.StandardImages)+4)
	for _, i := range catalog.StandardImages {
		d := standardDoc(i)
		d["tenantId"], d["customerId"] = s.d.Cfg.TenantID, s.d.Cfg.CustomerID
		out = append(out, d)
	}
	custom, err := s.d.Store.List(Coll)
	return append(out, custom...), err
}

func (s *Service) list(w http.ResponseWriter, r *http.Request) {
	docs, err := s.all()
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	q := r.URL.Query()
	kept := docs[:0]
	for _, d := range docs {
		if n := q.Get("name"); n != "" && !contains(d["name"], n) {
			continue
		}
		if v := q.Get("standardImage"); v != "" && (v == "true") != d["standardImage"].(bool) {
			continue
		}
		if v := q.Get("gpu"); v != "" && (v == "true") != d["gpu"].(bool) {
			continue
		}
		if sq := q.Get("search"); sq != "" && !contains(d["name"], sq) && !contains(d["description"], sq) {
			continue
		}
		kept = append(kept, d)
	}
	httpx.List(w, r, kept)
}

func contains(v any, sub string) bool {
	s, _ := v.(string)
	return strings.Contains(strings.ToLower(s), strings.ToLower(sub))
}

type createBody struct {
	Name        *string `json:"name"`
	Description *string `json:"description"`
	URL         *string `json:"url"`
	OSType      *string `json:"osType"`
	Version     *string `json:"version"`
}

func (s *Service) create(w http.ResponseWriter, r *http.Request) {
	var b createBody
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	if b.Name == nil || b.URL == nil || b.OSType == nil || b.Version == nil {
		httpx.Error(w, 400, "name, url, osType and version are required")
		return
	}
	if u, err := url.Parse(*b.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		httpx.Error(w, 400, "url must be a valid http(s) URL")
		return
	}
	if *b.OSType != "Linux" && *b.OSType != "Windows" {
		httpx.Error(w, 400, "osType must be one of: Windows, Linux")
		return
	}
	custom, _ := s.d.Store.List(Coll)
	for _, c := range custom {
		if c["name"] == *b.Name {
			httpx.Error(w, 409, "an image with this name already exists")
			return
		}
	}
	id := newUUID()
	now := s.d.Now().UTC().Format(timeFmt)
	desc := ""
	if b.Description != nil {
		desc = *b.Description
	}
	format := "qcow2"
	if strings.HasSuffix(strings.ToLower(*b.URL), ".iso") {
		format = "iso"
	}
	// The URL is never fetched; the image is immediately usable (size 0). The
	// real API reports "downloading" and then "downloaded"; local callers get
	// the terminal state immediately.
	doc := store.Doc{
		"imageId": id, "tenantId": s.d.Cfg.TenantID, "customerId": s.d.Cfg.CustomerID,
		"name": *b.Name, "description": desc, "url": *b.URL,
		"sizeMb": float64(0), "uploadedSizeMb": float64(0),
		"osType": *b.OSType, "version": *b.Version, "format": format,
		"status": "downloaded", "errorMessage": nil, "standardImage": false, "gpu": false,
		"creationDate": now, "lastModifiedDate": now, "tags": []any{},
	}
	if err := s.d.Store.Put(Coll, id, doc); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.Single(w, 201, s.ref(id), "/v1/compute/images/"+id)
}

func (s *Service) get(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("imageId")
	if i, ok := catalog.FindImage(id); ok {
		d := standardDoc(i)
		d["tenantId"], d["customerId"] = s.d.Cfg.TenantID, s.d.Cfg.CustomerID
		httpx.Single(w, 200, d, "/v1/compute/images/"+id)
		return
	}
	d, ok, err := s.d.Store.Get(Coll, id)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	if !ok {
		httpx.Error(w, 404, "Entry Image not found by imageId = "+id)
		return
	}
	httpx.Single(w, 200, d, "/v1/compute/images/"+id)
}

func (s *Service) update(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("imageId")
	if _, std := catalog.FindImage(id); std {
		httpx.Error(w, 403, "Standard images cannot be modified")
		return
	}
	d, ok, _ := s.d.Store.Get(Coll, id)
	if !ok {
		httpx.Error(w, 404, "Entry Image not found by imageId = "+id)
		return
	}
	var b createBody
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	if b.Name != nil {
		d["name"] = *b.Name
	}
	if b.Description != nil {
		d["description"] = *b.Description
	}
	d["lastModifiedDate"] = s.d.Now().UTC().Format(timeFmt)
	if err := s.d.Store.Put(Coll, id, d); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.Single(w, 200, s.ref(id), "/v1/compute/images/"+id)
}

func (s *Service) delete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("imageId")
	if _, std := catalog.FindImage(id); std {
		httpx.Error(w, 403, "Standard images cannot be deleted")
		return
	}
	found, err := s.d.Store.Delete(Coll, id)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	if !found {
		httpx.Error(w, 404, "Entry Image not found by imageId = "+id)
		return
	}
	httpx.NoContent(w)
}

func (s *Service) stats(w http.ResponseWriter, _ *http.Request) {
	quota := s.d.Cfg.ImageQuotaMb
	if quota <= 0 {
		quota = defaultImageQuotaMb
	}
	custom, _ := s.d.Store.List(Coll)
	used := 0
	for _, c := range custom {
		if size, ok := c["sizeMb"].(float64); ok {
			used += int(size)
		}
	}
	httpx.Single(w, 200, map[string]any{
		"tenantId": s.d.Cfg.TenantID, "customerId": s.d.Cfg.CustomerID,
		"currentImagesCount": len(custom), "totalSizeMb": quota,
		"usedSizeMb": used, "freeSizeMb": quota - used,
	}, "/v1/compute/images/stats")
}

func (s *Service) ref(id string) map[string]any {
	return map[string]any{"tenantId": s.d.Cfg.TenantID, "customerId": s.d.Cfg.CustomerID, "imageId": id}
}
