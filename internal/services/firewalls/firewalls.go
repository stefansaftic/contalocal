// Package firewalls implements /v1/firewalls: firewall CRUD, inbound rules,
// preset rules and instance assignment.
//
// Firewalls are enforced inside the assigned instances with iptables when the
// runtime driver supports it (see runtime.FirewallApplier).
package firewalls

import (
	"context"
	"crypto/rand"
	"fmt"
	"log"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/stefansaftic/contalocal/internal/catalog"
	"github.com/stefansaftic/contalocal/internal/httpx"
	"github.com/stefansaftic/contalocal/internal/runtime"
	"github.com/stefansaftic/contalocal/internal/server"
	"github.com/stefansaftic/contalocal/internal/store"
)

const (
	coll    = "firewalls"
	timeFmt = "2006-01-02T15:04:05.000Z"
)

type Service struct {
	d   server.Deps
	drv runtime.Driver
	mu  sync.Mutex // serialises read-modify-write
}

// New accepts an optional runtime driver so firewall changes reach the guests.
// Without one (tests, metadata-only runtime) the API still works.
func New(drivers ...runtime.Driver) *Service {
	var drv runtime.Driver
	if len(drivers) > 0 {
		drv = drivers[0]
	}
	return &Service{drv: drv}
}

func (*Service) Name() string { return "firewalls" }

func (s *Service) Register(r *server.Router, d server.Deps) {
	s.d = d
	r.Handle("GET", "/v1/firewalls", s.list)
	r.Handle("POST", "/v1/firewalls", s.create)
	r.Handle("GET", "/v1/firewalls/preset-rules", s.presets)
	r.Handle("GET", "/v1/firewalls/{firewallId}", s.get)
	r.Handle("PATCH", "/v1/firewalls/{firewallId}", s.patch)
	r.Handle("PUT", "/v1/firewalls/{firewallId}", s.put)
	r.Handle("DELETE", "/v1/firewalls/{firewallId}", s.delete)
	r.Handle("POST", "/v1/firewalls/{firewallId}/instances/{instanceId}", s.assign)
	r.Handle("DELETE", "/v1/firewalls/{firewallId}/instances/{instanceId}", s.unassign)
}

func str(v any) string { s, _ := v.(string); return s }

func newUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// ---- rules ----

type srcCidr struct {
	IPv4 []string `json:"ipv4"`
	IPv6 []string `json:"ipv6"`
}

type rule struct {
	Protocol    *string  `json:"protocol"`
	DestPorts   []string `json:"destPorts"`
	SrcCidr     *srcCidr `json:"srcCidr"`
	Action      *string  `json:"action"`
	Status      *string  `json:"status"`
	DisplayName *string  `json:"displayName"`
}

type rulesBody struct {
	Inbound *[]rule `json:"inbound"`
}

func validPort(p string) bool {
	lo, hi, isRange := strings.Cut(p, "-")
	a, err := strconv.Atoi(lo)
	if err != nil || a < 1 || a > 65535 {
		return false
	}
	if !isRange {
		return true
	}
	b, err := strconv.Atoi(hi)
	return err == nil && b >= a && b <= 65535
}

func validCIDRs(list []string, v6 bool) bool {
	for _, c := range list {
		if c == "AnyIPv4" && !v6 || c == "AnyIPv6" && v6 {
			continue
		}
		ip, _, err := net.ParseCIDR(c)
		if err != nil || (ip.To4() == nil) != v6 {
			return false
		}
	}
	return true
}

// convert validates request rules and renders them as stored response rules.
func convert(rs []rule) ([]any, string) {
	if len(rs) > 100 {
		return nil, "at most 100 inbound rules are allowed"
	}
	out := make([]any, 0, len(rs))
	for i, r := range rs {
		at := fmt.Sprintf("rules.inbound[%d]: ", i)
		if r.Protocol == nil || r.SrcCidr == nil || r.Action == nil || r.Status == nil || r.DestPorts == nil {
			return nil, at + "protocol, destPorts, srcCidr, action and status are required"
		}
		switch *r.Protocol {
		case "tcp", "udp", "icmp", "any", "":
		default:
			return nil, at + "protocol must be one of: tcp, udp, icmp or empty"
		}
		if *r.Action != "accept" && *r.Action != "drop" {
			return nil, at + "action must be one of: accept, drop"
		}
		if *r.Status != "active" && *r.Status != "inactive" {
			return nil, at + "status must be one of: active, inactive"
		}
		if len(r.DestPorts) > 15 {
			return nil, at + "destPorts must contain at most 15 entries"
		}
		if *r.Protocol == "icmp" && len(r.DestPorts) > 0 {
			return nil, at + "destPorts is not available for protocol icmp"
		}
		for _, p := range r.DestPorts {
			if !validPort(p) {
				return nil, at + fmt.Sprintf("invalid port or port range %q", p)
			}
		}
		if len(r.SrcCidr.IPv4) == 0 && len(r.SrcCidr.IPv6) == 0 {
			return nil, at + `Bad Request at least one ipv4 or ipv6 should be specified : {"ipv4":[],"ipv6":[]}`
		}
		if !validCIDRs(r.SrcCidr.IPv4, false) || !validCIDRs(r.SrcCidr.IPv6, true) {
			return nil, at + "srcCidr contains an invalid IPv4/IPv6 CIDR"
		}
		var dn any
		if r.DisplayName != nil {
			dn = *r.DisplayName
		}
		out = append(out, map[string]any{
			"protocol": *r.Protocol, "destPorts": strs(r.DestPorts),
			"srcCidr": map[string]any{"ipv4": strs(r.SrcCidr.IPv4), "ipv6": strs(r.SrcCidr.IPv6)},
			"action":  *r.Action, "status": *r.Status, "displayName": dn,
		})
	}
	// The real API always appends this rule, even when the caller supplies
	// rules of its own.
	out = append(out, defaultBlockRule())
	return out, ""
}

func defaultBlockRule() map[string]any {
	return map[string]any{
		"protocol": "", "destPorts": []any{},
		"srcCidr": map[string]any{"ipv4": []any{}, "ipv6": []any{}},
		"action":  "drop", "status": "active", "displayName": "Block all traffic",
	}
}

func defaultRules() []any { return []any{defaultBlockRule()} }

func strs(in []string) []any {
	out := make([]any, len(in))
	for i, v := range in {
		out[i] = v
	}
	return out
}

// ---- documents ----

func members(d store.Doc) []int64 {
	var out []int64
	arr, _ := d["_members"].([]any)
	for _, v := range arr {
		if f, ok := v.(float64); ok {
			out = append(out, int64(f))
		}
	}
	return out
}

func setMembers(d store.Doc, ids []int64) {
	arr := make([]any, len(ids))
	for i, v := range ids {
		arr[i] = v
	}
	d["_members"] = arr
}

// anyStrings converts a stored JSON array to []string.
func anyStrings(v any) []string {
	arr, _ := v.([]any)
	out := make([]string, 0, len(arr))
	for _, e := range arr {
		if s, ok := e.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// storedRules flattens a firewall's inbound rules, skipping inactive ones.
func storedRules(d store.Doc) []runtime.FirewallRule {
	rules, _ := d["rules"].(map[string]any)
	in, _ := rules["inbound"].([]any)
	var out []runtime.FirewallRule
	for _, v := range in {
		m, ok := v.(map[string]any)
		if !ok || str(m["status"]) == "inactive" {
			continue
		}
		r := runtime.FirewallRule{
			Protocol: str(m["protocol"]),
			Action:   str(m["action"]),
			// The terminal block-all rule stores empty CIDR lists: it applies
			// to every protocol and both families.
			DestPorts: anyStrings(m["destPorts"]),
		}
		if sc, ok := m["srcCidr"].(map[string]any); ok {
			r.SrcIPv4, r.SrcIPv6 = anyStrings(sc["ipv4"]), anyStrings(sc["ipv6"])
		}
		out = append(out, r)
	}
	return out
}

// RulesFor returns the effective inbound rules of every active firewall the
// instance belongs to, oldest firewall first.
func RulesFor(st store.Store, instanceID int64) []runtime.FirewallRule {
	docs, err := st.List(coll)
	if err != nil {
		return nil
	}
	sort.SliceStable(docs, func(i, j int) bool {
		return str(docs[i]["createdDate"]) < str(docs[j]["createdDate"])
	})
	var out []runtime.FirewallRule
	active := false
	for _, d := range docs {
		if str(d["status"]) != "active" {
			continue
		}
		member := false
		for _, m := range members(d) {
			if m == instanceID {
				member = true
				break
			}
		}
		if !member {
			continue
		}
		active = true
		for _, r := range storedRules(d) {
			if isBlockAll(r) {
				continue
			}
			out = append(out, r)
		}
	}
	if active {
		// Multiple firewalls combine additively: every allow from every active
		// firewall applies, with one terminal block-all at the end.
		out = append(out, runtime.FirewallRule{Protocol: "", Action: "drop"})
	}
	return out
}

// isBlockAll reports whether r is a firewall's terminal block-all rule.
func isBlockAll(r runtime.FirewallRule) bool {
	return r.Action == "drop" && r.Protocol == "" && len(r.DestPorts) == 0
}

// apply pushes the current rules of the instance's firewalls to the guest.
func (s *Service) apply(ctx context.Context, ids ...int64) {
	ap, ok := s.drv.(runtime.FirewallApplier)
	if !ok {
		return
	}
	for _, id := range ids {
		if err := ap.ApplyFirewall(ctx, id, RulesFor(s.d.Store, id)); err != nil {
			log.Printf("firewalls: applying rules to instance %d: %v", id, err)
		}
	}
}

// Start reapplies every active firewall once the services are registered. In
// host mode this restores nftables tables after an emulator/engine restart;
// in guest mode it keeps the in-guest script current. It is a no-op when no
// firewall is assigned.
func (s *Service) Start(ctx context.Context) error {
	docs, err := s.d.Store.List(coll)
	if err != nil {
		return err
	}
	seen := map[int64]bool{}
	var ids []int64
	for _, d := range docs {
		if str(d["status"]) != "active" {
			continue
		}
		for _, id := range members(d) {
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	s.apply(ctx, ids...)
	return nil
}

func key(id int64) string { return strconv.FormatInt(id, 10) }

// view renders a firewall, expanding members; instances that no longer exist are skipped.
func (s *Service) view(d store.Doc) map[string]any {
	out := httpx.Public(d)
	inst, status := []any{}, []any{}
	for _, id := range members(d) {
		in, ok, _ := s.d.Store.Get(catalog.CollInstances, key(id))
		if !ok {
			continue
		}
		region := str(in["region"])
		inst = append(inst, map[string]any{
			"instanceId": in["instanceId"], "displayName": in["displayName"], "name": in["name"],
			"productId": in["productId"], "ipConfig": in["ipConfig"],
			"regionSlug": region, "regionName": in["regionName"],
			"dataCenterSlug": region + "1", "dataCenterName": in["dataCenter"],
		})
		status = append(status, map[string]any{"instanceId": in["instanceId"], "status": "ok", "errorMessage": nil})
	}
	out["instances"], out["instanceStatus"] = inst, status
	return out
}

func (s *Service) find(w http.ResponseWriter, r *http.Request) (string, store.Doc, bool) {
	id := r.PathValue("firewallId")
	d, ok, err := s.d.Store.Get(coll, id)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return "", nil, false
	}
	if !ok {
		httpx.Error(w, 404, "Entry Firewall not found by firewallId = "+id)
		return "", nil, false
	}
	return id, d, true
}

func (s *Service) save(w http.ResponseWriter, id string, d store.Doc) bool {
	d["updatedDate"] = s.d.Now().UTC().Format(timeFmt)
	if err := s.d.Store.Put(coll, id, d); err != nil {
		httpx.Error(w, 500, err.Error())
		return false
	}
	return true
}

func self(id string) string { return "/v1/firewalls/" + id }

// ---- handlers ----

func (s *Service) list(w http.ResponseWriter, r *http.Request) {
	docs, err := s.d.Store.List(coll)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	q := r.URL.Query()
	want := map[int64]bool{}
	for _, p := range strings.Split(q.Get("instanceIds"), ",") {
		if n, err := strconv.ParseInt(strings.TrimSpace(p), 10, 64); err == nil {
			want[n] = true
		}
	}
	var out []map[string]any
	for _, d := range docs {
		if v := q.Get("name"); v != "" && !strings.Contains(strings.ToLower(str(d["name"])), strings.ToLower(v)) {
			continue
		}
		if len(want) > 0 {
			hit := false
			for _, m := range members(d) {
				hit = hit || want[m]
			}
			if !hit {
				continue
			}
		}
		out = append(out, s.view(d))
	}
	httpx.List(w, r, out)
}

type createBody struct {
	Name        *string    `json:"name"`
	Description *string    `json:"description"`
	Status      *string    `json:"status"`
	Rules       *rulesBody `json:"rules"`
}

// nameTaken reports whether another firewall already uses name. Firewall
// names are unique and case-sensitive, like the live API.
func (s *Service) nameTaken(name, except string) bool {
	docs, _ := s.d.Store.List(coll)
	for _, d := range docs {
		if str(d["name"]) != name || str(d["firewallId"]) == except {
			continue
		}
		return true
	}
	return false
}

func checkMeta(name, desc, status *string, creating bool) string {
	if creating && (name == nil || *name == "") {
		return "name should not be empty"
	}
	if name != nil && (len(*name) < 1 || len(*name) > 255) {
		return "name must be between 1 and 255 characters"
	}
	if desc != nil && len(*desc) > 255 {
		return "description must be at most 255 characters"
	}
	if creating && status == nil {
		return "status should not be empty"
	}
	if status != nil && *status != "active" && *status != "inactive" {
		return "status must be one of: active, inactive"
	}
	return ""
}

func (s *Service) create(w http.ResponseWriter, r *http.Request) {
	var b createBody
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	if m := checkMeta(b.Name, b.Description, b.Status, true); m != "" {
		httpx.Error(w, 400, m)
		return
	}
	if s.nameTaken(*b.Name, "") {
		httpx.Error(w, 409, "Entry Firewall is not unique by name = "+*b.Name)
		return
	}
	rules := defaultRules()
	if b.Rules != nil && b.Rules.Inbound != nil {
		var msg string
		if rules, msg = convert(*b.Rules.Inbound); msg != "" {
			httpx.Error(w, 400, msg)
			return
		}
	}
	desc := ""
	if b.Description != nil {
		desc = *b.Description
	}
	now := s.d.Now().UTC().Format(timeFmt)
	id := newUUID()
	doc := store.Doc{
		"tenantId": s.d.Cfg.TenantID, "customerId": s.d.Cfg.CustomerID, "firewallId": id,
		"name": *b.Name, "description": desc, "status": *b.Status,
		"rules": map[string]any{"inbound": rules}, "createdDate": now, "updatedDate": now,
	}
	setMembers(doc, nil)
	if err := s.d.Store.Put(coll, id, doc); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.Single(w, 201, s.view(doc), self(id))
}

func (s *Service) get(w http.ResponseWriter, r *http.Request) {
	id, d, ok := s.find(w, r)
	if !ok {
		return
	}
	httpx.Single(w, 200, s.view(d), self(id))
}

func (s *Service) patch(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, d, ok := s.find(w, r)
	if !ok {
		return
	}
	var b createBody
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	if m := checkMeta(b.Name, b.Description, b.Status, false); m != "" {
		httpx.Error(w, 400, m)
		return
	}
	if b.Name != nil && s.nameTaken(*b.Name, id) {
		httpx.Error(w, 409, "Entry Firewall is not unique by name = "+*b.Name)
		return
	}
	if b.Name != nil {
		d["name"] = *b.Name
	}
	if b.Description != nil {
		d["description"] = *b.Description
	}
	if b.Status != nil {
		d["status"] = *b.Status
	}
	if !s.save(w, id, d) {
		return
	}
	if b.Status != nil {
		s.apply(r.Context(), members(d)...)
	}
	httpx.Single(w, 200, s.view(d), self(id))
}

// put replaces the rule set.
func (s *Service) put(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, d, ok := s.find(w, r)
	if !ok {
		return
	}
	var b struct {
		Rules *rulesBody `json:"rules"`
	}
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	if b.Rules == nil || b.Rules.Inbound == nil {
		httpx.Error(w, 400, "rules.inbound should not be empty")
		return
	}
	rules, msg := convert(*b.Rules.Inbound)
	if msg != "" {
		httpx.Error(w, 400, msg)
		return
	}
	d["rules"] = map[string]any{"inbound": rules}
	if !s.save(w, id, d) {
		return
	}
	s.apply(r.Context(), members(d)...)
	httpx.Single(w, 200, s.view(d), self(id))
}

func (s *Service) delete(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, d, ok := s.find(w, r)
	if !ok {
		return
	}
	if len(members(d)) > 0 {
		httpx.Error(w, 409, "Firewall has already assigned instances and can not be deleted, please unassign them first")
		return
	}
	if _, err := s.d.Store.Delete(coll, id); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.NoContent(w)
}

func links(fid string, iid int64) map[string]string {
	return map[string]string{
		"self":     fmt.Sprintf("/v1/firewalls/%s/instances/%d", fid, iid),
		"firewall": self(fid),
		"instance": fmt.Sprintf("/v1/compute/instances/%d", iid),
	}
}

func (s *Service) assign(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fid, d, ok := s.find(w, r)
	if !ok {
		return
	}
	iid, err := strconv.ParseInt(r.PathValue("instanceId"), 10, 64)
	if err != nil {
		httpx.Error(w, 404, "Instance not found")
		return
	}
	if _, found, _ := s.d.Store.Get(catalog.CollInstances, key(iid)); !found {
		httpx.Error(w, 404, "Instance not found")
		return
	}
	// An instance may belong to several firewalls; their rules combine.
	ms := members(d)
	for _, m := range ms {
		if m == iid {
			httpx.Error(w, 409, "instance is already assigned to this firewall")
			return
		}
	}
	setMembers(d, append(ms, iid))
	if !s.save(w, fid, d) {
		return
	}
	s.apply(r.Context(), iid)
	httpx.JSON(w, 201, map[string]any{"_links": links(fid, iid)})
}

func (s *Service) unassign(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fid, d, ok := s.find(w, r)
	if !ok {
		return
	}
	iid, err := strconv.ParseInt(r.PathValue("instanceId"), 10, 64)
	if err != nil {
		httpx.Error(w, 404, "Instance not found")
		return
	}
	kept, found := []int64{}, false
	for _, m := range members(d) {
		if m == iid {
			found = true
		} else {
			kept = append(kept, m)
		}
	}
	if !found {
		httpx.Error(w, 404, "instance is not assigned to this firewall")
		return
	}
	setMembers(d, kept)
	if !s.save(w, fid, d) {
		return
	}
	s.apply(r.Context(), iid)
	httpx.JSON(w, 200, map[string]any{"_links": links(fid, iid)})
}

// presets is the real GET /v1/firewalls/preset-rules list.
var presets = []struct {
	name, proto string
	ports       []string
}{
	{"DNS TCP", "tcp", []string{"53"}},
	{"DNS UDP", "udp", []string{"53"}},
	{"FTP", "tcp", []string{"21"}},
	{"HTTP", "tcp", []string{"80"}},
	{"HTTPS", "tcp", []string{"443"}},
	{"IMAP", "tcp", []string{"143"}},
	{"IMAPS", "tcp", []string{"993"}},
	{"LDAP", "tcp", []string{"389"}},
	{"MSSQL", "tcp", []string{"1433"}},
	{"Mail", "tcp", []string{"25", "465", "587"}},
	{"MySQL", "tcp", []string{"3306"}},
	{"NTP", "udp", []string{"123"}},
	{"OpenVPN", "tcp", []string{"1194"}},
	{"POP3", "tcp", []string{"110"}},
	{"POP3S", "tcp", []string{"995"}},
	{"Ping", "icmp", nil},
	{"PostgreSQL", "tcp", []string{"5432"}},
	{"RDP", "tcp", []string{"3389"}},
	{"Rsync", "tcp", []string{"873"}},
	{"SMB TCP", "tcp", []string{"135", "139", "445"}},
	{"SMB UDP", "udp", []string{"135", "445", "137-139", "1024-65535"}},
	{"SMTP", "tcp", []string{"25"}},
	{"SMTPS", "tcp", []string{"465"}},
	{"SNMP", "udp", []string{"161", "162"}},
	{"SSH", "tcp", []string{"22"}},
	{"Squid", "tcp", []string{"3128"}},
	{"Submission", "tcp", []string{"587"}},
	{"Syslog TCP", "tcp", []string{"514"}},
	{"Syslog UDP", "udp", []string{"514"}},
	{"TFTP UDP", "udp", []string{"69"}},
	{"VNC", "tcp", []string{"5900-5999"}},
	{"Web", "tcp", []string{"80", "443"}},
	{"Webcache", "tcp", []string{"8080"}},
	{"Webmin", "tcp", []string{"10000"}},
}

func (s *Service) presets(w http.ResponseWriter, r *http.Request) {
	q := strings.ToLower(r.URL.Query().Get("name"))
	out := []map[string]any{}
	for _, p := range presets {
		if q != "" && !strings.Contains(strings.ToLower(p.name), q) {
			continue
		}
		rule := map[string]any{
			"action": "accept", "status": "active", "protocol": p.proto,
			"srcCidr": map[string]any{"ipv4": []any{}, "ipv6": []any{}},
		}
		if len(p.ports) > 0 {
			rule["destPorts"] = strs(p.ports)
		}
		out = append(out, map[string]any{"name": p.name, "macro": map[string]any{"inbound": []any{rule}}})
	}
	httpx.List(w, r, out)
}
