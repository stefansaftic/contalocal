// Package networks implements /v1/private-networks and instance assignment.
package networks

import (
	"context"
	"encoding/binary"
	"fmt"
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
	timeFmt  = "2006-01-02T15:04:05.000Z"
	idOffset = 10000
	hostsPer = 1022 // usable addresses in a /22
)

var regions = catalog.Regions

type Service struct {
	d   server.Deps
	drv runtime.Driver
	mu  sync.Mutex // serialises read-modify-write on network membership
}

func New(drv runtime.Driver) *Service { return &Service{drv: drv} }

func (*Service) Name() string { return "private-networks" }

func (s *Service) Register(r *server.Router, d server.Deps) {
	s.d = d
	r.Handle("GET", "/v1/private-networks", s.list)
	r.Handle("POST", "/v1/private-networks", s.create)
	r.Handle("GET", "/v1/private-networks/{privateNetworkId}", s.get)
	r.Handle("PATCH", "/v1/private-networks/{privateNetworkId}", s.patch)
	r.Handle("DELETE", "/v1/private-networks/{privateNetworkId}", s.delete)
	r.Handle("POST", "/v1/private-networks/{privateNetworkId}/instances/{instanceId}", s.assign)
	r.Handle("DELETE", "/v1/private-networks/{privateNetworkId}/instances/{instanceId}", s.unassign)
}

func key(id int64) string { return strconv.FormatInt(id, 10) }
func str(v any) string    { s, _ := v.(string); return s }

// defaultPrivatePool mirrors Contabo's private range. Set
// CONTA_LOCAL_PRIVATE_POOL=198.19.0.0/16 (the RFC 2544 range) when the local
// Docker, Tailscale or VPN networks already use 10.x.
const defaultPrivatePool = "10.0.0.0/8"

// cidr gives each network its own /22 inside pool, e.g. 10.0.0.0/22,
// 10.0.4.0/22. 16384 networks fit in the default pool.
func cidr(n int64, poolCIDR string) string {
	if poolCIDR == "" {
		poolCIDR = defaultPrivatePool
	}
	ip, pool, err := net.ParseCIDR(poolCIDR)
	if err != nil || ip.To4() == nil {
		return cidr(n, defaultPrivatePool)
	}
	ones, bits := pool.Mask.Size()
	if bits != 32 || ones > 22 {
		return cidr(n, defaultPrivatePool)
	}
	blocks := int64(1) << (32 - ones - 10) // /22 blocks that fit
	if blocks < 1 {
		blocks = 1
	}
	idx := (n - 1) % blocks
	if idx < 0 {
		idx += blocks
	}
	v := binary.BigEndian.Uint32(pool.IP.To4()) + uint32(idx)*1024
	out := make(net.IP, 4)
	binary.BigEndian.PutUint32(out, v)
	return out.String() + "/22"
}

// gateway is the address Contabo reports in privateIpConfig. It is the network
// address, not a configured gateway: the private network is a pure Layer 2
// link and the guest has only a subnet route.
func gateway(c string) string {
	_, n, err := net.ParseCIDR(c)
	if err != nil || n.IP.To4() == nil {
		return ""
	}
	return n.IP.String()
}

func prefix(c string) int {
	_, n, err := net.ParseCIDR(c)
	if err != nil {
		return 0
	}
	ones, _ := n.Mask.Size()
	return ones
}

// memberIPs returns the private address stored per instance id.
func memberIPs(d store.Doc) map[int64]string {
	out := map[int64]string{}
	m, _ := d["_memberIps"].(map[string]any)
	for k, v := range m {
		id, err := strconv.ParseInt(k, 10, 64)
		if s, ok := v.(string); ok && err == nil && s != "" {
			out[id] = s
		}
	}
	return out
}

func setMemberIPs(d store.Doc, ips map[int64]string) {
	m := map[string]any{}
	for id, ip := range ips {
		m[strconv.FormatInt(id, 10)] = ip
	}
	d["_memberIps"] = m
}

// memberStatuses stores each member's private-network lifecycle state:
// reinstall, restart or ok. Older documents without the map are treated as ok.
func memberStatuses(d store.Doc) map[int64]string {
	out := map[int64]string{}
	m, _ := d["_memberStatus"].(map[string]any)
	for k, v := range m {
		id, err := strconv.ParseInt(k, 10, 64)
		if s, ok := v.(string); ok && err == nil && s != "" {
			out[id] = s
		}
	}
	return out
}

func setMemberStatuses(d store.Doc, statuses map[int64]string) {
	m := map[string]any{}
	for id, status := range statuses {
		m[strconv.FormatInt(id, 10)] = status
	}
	d["_memberStatus"] = m
}

func memberStatus(d store.Doc, instanceID int64) string {
	if s := memberStatuses(d)[instanceID]; s != "" {
		return s
	}
	return "ok"
}

// hasAddOn reports whether the instance owns the numeric add-on id.
func hasAddOn(in store.Doc, addOnID int64) bool {
	arr, _ := in["addOns"].([]any)
	for _, v := range arr {
		m, ok := v.(map[string]any)
		if !ok {
			continue
		}
		switch n := m["id"].(type) {
		case float64:
			if int64(n) == addOnID {
				return true
			}
		case int64:
			if n == addOnID {
				return true
			}
		}
	}
	return false
}

func networkRef(d store.Doc) runtime.NetworkRef {
	var id int64
	switch n := d["privateNetworkId"].(type) {
	case float64:
		id = int64(n)
	case int64:
		id = n
	case string:
		id, _ = strconv.ParseInt(n, 10, 64)
	}
	return runtime.NetworkRef{ID: id, CIDR: str(d["cidr"])}
}

// nextIP returns the lowest free address in cidr. The live private network is
// a pure L2 link, so the first instance gets the first usable address (.1),
// not a reserved gateway.
func nextIP(c string, used map[int64]string) string {
	_, n, err := net.ParseCIDR(c)
	if err != nil || n.IP.To4() == nil {
		return ""
	}
	taken := map[string]bool{}
	for _, ip := range used {
		taken[ip] = true
	}
	base := binary.BigEndian.Uint32(n.IP.To4())
	for i := uint32(1); ; i++ {
		ip := make(net.IP, 4)
		binary.BigEndian.PutUint32(ip, base+i)
		if !n.Contains(ip) {
			return ""
		}
		if !taken[ip.String()] {
			return ip.String()
		}
	}
}

// memberIPConfig expands the compact public ipConfig used by the instance
// endpoint into the form the real API returns for private-network members,
// which also carries the IPv4 netmask, network and broadcast addresses.
func memberIPConfig(in store.Doc) map[string]any {
	cfg, _ := in["ipConfig"].(map[string]any)
	out := map[string]any{}
	for k, v := range cfg {
		out[k] = v
	}
	v4, _ := cfg["v4"].(map[string]any)
	ip, _ := v4["ip"].(string)
	cidr, _ := v4["netmaskCidr"].(float64)
	addr := net.ParseIP(ip).To4()
	if addr == nil || cidr <= 0 || cidr > 32 {
		return out
	}
	mask := net.CIDRMask(int(cidr), 32)
	network := addr.Mask(mask)
	broadcast := make(net.IP, net.IPv4len)
	for i := range broadcast {
		broadcast[i] = network[i] | ^mask[i]
	}
	wide := map[string]any{}
	for k, v := range v4 {
		wide[k] = v
	}
	wide["netmask"] = net.IP(mask).String()
	wide["network"] = network.String()
	wide["broadcast"] = broadcast.String()
	out["v4"] = wide
	return out
}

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

// view renders the API representation, expanding member ids into instance details.
func (s *Service) view(d store.Doc) map[string]any {
	out := httpx.Public(d)
	inst := []any{}
	for _, id := range members(d) {
		in, ok, _ := s.d.Store.Get(catalog.CollInstances, key(id))
		if !ok {
			continue
		}
		entry := map[string]any{
			"instanceId": in["instanceId"], "displayName": in["displayName"], "name": in["name"],
			"status": publicMemberStatus(memberStatus(d, id)), "productId": in["productId"],
			"ipConfig": memberIPConfig(in),
		}
		if ips := s.allMemberIPs(id); len(ips) > 0 {
			// The live API returns every private IP the instance owns, across
			// all its networks, not just the address in this network.
			entry["privateIpConfig"] = map[string]any{"v4": ips}
		}
		inst = append(inst, entry)
	}
	out["instances"] = inst
	out["availableIps"] = hostsPer - len(inst)
	return out
}

// publicMemberStatus hides the internal "restart" state: the live API reports
// ok as soon as a membership is created, even though the guest NIC only
// appears after the next restart.
func publicMemberStatus(s string) string {
	if s == "restart" {
		return "ok"
	}
	return s
}

// allMemberIPs returns every private address the instance owns, ordered by
// network so the list follows the NIC order (eth1, eth2, ...).
func (s *Service) allMemberIPs(instanceID int64) []any {
	docs, err := s.d.Store.List(catalog.CollNetworks)
	if err != nil {
		return nil
	}
	sort.SliceStable(docs, func(i, j int) bool {
		a, _ := docs[i]["privateNetworkId"].(float64)
		b, _ := docs[j]["privateNetworkId"].(float64)
		return a < b
	})
	var out []any
	for _, nd := range docs {
		found := false
		for _, m := range members(nd) {
			if m == instanceID {
				found = true
				break
			}
		}
		if !found {
			continue
		}
		ip := memberIPs(nd)[instanceID]
		if ip == "" {
			continue
		}
		out = append(out, map[string]any{
			"ip": ip, "netmaskCidr": prefix(str(nd["cidr"])), "gateway": gateway(str(nd["cidr"])),
		})
	}
	return out
}

func (s *Service) find(w http.ResponseWriter, r *http.Request) (int64, store.Doc, bool) {
	raw := r.PathValue("privateNetworkId")
	notFound := "Entry Private Network not found by privateNetworkId = " + raw
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		httpx.Error(w, 404, notFound)
		return 0, nil, false
	}
	d, ok, err := s.d.Store.Get(catalog.CollNetworks, key(id))
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return 0, nil, false
	}
	if !ok {
		httpx.Error(w, 404, notFound)
		return 0, nil, false
	}
	return id, d, true
}

func instancePublicIP(in store.Doc) string {
	cfg, _ := in["ipConfig"].(map[string]any)
	v4, _ := cfg["v4"].(map[string]any)
	return str(v4["ip"])
}

func (s *Service) ref(d store.Doc) runtime.NetworkRef {
	return runtime.NetworkRef{ID: int64(d["privateNetworkId"].(float64)), CIDR: str(d["cidr"])}
}

func (s *Service) list(w http.ResponseWriter, r *http.Request) {
	docs, err := s.d.Store.List(catalog.CollNetworks)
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
		if v := q.Get("region"); v != "" && d["region"] != v {
			continue
		}
		if v := q.Get("dataCenter"); v != "" && d["dataCenter"] != v {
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

type body struct {
	Region      *string `json:"region"`
	Name        *string `json:"name"`
	Description *string `json:"description"`
}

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
	if b.Description != nil && len(*b.Description) > 255 {
		out = append(out, "description must be shorter than or equal to 255 characters")
	}
	return out
}

// nameTaken reports whether another network already uses name. Network names
// are unique and case-sensitive, like the live API.
func (s *Service) nameTaken(name string, except int64) bool {
	docs, _ := s.d.Store.List(catalog.CollNetworks)
	for _, d := range docs {
		if str(d["name"]) != name {
			continue
		}
		if id, ok := d["privateNetworkId"].(float64); ok && int64(id) == except {
			continue
		}
		return true
	}
	return false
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
	region := "EU"
	if b.Region != nil {
		region = *b.Region
	}
	reg, ok := regions[region]
	if !ok {
		httpx.Error(w, 404, "No datacenter found by region = '"+region+"'")
		return
	}
	if s.nameTaken(*b.Name, 0) {
		httpx.Error(w, 409, "Entry Private Network is not unique by name = "+*b.Name)
		return
	}
	n, err := s.d.Store.NextID(catalog.CollNetworks)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	id := idOffset + n
	desc := ""
	if b.Description != nil {
		desc = *b.Description
	}
	doc := store.Doc{
		"tenantId": s.d.Cfg.TenantID, "customerId": s.d.Cfg.CustomerID,
		"privateNetworkId": id, "dataCenter": reg[1], "region": region, "regionName": reg[0],
		"name": *b.Name, "description": desc, "cidr": cidr(n, s.d.Cfg.PrivatePool), "availableIps": hostsPer,
		"createdDate": s.d.Now().UTC().Format(timeFmt), "instances": []any{},
	}
	if err := s.drv.CreateNetwork(r.Context(), runtime.NetworkRef{ID: id, CIDR: str(doc["cidr"])}); err != nil {
		httpx.Error(w, 500, "runtime network creation failed: "+err.Error())
		return
	}
	setMembers(doc, nil)
	if err := s.d.Store.Put(catalog.CollNetworks, key(id), doc); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.Single(w, 201, s.view(doc), "/v1/private-networks/"+key(id))
}

func (s *Service) get(w http.ResponseWriter, r *http.Request) {
	id, d, ok := s.find(w, r)
	if !ok {
		return
	}
	httpx.Single(w, 200, s.view(d), "/v1/private-networks/"+key(id))
}

func (s *Service) patch(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, d, ok := s.find(w, r)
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
		httpx.Error(w, 409, "Entry Private Network is not unique by name = "+*b.Name)
		return
	}
	if b.Name != nil {
		d["name"] = *b.Name
	}
	if b.Description != nil {
		d["description"] = *b.Description
	}
	if err := s.d.Store.Put(catalog.CollNetworks, key(id), d); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.Single(w, 200, s.view(d), "/v1/private-networks/"+key(id))
}

// delete unassigns every instance, then removes the network.
func (s *Service) delete(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, d, ok := s.find(w, r)
	if !ok {
		return
	}
	if len(members(d)) > 0 {
		httpx.Error(w, 409, "Private Network has already assigned instances and can not be deleted, please unassign them first")
		return
	}
	if err := s.drv.DeleteNetwork(r.Context(), id); err != nil {
		httpx.Error(w, 500, "runtime network removal failed: "+err.Error())
		return
	}
	if _, err := s.d.Store.Delete(catalog.CollNetworks, key(id)); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.NoContent(w)
}

func (s *Service) instance(w http.ResponseWriter, r *http.Request) (int64, store.Doc, bool) {
	raw := r.PathValue("instanceId")
	iid, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		httpx.Error(w, 404, "Entry Instance not found by instanceId = "+raw)
		return 0, nil, false
	}
	in, ok, _ := s.d.Store.Get(catalog.CollInstances, key(iid))
	if !ok {
		httpx.Error(w, 404, "Entry Instance not found by instanceId = "+raw)
		return 0, nil, false
	}
	return iid, in, true
}

func assignLinks(pid, iid int64) map[string]string {
	return map[string]string{
		"self":                fmt.Sprintf("/v1/private-networks/%d/instances/%d", pid, iid),
		"virtualPrivateCloud": fmt.Sprintf("/v1/private-networks/%d", pid),
		"instance":            fmt.Sprintf("/v1/compute/instances/%d", iid),
	}
}

func (s *Service) assign(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	pid, n, ok := s.find(w, r)
	if !ok {
		return
	}
	iid, in, ok := s.instance(w, r)
	if !ok {
		return
	}
	if in["region"] != n["region"] {
		httpx.Error(w, 409, fmt.Sprintf("Instance %s (%s) is not in the same region as the private network %s (%d). Please contact support to resolve this issue.",
			str(in["name"]), instancePublicIP(in), str(n["name"]), pid))
		return
	}
	switch str(in["status"]) {
	case "running", "stopped", "rescue":
	default:
		httpx.Error(w, 409, fmt.Sprintf("instance is %q; it must be running or stopped to join a private network", str(in["status"])))
		return
	}
	if s.d.Cfg.StrictAddOns && !hasAddOn(in, catalog.AddOnIDs["privateNetworking"]) {
		httpx.Error(w, 402, "Private Networking add-on is required for this instance")
		return
	}
	ms := members(n)
	for _, m := range ms {
		if m == iid {
			httpx.Error(w, 409, "instance is already assigned to this private network")
			return
		}
	}
	ips := memberIPs(n)
	ip := nextIP(str(n["cidr"]), ips)
	if ip == "" {
		httpx.Error(w, 500, "no free IP address in the private network")
		return
	}
	// In contabo mode the first private network requires a reinstall; additional
	// networks require a restart. The address is reserved now, but the interface
	// is only attached when the instance is reinstalled/restarted. In live mode
	// the interface is attached immediately (used by one-shot labs).
	status := "ok"
	if s.d.Cfg.PrivateLifecycle != "live" {
		status = "reinstall"
		all, _ := s.d.Store.List(catalog.CollNetworks)
		for _, other := range all {
			if networkRef(other).ID == pid {
				continue
			}
			for _, m := range members(other) {
				if m == iid {
					status = "restart"
					break
				}
			}
		}
	}
	if status == "ok" {
		if err := s.drv.AttachNetwork(r.Context(), iid, runtime.NetworkRef{ID: pid, CIDR: str(n["cidr"]), IP: ip}); err != nil {
			httpx.Error(w, 500, "runtime attach failed: "+err.Error())
			return
		}
	}
	setMembers(n, append(ms, iid))
	ips[iid] = ip
	setMemberIPs(n, ips)
	statuses := memberStatuses(n)
	statuses[iid] = status
	setMemberStatuses(n, statuses)
	if err := s.d.Store.Put(catalog.CollNetworks, key(pid), n); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.JSON(w, 201, map[string]any{"_links": assignLinks(pid, iid)})
}

// unassign answers 201 (not 204): that is what the published spec documents.
func (s *Service) unassign(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	pid, n, ok := s.find(w, r)
	if !ok {
		return
	}
	iid, err := strconv.ParseInt(r.PathValue("instanceId"), 10, 64)
	if err != nil {
		httpx.Error(w, 404, "Entry Instance not found by instanceId = "+r.PathValue("instanceId"))
		return
	}
	ms, kept, found := members(n), []int64{}, false
	for _, m := range ms {
		if m == iid {
			found = true
		} else {
			kept = append(kept, m)
		}
	}
	if !found {
		httpx.Error(w, 404, fmt.Sprintf("Entry instance %d is not assigned to private network %d", iid, pid))
		return
	}
	if memberStatus(n, iid) == "ok" {
		if err := s.drv.DetachNetwork(r.Context(), iid, s.ref(n)); err != nil {
			httpx.Error(w, 500, "runtime detach failed: "+err.Error())
			return
		}
	}
	setMembers(n, kept)
	ips := memberIPs(n)
	delete(ips, iid)
	setMemberIPs(n, ips)
	statuses := memberStatuses(n)
	delete(statuses, iid)
	setMemberStatuses(n, statuses)
	if err := s.d.Store.Put(catalog.CollNetworks, key(pid), n); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.JSON(w, 201, map[string]any{"_links": assignLinks(pid, iid)})
}

// ApplyPending activates private-network memberships that were waiting for a
// restart or reinstall. action is "restart" or "reinstall": a restart activates
// memberships added after the first network, while a reinstall also activates
// the first-network membership (which Contabo requires a reinstall for).
func ApplyPending(ctx context.Context, st store.Store, drv runtime.Driver, instanceID int64, action string) error {
	docs, err := st.List(catalog.CollNetworks)
	if err != nil {
		return err
	}
	for _, d := range docs {
		member := false
		for _, id := range members(d) {
			if id == instanceID {
				member = true
				break
			}
		}
		if !member {
			continue
		}
		status := memberStatus(d, instanceID)
		if status == "ok" {
			continue
		}
		if action == "restart" && status == "reinstall" {
			continue
		}
		ref := networkRef(d)
		ref.IP = memberIPs(d)[instanceID]
		if err := drv.AttachNetwork(ctx, instanceID, ref); err != nil {
			return err
		}
		statuses := memberStatuses(d)
		statuses[instanceID] = "ok"
		setMemberStatuses(d, statuses)
		if err := st.Put(catalog.CollNetworks, key(ref.ID), d); err != nil {
			return err
		}
	}
	return nil
}
