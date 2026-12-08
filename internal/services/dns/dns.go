// Package dns implements /v1/dns: PTR records for instance addresses, DNS
// zones and their records, and a small authoritative DNS server. ContaLocal
// creates a PTR for an instance's primary IPv4 and IPv6 named
// <instance name>.<instance domain> and manages the NS/SOA records of a zone.
package dns

import (
	"encoding/binary"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/stefansaftic/contalocal/internal/config"
	"github.com/stefansaftic/contalocal/internal/httpx"
	"github.com/stefansaftic/contalocal/internal/server"
	"github.com/stefansaftic/contalocal/internal/store"
)

const (
	// Coll is the store collection holding PTR records, keyed by canonical IP.
	Coll = "ptrs"

	defaultTTL      = 86400
	defaultListSize = 100

	// DefaultInstanceDomain mirrors the real provider.
	DefaultInstanceDomain = "contalocal.internal"
)

type Service struct{ d server.Deps }

func New() *Service { return &Service{} }

func (*Service) Name() string { return "dns" }

func (s *Service) Register(r *server.Router, d server.Deps) {
	s.d = d
	r.Handle("GET", "/v1/dns/ptrs", s.list)
	r.Handle("POST", "/v1/dns/ptrs", s.create)
	r.Handle("GET", "/v1/dns/ptrs/{ipAddress}", s.get)
	r.Handle("PUT", "/v1/dns/ptrs/{ipAddress}", s.update)
	r.Handle("DELETE", "/v1/dns/ptrs/{ipAddress}", s.delete)
	s.registerZones(r)
}

// InstanceDomain returns the configured naming suffix, defaulting to the real
// ContaLocal domain when the config is zero-valued (as in many unit tests).
func InstanceDomain(cfg config.Config) string {
	d := strings.Trim(strings.TrimSpace(cfg.InstanceDomain), ".")
	if d == "" {
		return DefaultInstanceDomain
	}
	return d
}

// InstanceFQDN is the DNS name the real API creates for an instance.
func InstanceFQDN(cfg config.Config, name string) string {
	return strings.TrimSpace(name) + "." + InstanceDomain(cfg)
}

// EnsureInstance writes the default PTR records for an instance's primary
// IPv4 and IPv6 addresses. Existing records are overwritten, matching a
// fresh provisioning.
func EnsureInstance(st store.Store, cfg config.Config, doc store.Doc) error {
	name := strings.TrimSpace(str(doc["name"]))
	if name == "" {
		return nil
	}
	ptr := InstanceFQDN(cfg, name)
	for _, raw := range instanceIPs(doc) {
		ip, ok := canonicalIP(raw)
		if !ok {
			continue
		}
		rec := store.Doc{
			"tenantId": cfg.TenantID, "customerId": cfg.CustomerID,
			"ip": ip, "ttl": int64(defaultTTL), "ptr": ptr,
		}
		if err := st.Put(Coll, ip, rec); err != nil {
			return err
		}
	}
	return nil
}

// RemoveInstance deletes the PTR records for an instance's addresses.
func RemoveInstance(st store.Store, doc store.Doc) error {
	for _, raw := range instanceIPs(doc) {
		ip, ok := canonicalIP(raw)
		if !ok {
			continue
		}
		if _, err := st.Delete(Coll, ip); err != nil {
			return err
		}
	}
	return nil
}

func instanceIPs(doc store.Doc) []string {
	cfg, _ := doc["ipConfig"].(map[string]any)
	var out []string
	for _, fam := range []string{"v4", "v6"} {
		m, _ := cfg[fam].(map[string]any)
		if ip, ok := m["ip"].(string); ok && ip != "" {
			out = append(out, ip)
		}
	}
	return out
}

func (s *Service) list(w http.ResponseWriter, r *http.Request) {
	docs, err := s.d.Store.List(Coll)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	q := r.URL.Query()
	ips := map[string]bool{}
	for _, p := range strings.Split(q.Get("ips"), ",") {
		if ip, ok := canonicalIP(p); ok {
			ips[ip] = true
		}
	}
	kept := docs[:0]
	for _, d := range docs {
		if v := q.Get("customerId"); v != "" && str(d["customerId"]) != v {
			continue
		}
		if v := q.Get("tenantId"); v != "" && str(d["tenantId"]) != v {
			continue
		}
		if len(ips) > 0 && !ips[str(d["ip"])] {
			continue
		}
		if v := q.Get("search"); v != "" && !contains(d["ip"], v) && !contains(d["ptr"], v) {
			continue
		}
		kept = append(kept, d)
	}
	// The real PTR list defaults to 100 elements per page, unlike most lists.
	httpx.List(w, withDefaultSize(r, defaultListSize), kept)
}

func (s *Service) get(w http.ResponseWriter, r *http.Request) {
	ip, d, ok := s.find(w, r)
	if !ok {
		return
	}
	httpx.Single(w, 200, d, "/v1/dns/ptrs/"+ip)
}

func (s *Service) create(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Ptr string `json:"ptr"`
		IP  string `json:"ip"`
		TTL int64  `json:"ttl"`
	}
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	ip, ok := canonicalIP(b.IP)
	if !ok || isIPv4(ip) {
		httpx.ErrorMessages(w, 400, []string{"Please enter a valid IP v6 address"})
		return
	}
	if !validDomain(b.Ptr) {
		httpx.ErrorMessages(w, 400, []string{"Please enter a valid domain for PTR"})
		return
	}
	if b.TTL == 0 {
		b.TTL = defaultTTL
	}
	if b.TTL < 0 {
		httpx.ErrorMessages(w, 400, []string{"ttl must not be less than 0"})
		return
	}
	if !s.owned(ip) {
		httpx.Error(w, 400, "Bad Request Ipv6 "+strings.TrimSpace(b.IP)+" does not belong to any netAddress you own.")
		return
	}
	rec := store.Doc{
		"tenantId": s.d.Cfg.TenantID, "customerId": s.d.Cfg.CustomerID,
		"ip": ip, "ttl": b.TTL, "ptr": b.Ptr,
	}
	if err := s.d.Store.Put(Coll, ip, rec); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.Single(w, 201, rec, "/v1/dns/ptrs/"+ip)
}

func (s *Service) update(w http.ResponseWriter, r *http.Request) {
	ip, d, ok := s.find(w, r)
	if !ok {
		return
	}
	var b struct {
		Ptr string `json:"ptr"`
	}
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	if !validDomain(b.Ptr) {
		httpx.ErrorMessages(w, 400, []string{"Please enter a valid domain for PTR"})
		return
	}
	d["ptr"] = b.Ptr
	if err := s.d.Store.Put(Coll, ip, d); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.NoContent(w)
}

func (s *Service) delete(w http.ResponseWriter, r *http.Request) {
	ip, _, ok := s.find(w, r)
	if !ok {
		return
	}
	if isIPv4(ip) {
		httpx.ErrorMessages(w, 400, []string{"Please enter a valid IP v6 address"})
		return
	}
	if _, err := s.d.Store.Delete(Coll, ip); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.NoContent(w)
}

// find resolves the path's IP to its canonical form and stored record.
func (s *Service) find(w http.ResponseWriter, r *http.Request) (string, store.Doc, bool) {
	raw := r.PathValue("ipAddress")
	ip, ok := canonicalIP(raw)
	if !ok {
		httpx.Error(w, 404, "Entry PTR Record not found by ip address = "+raw)
		return "", nil, false
	}
	d, ok, err := s.d.Store.Get(Coll, ip)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return "", nil, false
	}
	if !ok {
		httpx.Error(w, 404, "Entry PTR Record not found by ip address = "+raw)
		return "", nil, false
	}
	return ip, d, true
}

// owned reports whether an IPv6 address belongs to an instance.
func (s *Service) owned(ip string) bool {
	docs, err := s.d.Store.List("instances")
	if err != nil {
		return false
	}
	for _, d := range docs {
		for _, raw := range instanceIPs(d) {
			if c, ok := canonicalIP(raw); ok && c == ip {
				return true
			}
		}
	}
	return false
}

// canonicalIP normalises IPv4 and IPv6. The real PTR API renders IPv6 as
// eight lower-case, unpadded groups (2a02:...:0:0:0:1), not with "::".
func canonicalIP(raw string) (string, bool) {
	ip := net.ParseIP(strings.TrimSpace(raw))
	if ip == nil {
		return "", false
	}
	if v4 := ip.To4(); v4 != nil {
		return v4.String(), true
	}
	b := ip.To16()
	if b == nil {
		return "", false
	}
	parts := make([]string, 8)
	for i := 0; i < 8; i++ {
		parts[i] = strconv.FormatUint(uint64(binary.BigEndian.Uint16(b[i*2:i*2+2])), 16)
	}
	return strings.Join(parts, ":"), true
}

func isIPv4(ip string) bool {
	p := net.ParseIP(ip)
	return p != nil && p.To4() != nil
}

var domainRe = regexp.MustCompile(`^(?i:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)+$`)

func validDomain(v string) bool {
	return len(v) <= 253 && domainRe.MatchString(v)
}

func withDefaultSize(r *http.Request, n int) *http.Request {
	if r.URL.Query().Get("size") != "" {
		return r
	}
	u := *r.URL
	q := u.Query()
	q.Set("size", strconv.Itoa(n))
	u.RawQuery = q.Encode()
	out := *r
	out.URL = &u
	return &out
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func contains(v any, sub string) bool {
	return strings.Contains(strings.ToLower(str(v)), strings.ToLower(sub))
}
