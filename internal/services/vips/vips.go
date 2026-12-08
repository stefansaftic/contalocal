// Package vips implements /v1/vips (additional IPs that can be assigned to instances).
//
// On the real platform VIPs are provisioned by ContaLocal and cannot be created
// through the API, so the emulator seeds a small pool of documentation-range
// addresses (RFC 5737, 203.0.113.0/24) on first use. Assignment is metadata
// only: it does not add the address to the instance's container.
package vips

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/stefansaftic/contalocal/internal/catalog"
	"github.com/stefansaftic/contalocal/internal/httpx"
	"github.com/stefansaftic/contalocal/internal/server"
	"github.com/stefansaftic/contalocal/internal/store"
)

const (
	coll     = "vips"
	poolSize = 5
)

type Service struct {
	d  server.Deps
	mu sync.Mutex
}

func New() *Service { return &Service{} }

func (*Service) Name() string { return "vips" }

func (s *Service) Register(r *server.Router, d server.Deps) {
	s.d = d
	r.Handle("GET", "/v1/vips", s.list)
	r.Handle("GET", "/v1/vips/{ip}", s.get)
	r.Handle("POST", "/v1/vips/{ip}/{resourceType}/{resourceId}", s.assign)
	r.Handle("DELETE", "/v1/vips/{ip}/{resourceType}/{resourceId}", s.unassign)
}

func str(v any) string { s, _ := v.(string); return s }

// seed creates the pool once. Callers hold s.mu.
func (s *Service) seed() error {
	docs, err := s.d.Store.List(coll)
	if err != nil || len(docs) > 0 {
		return err
	}
	for i := 1; i <= poolSize; i++ {
		ip := fmt.Sprintf("203.0.113.%d", i+10)
		id := fmt.Sprintf("00000000-0000-4000-8000-%012d", i)
		doc := store.Doc{
			"tenantId": s.d.Cfg.TenantID, "customerId": s.d.Cfg.CustomerID,
			"vipId": id, "dataCenter": "European Union 1", "region": "EU",
			"resourceId": "", "resourceType": "null", "resourceName": "", "resourceDisplayName": "",
			"ipVersion": "v4", "type": "additional",
			"v4": map[string]any{"ip": ip, "gateway": "203.0.113.1", "netmaskCidr": 24,
				"broadcast": "203.0.113.255", "net": "203.0.113.0/24"},
			"_ip": ip,
		}
		if err := s.d.Store.Put(coll, ip, doc); err != nil {
			return err
		}
	}
	return nil
}

// view renders a VIP; an assignment whose instance no longer exists is shown
// (and treated) as unassigned.
func (s *Service) view(d store.Doc) map[string]any {
	if id := str(d["resourceId"]); id != "" {
		if _, ok, _ := s.d.Store.Get(catalog.CollInstances, id); !ok {
			d["resourceId"], d["resourceType"], d["resourceName"], d["resourceDisplayName"] = "", "null", "", ""
		}
	}
	return httpx.Public(d)
}

func (s *Service) all() ([]store.Doc, error) {
	if err := s.seed(); err != nil {
		return nil, err
	}
	return s.d.Store.List(coll)
}

func (s *Service) list(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	docs, err := s.all()
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	q := r.URL.Query()
	ips := map[string]bool{}
	for _, p := range strings.Split(q.Get("ips"), ",") {
		if p = strings.TrimSpace(p); p != "" {
			ips[p] = true
		}
	}
	var out []map[string]any
	for _, d := range docs {
		v := s.view(d)
		if len(ips) > 0 && !ips[str(d["_ip"])] {
			continue
		}
		ok := true
		for _, f := range []string{"ip", "resourceId", "resourceType", "resourceName", "resourceDisplayName", "ipVersion", "type", "dataCenter", "region"} {
			want := q.Get(f)
			if want == "" {
				continue
			}
			got := str(v[f])
			if f == "ip" {
				got = str(d["_ip"])
			}
			if f == "resourceName" || f == "resourceDisplayName" {
				ok = ok && strings.Contains(strings.ToLower(got), strings.ToLower(want))
			} else {
				ok = ok && got == want
			}
		}
		if ok {
			out = append(out, v)
		}
	}
	httpx.List(w, r, out)
}

func (s *Service) find(w http.ResponseWriter, r *http.Request) (store.Doc, bool) {
	docs, err := s.all()
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return nil, false
	}
	ip := r.PathValue("ip")
	for _, d := range docs {
		if d["_ip"] == ip {
			return d, true
		}
	}
	httpx.Error(w, 404, "Entry Vip not found by ip = "+ip)
	return nil, false
}

func (s *Service) get(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.find(w, r)
	if !ok {
		return
	}
	httpx.Single(w, 200, s.view(d), "/v1/vips/"+str(d["_ip"]))
}

func (s *Service) resource(w http.ResponseWriter, r *http.Request) (string, bool) {
	if rt := r.PathValue("resourceType"); rt != "instances" {
		if rt == "bare-metal" {
			httpx.Error(w, 501, "bare-metal resources are not emulated")
		} else {
			httpx.Error(w, 400, "resourceType must be one of: instances, bare-metal")
		}
		return "", false
	}
	id := r.PathValue("resourceId")
	if _, err := strconv.ParseInt(id, 10, 64); err != nil {
		httpx.Error(w, 404, "Instance not found")
		return "", false
	}
	return id, true
}

func (s *Service) assign(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.find(w, r)
	if !ok {
		return
	}
	id, ok := s.resource(w, r)
	if !ok {
		return
	}
	in, found, _ := s.d.Store.Get(catalog.CollInstances, id)
	if !found {
		httpx.Error(w, 404, "Instance not found")
		return
	}
	if in["region"] != d["region"] {
		httpx.Error(w, 400, fmt.Sprintf("instance is in region %v but the VIP is in region %v", in["region"], d["region"]))
		return
	}
	if cur := str(s.view(d)["resourceId"]); cur != "" {
		httpx.Error(w, 409, fmt.Sprintf("VIP is already assigned to instance %s", cur))
		return
	}
	d["resourceId"], d["resourceType"] = id, "instances"
	d["resourceName"], d["resourceDisplayName"] = str(in["name"]), str(in["displayName"])
	if err := s.d.Store.Put(coll, str(d["_ip"]), d); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.Single(w, 200, httpx.Public(d), fmt.Sprintf("/v1/vips/%s/instances/%s", str(d["_ip"]), id))
}

func (s *Service) unassign(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.find(w, r)
	if !ok {
		return
	}
	id, ok := s.resource(w, r)
	if !ok {
		return
	}
	if str(s.view(d)["resourceId"]) != id {
		httpx.Error(w, 404, "VIP is not assigned to this instance")
		return
	}
	d["resourceId"], d["resourceType"], d["resourceName"], d["resourceDisplayName"] = "", "null", "", ""
	if err := s.d.Store.Put(coll, str(d["_ip"]), d); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.NoContent(w)
}
