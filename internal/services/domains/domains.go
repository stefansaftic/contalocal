// Package domains implements /v1/domains, /v1/domains/handles and the
// registries-domains availability check. Domain registration is metadata only:
// no registrar is contacted and no DNS zone is created automatically.
package domains

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/stefansaftic/contalocal/internal/httpx"
	"github.com/stefansaftic/contalocal/internal/server"
	"github.com/stefansaftic/contalocal/internal/store"
)

const timeFmt = "2006-01-02T15:04:05.000Z"

var domainRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)

var cancelReasons = map[string]bool{
	"Technical issues / Outages / Performance": true,
	"Too expensive / price":                    true,
	"Product not needed anymore":               true,
	"Bad customer support":                     true,
	"Switch to a different Contabo product":    true,
	"Missing features":                         true,
	"Other":                                    true,
}

type Service struct {
	d  server.Deps
	mu sync.Mutex
}

func New() *Service { return &Service{} }

func (*Service) Name() string { return "domains" }

func (s *Service) Register(r *server.Router, d server.Deps) {
	s.d = d
	r.Handle("GET", "/v1/domains", s.list)
	r.Handle("POST", "/v1/domains", s.create)
	r.Handle("POST", "/v1/registries-domains/{domain}/check-availability", s.checkAvailability)
	r.Handle("GET", "/v1/domains/handles", s.listHandles)
	r.Handle("POST", "/v1/domains/handles", s.createHandle)
	r.Handle("GET", "/v1/domains/handles/{handleId}", s.getHandle)
	r.Handle("PUT", "/v1/domains/handles/{handleId}", s.updateHandle)
	r.Handle("PATCH", "/v1/domains/handles/{handleId}/default", s.setDefaultHandle)
	r.Handle("GET", "/v1/domains/{domain}", s.get)
	r.Handle("PATCH", "/v1/domains/{domain}", s.update)
	r.Handle("POST", "/v1/domains/{domain}/cancel", s.cancel)
	r.Handle("POST", "/v1/domains/{domain}/generate-auth-code", s.authCode)
	r.Handle("POST", "/v1/domains/{domain}/revoke-cancellation", s.revokeCancellation)
	r.Handle("POST", "/v1/domains/{domain}/transfer-out", s.confirmTransferOut)
	// A DELETE for transfer-out and a DELETE for a handle collide in Go's mux,
	// so one dispatcher serves both while coverage records the two real paths.
	r.HandleRaw("DELETE", "/v1/domains/{domain}/{action}", s.deleteDispatcher, func(req *http.Request) string {
		if req.PathValue("domain") == "handles" {
			return "/v1/domains/handles/{handleId}"
		}
		return "/v1/domains/{domain}/transfer-out"
	})
	r.Record("DELETE", "/v1/domains/{domain}/transfer-out")
	r.Record("DELETE", "/v1/domains/handles/{handleId}")
}

func (s *Service) deleteDispatcher(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("domain") == "handles" {
		s.deleteHandle(w, r, r.PathValue("action"))
		return
	}
	if r.PathValue("action") != "transfer-out" {
		httpx.Error(w, 404, "Not found")
		return
	}
	s.revokeTransferOut(w, r)
}

type domainHandles struct {
	Owner *string `json:"owner"`
	Admin *string `json:"admin"`
	Tech  *string `json:"tech"`
	Zone  *string `json:"zone"`
}

type nameserver struct {
	Hostname any `json:"hostname"`
	IPv4     any `json:"ipV4"`
	IPv6     any `json:"ipV6"`
}

type domainBody struct {
	Domain      *string        `json:"domain"`
	AuthCode    *string        `json:"authCode"`
	Handles     *domainHandles `json:"handles"`
	Nameservers *[]nameserver  `json:"nameservers"`
}

type cancelBody struct {
	Reason     *string `json:"reason"`
	ReasonText *string `json:"reasonText"`
	CancelDate *string `json:"cancelDate"`
}

func normalize(domain string) string { return strings.ToLower(strings.TrimSpace(domain)) }

func validDomain(domain string) bool {
	return len(domain) >= 4 && len(domain) <= 253 && domainRe.MatchString(domain)
}

func splitDomain(domain string) (sld, tld string) {
	parts := strings.Split(domain, ".")
	return strings.Join(parts[:len(parts)-1], "."), parts[len(parts)-1]
}

func nsList(in *[]nameserver) ([]any, string) {
	if in == nil || len(*in) == 0 {
		return nil, "nameservers must contain at least one entry"
	}
	out := []any{}
	for _, ns := range *in {
		var name string
		switch v := ns.Hostname.(type) {
		case string:
			name = v
		case []any:
			if len(v) > 0 {
				name, _ = v[0].(string)
			}
		}
		name = strings.TrimSpace(name)
		if name == "" {
			return nil, "nameservers.hostname must not be empty"
		}
		out = append(out, name)
	}
	return out, ""
}

func (s *Service) checkHandles(h *domainHandles) string {
	if h == nil {
		return "handles are required"
	}
	for _, f := range []struct {
		p  *string
		ok string
	}{{h.Owner, "owner"}, {h.Admin, "admin"}, {h.Tech, "tech"}, {h.Zone, "zone"}} {
		if f.p == nil || *f.p == "" {
			return "handles." + f.ok + " is required"
		}
		if _, found, _ := s.d.Store.Get(collHandles, *f.p); !found {
			return "unknown handle " + *f.p
		}
	}
	return ""
}

func handlesObj(h *domainHandles) map[string]any {
	return map[string]any{
		"owner": deref(h.Owner), "admin": deref(h.Admin),
		"tech": deref(h.Tech), "zone": deref(h.Zone),
	}
}

func newAuthCode() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	s := strings.ToUpper(hex.EncodeToString(b))
	return s[0:4] + "-" + s[4:8] + "-" + s[8:12] + "-" + s[12:16]
}

func (s *Service) list(w http.ResponseWriter, r *http.Request) {
	docs, err := s.d.Store.List(collDomains)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	q := r.URL.Query()
	out := []map[string]any{}
	for _, d := range docs {
		if v := q.Get("status"); v != "" && str(d["status"]) != v {
			continue
		}
		if v := strings.ToLower(q.Get("domain")); v != "" && !strings.Contains(strings.ToLower(str(d["domain"])), v) {
			continue
		}
		out = append(out, httpx.Public(d))
	}
	httpx.List(w, r, out)
}

func (s *Service) create(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var b domainBody
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	if b.Domain == nil || !validDomain(normalize(*b.Domain)) {
		httpx.Error(w, 400, "domain must be a valid domain name")
		return
	}
	if m := s.checkHandles(b.Handles); m != "" {
		httpx.Error(w, 400, m)
		return
	}
	nameservers, m := nsList(b.Nameservers)
	if m != "" {
		httpx.Error(w, 400, m)
		return
	}
	domain := normalize(*b.Domain)
	if _, exists, _ := s.d.Store.Get(collDomains, domain); exists {
		httpx.Error(w, 409, "domain "+domain+" already exists")
		return
	}
	now := s.d.Now().UTC()
	renewal := now.AddDate(1, 0, 0)
	sld, tld := splitDomain(domain)
	authCode := ""
	if b.AuthCode != nil {
		authCode = *b.AuthCode
	}
	if authCode == "" {
		authCode = newAuthCode()
	}
	doc := store.Doc{
		"tenantId": s.d.Cfg.TenantID, "customerId": s.d.Cfg.CustomerID,
		"domain": domain,
		"domainDetails": map[string]any{
			"sld": sld, "tld": tld, "domainPuny": domain,
		},
		"status": "ready", "nameservers": nameservers, "handles": handlesObj(b.Handles),
		"registrationDate": now.Format(timeFmt), "renewalDate": renewal.Format(timeFmt),
		"terminationDate": renewal.Format(timeFmt), "cancelDate": nil,
		"dnssecKeys": []any{}, "transferOutConfirmation": false,
		"_authCode": authCode, "_authCodeChanged": now.Format(timeFmt),
	}
	if err := s.d.Store.Put(collDomains, domain, doc); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.Single(w, 201, httpx.Public(doc), "/v1/domains/"+domain)
}

func (s *Service) find(w http.ResponseWriter, r *http.Request) (store.Doc, bool) {
	domain := normalize(r.PathValue("domain"))
	d, ok, err := s.d.Store.Get(collDomains, domain)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return nil, false
	}
	if !ok {
		httpx.Error(w, 404, "Entry Domain not found by domain = "+domain)
		return nil, false
	}
	return d, true
}

func (s *Service) get(w http.ResponseWriter, r *http.Request) {
	d, ok := s.find(w, r)
	if !ok {
		return
	}
	httpx.Single(w, 200, httpx.Public(d), "/v1/domains/"+str(d["domain"]))
}

func (s *Service) update(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.find(w, r)
	if !ok {
		return
	}
	var b domainBody
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	if b.Handles != nil {
		if m := s.checkHandles(b.Handles); m != "" {
			httpx.Error(w, 400, m)
			return
		}
		d["handles"] = handlesObj(b.Handles)
	}
	if b.Nameservers != nil {
		nameservers, m := nsList(b.Nameservers)
		if m != "" {
			httpx.Error(w, 400, m)
			return
		}
		d["nameservers"] = nameservers
	}
	if err := s.d.Store.Put(collDomains, str(d["domain"]), d); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.Single(w, 200, httpx.Public(d), "/v1/domains/"+str(d["domain"]))
}

func (s *Service) cancel(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.find(w, r)
	if !ok {
		return
	}
	var b cancelBody
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	if b.Reason != nil && !cancelReasons[*b.Reason] {
		httpx.Error(w, 400, "reason is not a valid cancellation reason")
		return
	}
	date := s.d.Now().UTC().AddDate(1, 0, 0)
	if b.CancelDate != nil && *b.CancelDate != "" {
		t, ok := parseTime(*b.CancelDate)
		if !ok {
			httpx.Error(w, 400, "cancelDate must be an ISO 8601 date-time")
			return
		}
		date = t
	}
	d["cancelDate"] = date.Format(timeFmt)
	if err := s.d.Store.Put(collDomains, str(d["domain"]), d); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	sld, tld := splitDomain(str(d["domain"]))
	httpx.JSON(w, 200, map[string]any{
		"data": []any{map[string]any{
			"tenantId": d["tenantId"], "customerId": d["customerId"], "domain": d["domain"],
			"sld": sld, "tld": tld, "cancelDate": d["cancelDate"],
		}},
		"_links": map[string]string{"self": "/v1/domains/" + str(d["domain"])},
	})
}

func (s *Service) revokeCancellation(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.find(w, r)
	if !ok {
		return
	}
	d["cancelDate"] = nil
	if err := s.d.Store.Put(collDomains, str(d["domain"]), d); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.NoContent(w)
}

func (s *Service) authCode(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.find(w, r)
	if !ok {
		return
	}
	code := str(d["_authCode"])
	if code == "" {
		code = newAuthCode()
	}
	d["_authCode"] = code
	d["_authCodeChanged"] = s.d.Now().UTC().Format(timeFmt)
	if err := s.d.Store.Put(collDomains, str(d["domain"]), d); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	view := httpx.Public(d)
	view["authCode"] = code
	view["authCodeChanged"] = d["_authCodeChanged"]
	httpx.Single(w, 200, view, "/v1/domains/"+str(d["domain"])+"/generate-auth-code")
}

func (s *Service) confirmTransferOut(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.find(w, r)
	if !ok {
		return
	}
	d["transferOutConfirmation"] = true
	d["status"] = "transferring out"
	if err := s.d.Store.Put(collDomains, str(d["domain"]), d); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.NoContent(w)
}

func (s *Service) revokeTransferOut(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.find(w, r)
	if !ok {
		return
	}
	d["transferOutConfirmation"] = false
	d["status"] = "ready"
	if err := s.d.Store.Put(collDomains, str(d["domain"]), d); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.NoContent(w)
}

func (s *Service) checkAvailability(w http.ResponseWriter, r *http.Request) {
	domain := normalize(r.PathValue("domain"))
	if !validDomain(domain) {
		httpx.Error(w, 400, "domain must be a valid domain name")
		return
	}
	if _, exists, _ := s.d.Store.Get(collDomains, domain); exists {
		httpx.Error(w, 404, "domain "+domain+" is not available")
		return
	}
	httpx.NoContent(w)
}

func parseTime(v string) (time.Time, bool) {
	for _, l := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05", "2006-01-02"} {
		if t, err := time.Parse(l, v); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}
