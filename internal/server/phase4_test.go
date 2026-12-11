package server_test

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stefansaftic/contalocal/internal/audit"
	"github.com/stefansaftic/contalocal/internal/config"
	"github.com/stefansaftic/contalocal/internal/runtime"
	"github.com/stefansaftic/contalocal/internal/server"
	"github.com/stefansaftic/contalocal/internal/services/datacenters"
	"github.com/stefansaftic/contalocal/internal/services/firewalls"
	"github.com/stefansaftic/contalocal/internal/services/iam"
	"github.com/stefansaftic/contalocal/internal/services/images"
	"github.com/stefansaftic/contalocal/internal/services/instances"
	"github.com/stefansaftic/contalocal/internal/services/networks"
	"github.com/stefansaftic/contalocal/internal/services/secrets"
	"github.com/stefansaftic/contalocal/internal/services/tags"
	"github.com/stefansaftic/contalocal/internal/services/vips"
	"github.com/stefansaftic/contalocal/internal/store"
)

// recDriver records driver calls on top of the noop driver.
type recDriver struct {
	runtime.Noop
	mu      sync.Mutex
	calls   []string
	specs   map[string]runtime.Spec // last spec per call name
	fwRules []runtime.FirewallRule  // last applied inbound rules
}

func (r *recDriver) rec(name string, s *runtime.Spec) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, name)
	if s != nil {
		if r.specs == nil {
			r.specs = map[string]runtime.Spec{}
		}
		r.specs[name] = *s
	}
}

func (r *recDriver) count(prefix string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, c := range r.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (r *recDriver) has(call string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.calls {
		if c == call {
			return true
		}
	}
	return false
}

func (r *recDriver) Snapshot(_ context.Context, s runtime.Spec, id string) error {
	r.rec("snapshot:"+id, &s)
	return nil
}
func (r *recDriver) Rollback(_ context.Context, s runtime.Spec, id string) error {
	r.rec("rollback:"+id, &s)
	return nil
}
func (r *recDriver) DeleteSnapshot(_ context.Context, _ int64, id string) error {
	r.rec("delsnap:"+id, nil)
	return nil
}
func (r *recDriver) CreateNetwork(_ context.Context, n runtime.NetworkRef) error {
	r.rec(fmt.Sprintf("mknet:%d:%s", n.ID, n.CIDR), nil)
	return nil
}
func (r *recDriver) DeleteNetwork(_ context.Context, id int64) error {
	r.rec(fmt.Sprintf("rmnet:%d", id), nil)
	return nil
}
func (r *recDriver) AttachNetwork(_ context.Context, i int64, n runtime.NetworkRef) error {
	r.rec(fmt.Sprintf("attach:%d:%d", i, n.ID), nil)
	return nil
}
func (r *recDriver) DetachNetwork(_ context.Context, i int64, n runtime.NetworkRef) error {
	r.rec(fmt.Sprintf("detach:%d:%d", i, n.ID), nil)
	return nil
}
func (r *recDriver) Reinstall(_ context.Context, s runtime.Spec) error {
	r.rec("reinstall", &s)
	return nil
}
func (r *recDriver) Create(_ context.Context, s runtime.Spec) error {
	r.rec("create", &s)
	return nil
}

func (r *recDriver) ApplyFirewall(_ context.Context, id int64, rules []runtime.FirewallRule) error {
	r.rec(fmt.Sprintf("firewall:%d", id), nil)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fwRules = rules
	return nil
}

func (r *recDriver) lastFirewall() []runtime.FirewallRule {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fwRules
}

func newP4(t *testing.T, latency time.Duration) (*client, *recDriver) {
	t.Helper()
	drv := &recDriver{}
	inst := instances.New(drv)
	h, err := server.New(config.Config{
		TenantID: "DE", CustomerID: "1", Latency: latency,
		PrivateLifecycle: "contabo", StrictAddOns: true,
	}, store.NewMemory(), []server.Service{
		tags.New(), secrets.New(), images.New(), inst, instances.NewSnapshots(inst), networks.New(drv), firewalls.New(drv), audit.New(),
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	c := &client{t: t, ts: ts}
	c.token = tokenFor(t, ts.URL)
	return c, drv
}

func (c *client) newInstance(body string) (float64, string) {
	c.t.Helper()
	code, out := c.do("POST", "/v1/compute/instances", body)
	if code != 201 {
		c.t.Fatalf("create instance: %d %v", code, out)
	}
	id := first(out)["instanceId"].(float64)
	return id, fmt.Sprintf("/v1/compute/instances/%.0f", id)
}

func TestSnapshotsCRUDAndRollback(t *testing.T) {
	c, drv := newP4(t, 0)
	// V159 (Cloud VPS Plus 4) has five snapshot slots, enough for this test.
	instID, path := c.newInstance(`{"productId":"V159","period":1}`)

	if code, out := c.do("POST", path+"/snapshots", `{}`); code != 400 {
		t.Fatalf("missing name: %d", code)
	} else if msgs := out["message"].([]any); len(msgs) != 4 || msgs[0] != "Snapshot name must contain only letters, numbers, spaces, dashes." {
		t.Fatalf("missing-name messages: %v", msgs)
	}
	if code, out := c.do("POST", path+"/snapshots", `{"name":"`+strings.Repeat("x", 31)+`"}`); code != 400 {
		t.Fatalf("long name: %d", code)
	} else if msgs := out["message"].([]any); len(msgs) != 1 || msgs[0] != "name must be shorter than or equal to 30 characters" {
		t.Fatalf("long-name messages: %v", msgs)
	}
	if code, out := c.do("POST", path+"/snapshots", `{"name":"bad_name"}`); code != 400 {
		t.Fatalf("invalid chars: %d", code)
	} else if msgs := out["message"].([]any); len(msgs) != 1 || msgs[0] != "Snapshot name must contain only letters, numbers, spaces, dashes." {
		t.Fatalf("invalid-char messages: %v", msgs)
	}
	if code, _ := c.do("POST", "/v1/compute/instances/1/snapshots", `{"name":"a"}`); code != 404 {
		t.Fatalf("unknown instance: %d", code)
	}

	var ids []string
	for _, n := range []string{"first", "second", "third"} {
		code, out := c.do("POST", path+"/snapshots", `{"name":"`+n+`","description":"d-`+n+`"}`)
		if code != 201 {
			t.Fatalf("create %s: %d %v", n, code, out)
		}
		sn := first(out)
		if !strings.HasPrefix(sn["snapshotId"].(string), "snap") || sn["name"] != n || sn["imageName"] != "ubuntu-22.04" {
			t.Fatalf("snapshot: %v", sn)
		}
		if _, leaked := sn["_seq"]; leaked {
			t.Fatal("internal field leaked")
		}
		ids = append(ids, sn["snapshotId"].(string))
	}
	if ids[0] == ids[1] || ids[1] == ids[2] {
		t.Fatalf("snapshot ids must be unique even within one second: %v", ids)
	}
	for _, id := range ids {
		if !drv.has("snapshot:" + id) {
			t.Fatalf("driver did not snapshot %s", id)
		}
	}

	_, out := c.do("GET", path+"/snapshots?name=sec", "")
	if out["_pagination"].(map[string]any)["totalElements"] != float64(1) {
		t.Fatalf("name filter: %v", out)
	}
	if code, _ := c.do("PATCH", path+"/snapshots/"+ids[0], `{"description":"changed"}`); code != 200 {
		t.Fatalf("patch: %d", code)
	}
	_, out = c.do("GET", path+"/snapshots/"+ids[0], "")
	if first(out)["description"] != "changed" || first(out)["name"] != "first" {
		t.Fatalf("patched: %v", first(out))
	}

	// rollback to the first: newer ones disappear, driver restores it
	auditPath := fmt.Sprintf("/v1/compute/snapshots/audits?instanceId=%.0f", instID)
	_, before := c.do("GET", auditPath, "")
	code, out := c.do("POST", path+"/snapshots/"+ids[0]+"/rollback", "")
	if code != 200 || out["_links"] == nil {
		t.Fatalf("rollback: %d %v", code, out)
	}
	if self := out["_links"].(map[string]any)["self"]; self != path+"/snapshots/"+ids[0]+"/rollback" {
		t.Fatalf("rollback self link: %v", self)
	}
	// The live API does not add a snapshot audit entry for a rollback.
	_, after := c.do("GET", auditPath, "")
	if len(after["data"].([]any)) != len(before["data"].([]any)) {
		t.Fatalf("rollback should not be audited: %v -> %v", before, after)
	}
	_, out = c.do("GET", path+"/snapshots", "")
	left := out["data"].([]any)
	if len(left) != 1 || left[0].(map[string]any)["snapshotId"] != ids[0] {
		t.Fatalf("newer snapshots should be deleted: %v", left)
	}
	if !drv.has("rollback:"+ids[0]) || !drv.has("delsnap:"+ids[1]) || !drv.has("delsnap:"+ids[2]) || drv.has("delsnap:"+ids[0]) {
		t.Fatalf("driver calls: %v", drv.calls)
	}
	if c.status(instID) != "running" {
		t.Fatal("instance should be running after rollback")
	}

	if code, out := c.do("POST", path+"/snapshots/nope/rollback", ""); code != 404 {
		t.Fatalf("rollback unknown: %d", code)
	} else if out["message"] != "Entry Snapshot not found by snapshotId = nope" {
		t.Fatalf("rollback unknown message: %v", out)
	}
	if code, _ := c.do("DELETE", path+"/snapshots/"+ids[0], ""); code != 204 {
		t.Fatalf("delete: %d", code)
	}
	if code, _ := c.do("GET", path+"/snapshots/"+ids[0], ""); code != 404 {
		t.Fatalf("get deleted: %d", code)
	}
}

func TestSnapshotSlotLimit(t *testing.T) {
	c, _ := newP4(t, 0)
	// V153 (Cloud VPS 4) includes one snapshot slot.
	_, path := c.newInstance(`{"period":1}`)
	if code, out := c.do("POST", path+"/snapshots", `{"name":"one"}`); code != 201 {
		t.Fatalf("first snapshot: %d %v", code, out)
	}
	code, out := c.do("POST", path+"/snapshots", `{"name":"two"}`)
	if code != 402 {
		t.Fatalf("second snapshot: %d %v", code, out)
	}
	if msg, _ := out["message"].(string); !strings.Contains(msg, "max limit of 1 snapshots") {
		t.Fatalf("limit message: %v", out)
	}
	// Storage VPS plans include no snapshot slots.
	_, path = c.newInstance(`{"productId":"V93","period":1}`)
	if code, out := c.do("POST", path+"/snapshots", `{"name":"storage"}`); code != 402 {
		t.Fatalf("storage snapshot: %d %v", code, out)
	}
}

func TestRollbackKeepsRunningStatus(t *testing.T) {
	c, _ := newP4(t, 100*time.Millisecond)
	id, path := c.newInstance(`{"period":1}`)
	c.waitStatus(id, "running")
	_, out := c.do("POST", path+"/snapshots", `{"name":"s"}`)
	sid := first(out)["snapshotId"].(string)
	if code, _ := c.do("POST", path+"/snapshots/"+sid+"/rollback", ""); code != 200 {
		t.Fatalf("rollback: %d", code)
	}
	if st := c.status(id); st != "running" {
		t.Fatalf("status during rollback = %q, want running", st)
	}
}

func TestSnapshotRequiresSettledInstanceAndCancelRemovesSnapshots(t *testing.T) {
	c, drv := newP4(t, 150*time.Millisecond)
	id, path := c.newInstance(`{"period":1}`)
	if code, _ := c.do("POST", path+"/snapshots", `{"name":"early"}`); code != 409 {
		t.Fatalf("snapshot while provisioning: %d", code)
	}
	c.waitStatus(id, "running")
	code, out := c.do("POST", path+"/snapshots", `{"name":"s"}`)
	if code != 201 {
		t.Fatalf("create: %d", code)
	}
	sid := first(out)["snapshotId"].(string)
	if code, _ := c.do("POST", path+"/cancel", ""); code != 201 {
		t.Fatalf("cancel: %d", code)
	}
	if !drv.has("delsnap:" + sid) {
		t.Fatalf("snapshot image not removed on cancel: %v", drv.calls)
	}
	if code, _ := c.do("GET", path+"/snapshots", ""); code != 404 {
		t.Fatalf("snapshots of cancelled instance: %d", code)
	}
}

func TestGuestRuntimePerInstance(t *testing.T) {
	c, drv := newP4(t, 0)
	instID, path := c.newInstance(`{"period":1,"guestRuntime":"systemd"}`)
	c.waitStatus(instID, "running")
	if sp := drv.specs["create"]; sp.GuestRuntime != "systemd" {
		t.Fatalf("create spec runtime = %q", sp.GuestRuntime)
	}
	// An empty value on reinstall resets the instance to the server default.
	if code, _ := c.do("PUT", path, `{"imageId":"d64d5c6c-9dda-4e38-8174-0ee282474d8a","guestRuntime":""}`); code != 200 {
		t.Fatalf("reinstall: %d", code)
	}
	c.waitStatus(instID, "running")
	if sp := drv.specs["reinstall"]; sp.GuestRuntime != "" {
		t.Fatalf("reinstall spec runtime = %q", sp.GuestRuntime)
	}
	if code, _ := c.do("POST", "/v1/compute/instances", `{"period":1,"guestRuntime":"qemu"}`); code != 400 {
		t.Fatalf("invalid guestRuntime should be 400, got %d", code)
	}
	if _, out := c.do("GET", path, ""); first(out)["_guestRuntime"] != nil {
		t.Fatal("internal guestRuntime override leaked")
	}
}

func TestFirewallEnforcement(t *testing.T) {
	c, drv := newP4(t, 0)
	instID, path := c.newInstance(`{"period":1}`)
	iid := fmt.Sprintf("%.0f", instID)
	c.waitStatus(instID, "running")

	rule := `{"protocol":"tcp","destPorts":["22"],"srcCidr":{"ipv4":["AnyIPv4"],"ipv6":[]},"action":"accept","status":"active"}`
	code, out := c.do("POST", "/v1/firewalls", `{"name":"fw","status":"active","rules":{"inbound":[`+rule+`]}}`)
	if code != 201 {
		t.Fatalf("create firewall: %d %v", code, out)
	}
	fid := first(out)["firewallId"].(string)
	if code, _ := c.do("POST", "/v1/firewalls/"+fid+"/instances/"+iid, ""); code != 201 {
		t.Fatalf("assign: %d", code)
	}
	rules := drv.lastFirewall()
	if len(rules) != 2 || rules[0].Protocol != "tcp" || rules[0].Action != "accept" || rules[1].Action != "drop" {
		t.Fatalf("applied rules = %+v", rules)
	}
	// Multiple firewalls can be assigned; their rules combine additively.
	rule8080 := `{"protocol":"tcp","destPorts":["8080"],"srcCidr":{"ipv4":["AnyIPv4"],"ipv6":[]},"action":"accept","status":"active"}`
	_, out = c.do("POST", "/v1/firewalls", `{"name":"fw2","status":"active","rules":{"inbound":[`+rule8080+`]}}`)
	fid2 := first(out)["firewallId"].(string)
	if code, _ := c.do("POST", "/v1/firewalls/"+fid2+"/instances/"+iid, ""); code != 201 {
		t.Fatalf("second firewall: %d", code)
	}
	rules = drv.lastFirewall()
	if len(rules) != 3 || rules[0].DestPorts[0] != "22" || rules[1].DestPorts[0] != "8080" || rules[2].Action != "drop" {
		t.Fatalf("merged rules = %+v", rules)
	}
	// Deleting an assigned firewall is rejected.
	if code, _ := c.do("DELETE", "/v1/firewalls/"+fid, ""); code != 409 {
		t.Fatalf("delete assigned firewall: %d", code)
	}
	// Reinstall rebuilds the spec from the merged rules.
	if code, _ := c.do("PUT", path, `{"imageId":"d64d5c6c-9dda-4e38-8174-0ee282474d8a"}`); code != 200 {
		t.Fatalf("reinstall: %d", code)
	}
	c.waitStatus(instID, "running")
	if got := drv.specs["reinstall"].Firewall; len(got) != 3 || got[0].Action != "accept" {
		t.Fatalf("reinstall spec firewall = %+v", got)
	}
	// Deactivating one firewall leaves the other's rules in place.
	if code, _ := c.do("PATCH", "/v1/firewalls/"+fid, `{"status":"inactive"}`); code != 200 {
		t.Fatal("deactivate fw1")
	}
	if rules := drv.lastFirewall(); len(rules) != 2 || rules[0].DestPorts[0] != "8080" || rules[1].Action != "drop" {
		t.Fatalf("after deactivating fw1 = %+v", rules)
	}
	// Replacing fw2's rules re-applies them.
	if code, _ := c.do("PUT", "/v1/firewalls/"+fid2, `{"rules":{"inbound":[`+rule+`]}}`); code != 200 {
		t.Fatal("put fw2 rules")
	}
	if rules := drv.lastFirewall(); len(rules) != 2 || rules[0].DestPorts[0] != "22" || rules[1].Action != "drop" {
		t.Fatalf("after put fw2 = %+v", rules)
	}
	// Deactivating the last active firewall clears the guest.
	if code, _ := c.do("PATCH", "/v1/firewalls/"+fid2, `{"status":"inactive"}`); code != 200 {
		t.Fatal("deactivate fw2")
	}
	if rules := drv.lastFirewall(); len(rules) != 0 {
		t.Fatalf("inactive firewalls still applied: %+v", rules)
	}
	// Unassign and delete both firewalls.
	for _, f := range []string{fid, fid2} {
		if code, _ := c.do("DELETE", "/v1/firewalls/"+f+"/instances/"+iid, ""); code != 200 {
			t.Fatalf("unassign %s: %d", f, code)
		}
		if code, _ := c.do("DELETE", "/v1/firewalls/"+f, ""); code != 204 {
			t.Fatalf("delete %s: %d", f, code)
		}
	}
}

func TestPrivateNetworks(t *testing.T) {
	c, drv := newP4(t, 0)
	if code, _ := c.do("POST", "/v1/private-networks", `{}`); code != 400 {
		t.Fatalf("missing name: %d", code)
	}
	if code, _ := c.do("POST", "/v1/private-networks", `{"name":"x","region":"MARS"}`); code != 404 {
		t.Fatalf("bad region: %d", code)
	}
	code, out := c.do("POST", "/v1/private-networks", `{"name":"net-a","description":"first"}`)
	if code != 201 {
		t.Fatalf("create: %d %v", code, out)
	}
	a := first(out)
	if a["cidr"] != "10.0.0.0/22" || a["availableIps"] != float64(1022) || a["region"] != "EU" {
		t.Fatalf("network a: %v", a)
	}
	if !drv.has("mknet:10001:10.0.0.0/22") {
		t.Fatalf("driver not asked to create network: %v", drv.calls)
	}
	_, out = c.do("POST", "/v1/private-networks", `{"name":"net-b","region":"US-east"}`)
	b := first(out)
	if b["cidr"] != "10.0.4.0/22" || b["regionName"] != "United States (East)" {
		t.Fatalf("network b: %v", b)
	}
	if code, _ := c.do("POST", "/v1/private-networks", `{"name":"net-a"}`); code != 409 {
		t.Fatalf("duplicate network name should be 409: %d", code)
	}
	pa := fmt.Sprintf("/v1/private-networks/%.0f", a["privateNetworkId"])
	pb := fmt.Sprintf("/v1/private-networks/%.0f", b["privateNetworkId"])

	iid, ipath := c.newInstance(`{"period":1}`)
	in := fmt.Sprintf("/instances/%.0f", iid)
	if code, out := c.do("POST", fmt.Sprintf("/v1/compute/instances/%.0f/upgrade", iid), `{"privateNetworking":{}}`); code != 200 {
		t.Fatalf("enable private networking add-on: %d %v", code, out)
	}

	if code, _ := c.do("POST", pb+in, ""); code != 409 {
		t.Fatalf("region mismatch should be 409, got %d", code)
	}
	if code, _ := c.do("POST", pa+"/instances/1", ""); code != 404 {
		t.Fatalf("unknown instance: %d", code)
	}
	code, out = c.do("POST", pa+in, "")
	if code != 201 || out["_links"].(map[string]any)["virtualPrivateCloud"] != pa {
		t.Fatalf("assign: %d %v", code, out)
	}
	if code, _ := c.do("POST", pa+in, ""); code != 409 {
		t.Fatalf("duplicate assign: %d", code)
	}
	if drv.has(fmt.Sprintf("attach:%.0f:%.0f", iid, a["privateNetworkId"])) {
		t.Fatalf("private NIC attached before reinstall: %v", drv.calls)
	}

	_, out = c.do("GET", pa, "")
	got := first(out)
	insts := got["instances"].([]any)
	if len(insts) != 1 || insts[0].(map[string]any)["instanceId"] != iid || got["availableIps"] != float64(1021) {
		t.Fatalf("network after assign: %v", got)
	}
	if insts[0].(map[string]any)["status"] != "reinstall" {
		t.Fatalf("membership should require reinstall: %v", insts[0])
	}
	// Private IPs are a list, like the real API and the generated clients.
	pic := insts[0].(map[string]any)["privateIpConfig"].(map[string]any)["v4"].([]any)[0].(map[string]any)
	if pic["ip"] != "10.0.0.1" || pic["gateway"] != "10.0.0.0" || pic["netmaskCidr"] != float64(22) {
		t.Fatalf("private ip config: %v", pic)
	}
	// The member's public ipConfig is expanded beyond the instance endpoint's
	// compact form, and the extra region/error fields live does not send.
	pub := insts[0].(map[string]any)["ipConfig"].(map[string]any)["v4"].(map[string]any)
	if pub["netmask"] != "255.255.255.0" || pub["network"] == "" || pub["broadcast"] == "" {
		t.Fatalf("member public ip config: %v", pub)
	}
	for _, extra := range []string{"regionSlug", "regionName", "dataCenterSlug", "dataCenterName", "errorMessage"} {
		if _, ok := insts[0].(map[string]any)[extra]; ok {
			t.Fatalf("member should not include %s: %v", extra, insts[0])
		}
	}
	if _, leaked := got["_members"]; leaked {
		t.Fatal("internal field leaked")
	}
	_, out = c.do("GET", fmt.Sprintf("/v1/private-networks?instanceIds=%.0f", iid), "")
	if out["_pagination"].(map[string]any)["totalElements"] != float64(1) {
		t.Fatalf("instanceIds filter: %v", out)
	}
	_, out = c.do("GET", "/v1/private-networks?region=US-east", "")
	if out["_pagination"].(map[string]any)["totalElements"] != float64(1) {
		t.Fatalf("region filter: %v", out)
	}

	// reinstall hands the driver the networks to re-attach
	if code, _ := c.do("PUT", ipath, `{"imageId":"d64d5c6c-9dda-4e38-8174-0ee282474d8a"}`); code != 200 {
		t.Fatalf("reinstall: %d", code)
	}
	sp := drv.specs["reinstall"]
	if len(sp.PrivateNetworks) != 1 || sp.PrivateNetworks[0].CIDR != "10.0.0.0/22" || sp.PrivateNetworks[0].IP != "10.0.0.1" {
		t.Fatalf("reinstall spec networks: %+v", sp.PrivateNetworks)
	}
	if !drv.has(fmt.Sprintf("attach:%.0f:%.0f", iid, a["privateNetworkId"])) {
		t.Fatalf("driver attach missing after reinstall: %v", drv.calls)
	}
	_, out = c.do("GET", pa, "")
	if st := first(out)["instances"].([]any)[0].(map[string]any)["status"]; st != "ok" {
		t.Fatalf("membership not ok after reinstall: %v", st)
	}

	// unassign answers 201 (spec) and a second time 404
	if code, _ := c.do("DELETE", pa+in, ""); code != 201 {
		t.Fatalf("unassign: %d", code)
	}
	if code, _ := c.do("DELETE", pa+in, ""); code != 404 {
		t.Fatalf("second unassign: %d", code)
	}

	if code, _ := c.do("PATCH", pa, `{"name":"net-b"}`); code != 409 {
		t.Fatalf("rename to an existing network name should be 409: %d", code)
	}
	if code, _ := c.do("PATCH", pa, `{"name":"renamed"}`); code != 200 {
		t.Fatalf("patch: %d", code)
	}

	// deleting a network that still has members is rejected
	_, _ = c.do("POST", pa+in, "")
	if code, out := c.do("DELETE", pa, ""); code != 409 {
		t.Fatalf("delete assigned network: %d %v", code, out)
	}
	// after the reinstall the member is attached, so unassigning detaches it
	if code, _ := c.do("PUT", ipath, `{"imageId":"d64d5c6c-9dda-4e38-8174-0ee282474d8a"}`); code != 200 {
		t.Fatalf("reinstall before delete: %d", code)
	}
	if code, _ := c.do("DELETE", pa+in, ""); code != 201 {
		t.Fatalf("unassign before delete: %d", code)
	}
	if code, _ := c.do("DELETE", pa, ""); code != 204 {
		t.Fatalf("delete network: %d", code)
	}
	if !drv.has(fmt.Sprintf("rmnet:%.0f", a["privateNetworkId"])) || drv.count("detach:") < 2 {
		t.Fatalf("driver calls: %v", drv.calls)
	}
	if code, _ := c.do("GET", pa, ""); code != 404 {
		t.Fatalf("deleted network: %d", code)
	}
}

func TestPrivateNetworkMembershipDroppedOnInstanceCancel(t *testing.T) {
	c, _ := newP4(t, 0)
	_, out := c.do("POST", "/v1/private-networks", `{"name":"n"}`)
	p := fmt.Sprintf("/v1/private-networks/%.0f", first(out)["privateNetworkId"])
	iid, ipath := c.newInstance(`{"period":1}`)
	_, _ = c.do("POST", fmt.Sprintf("/v1/compute/instances/%.0f/upgrade", iid), `{"privateNetworking":{}}`)
	_, _ = c.do("POST", p+fmt.Sprintf("/instances/%.0f", iid), "")
	if code, _ := c.do("POST", ipath+"/cancel", ""); code != 201 {
		t.Fatalf("cancel: %d", code)
	}
	_, out = c.do("GET", p, "")
	if n := len(first(out)["instances"].([]any)); n != 0 {
		t.Fatalf("cancelled instance still a member: %d", n)
	}
}

func TestAssignRequiresSettledInstance(t *testing.T) {
	c, _ := newP4(t, 200*time.Millisecond)
	_, out := c.do("POST", "/v1/private-networks", `{"name":"n"}`)
	p := fmt.Sprintf("/v1/private-networks/%.0f", first(out)["privateNetworkId"])
	iid, _ := c.newInstance(`{"period":1}`)
	if code, _ := c.do("POST", p+fmt.Sprintf("/instances/%.0f", iid), ""); code != 409 {
		t.Fatalf("assign while provisioning: %d", code)
	}
	c.waitStatus(iid, "running")
	if code, _ := c.do("POST", fmt.Sprintf("/v1/compute/instances/%.0f/upgrade", iid), `{"privateNetworking":{}}`); code != 200 {
		t.Fatalf("enable add-on: %d", code)
	}
	if code, _ := c.do("POST", p+fmt.Sprintf("/instances/%.0f", iid), ""); code != 201 {
		t.Fatalf("assign after running: %d", code)
	}
}

func TestVIPs(t *testing.T) {
	cfg := config.Config{TenantID: "DE", CustomerID: "1"}
	h, err := server.New(cfg, store.NewMemory(), []server.Service{
		tags.New(), secrets.New(), images.New(), instances.New(runtime.Noop{}), vips.New(),
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	c := &client{t: t, ts: ts, token: tokenFor(t, ts.URL)}

	code, out := c.do("GET", "/v1/vips", "")
	if code != 200 || len(out["data"].([]any)) != 5 {
		t.Fatalf("list: %d %v", code, out)
	}
	ip := first(out)["v4"].(map[string]any)["ip"].(string)
	if first(out)["resourceType"] != "null" {
		t.Fatalf("fresh VIP should be unassigned: %v", first(out))
	}
	_, inst := c.do("POST", "/v1/compute/instances", `{"period":1}`)
	iid := fmt.Sprintf("%.0f", first(inst)["instanceId"])

	if code, _ := c.do("POST", "/v1/vips/"+ip+"/instances/999", ""); code != 404 {
		t.Fatalf("unknown instance: %d", code)
	}
	if code, _ := c.do("POST", "/v1/vips/9.9.9.9/instances/"+iid, ""); code != 404 {
		t.Fatalf("unknown ip: %d", code)
	}
	if code, out := c.do("POST", "/v1/vips/"+ip+"/instances/"+iid, ""); code != 200 || first(out)["resourceId"] != iid {
		t.Fatalf("assign: %d %v", code, out)
	}
	if code, _ := c.do("POST", "/v1/vips/"+ip+"/instances/"+iid, ""); code != 409 {
		t.Fatalf("double assign: %d", code)
	}
	_, out = c.do("GET", "/v1/vips?resourceId="+iid, "")
	if len(out["data"].([]any)) != 1 {
		t.Fatalf("filter by resourceId: %v", out)
	}
	if code, _ := c.do("DELETE", "/v1/vips/"+ip+"/instances/12345", ""); code != 404 {
		t.Fatalf("unassign wrong instance: %d", code)
	}
	// Cancelling the instance releases the VIP.
	c.do("POST", "/v1/compute/instances/"+iid+"/cancel", `{}`)
	_, out = c.do("GET", "/v1/vips/"+ip, "")
	if first(out)["resourceType"] != "null" {
		t.Fatalf("VIP not released after instance removal: %v", first(out))
	}
	_, inst = c.do("POST", "/v1/compute/instances", `{"period":1}`)
	iid = fmt.Sprintf("%.0f", first(inst)["instanceId"])
	c.do("POST", "/v1/vips/"+ip+"/instances/"+iid, "")
	if code, _ := c.do("DELETE", "/v1/vips/"+ip+"/instances/"+iid, ""); code != 204 {
		t.Fatalf("unassign: %d", code)
	}
}

func TestFirewalls(t *testing.T) {
	cfg := config.Config{TenantID: "DE", CustomerID: "1"}
	h, err := server.New(cfg, store.NewMemory(), []server.Service{
		tags.New(), secrets.New(), images.New(), instances.New(runtime.Noop{}), firewalls.New(),
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	c := &client{t: t, ts: ts, token: tokenFor(t, ts.URL)}

	rule := `{"protocol":"tcp","destPorts":["80","8000-8100"],"srcCidr":{"ipv4":["AnyIPv4","10.0.0.0/8"],"ipv6":[]},"action":"accept","status":"active","displayName":"web"}`
	for _, bad := range []string{
		`{"status":"active"}`,
		`{"name":"x"}`,
		`{"name":"x","status":"on"}`,
		`{"name":"x","status":"active","rules":{"inbound":[{"protocol":"sctp","destPorts":[],"srcCidr":{},"action":"accept","status":"active"}]}}`,
		`{"name":"x","status":"active","rules":{"inbound":[{"protocol":"tcp","destPorts":["70000"],"srcCidr":{},"action":"accept","status":"active"}]}}`,
		`{"name":"x","status":"active","rules":{"inbound":[{"protocol":"icmp","destPorts":["1"],"srcCidr":{},"action":"accept","status":"active"}]}}`,
		`{"name":"x","status":"active","rules":{"inbound":[{"protocol":"tcp","destPorts":["1"],"srcCidr":{"ipv4":["nope"]},"action":"accept","status":"active"}]}}`,
	} {
		if code, _ := c.do("POST", "/v1/firewalls", bad); code != 400 {
			t.Fatalf("expected 400 for %s, got %d", bad, code)
		}
	}
	code, out := c.do("POST", "/v1/firewalls", `{"name":"web","status":"active","rules":{"inbound":[`+rule+`]}}`)
	if code != 201 {
		t.Fatalf("create: %d %v", code, out)
	}
	if code, _ := c.do("POST", "/v1/firewalls", `{"name":"web","status":"active"}`); code != 409 {
		t.Fatalf("duplicate firewall name should be 409: %d", code)
	}
	fw := first(out)
	id := fw["firewallId"].(string)
	if len(id) != 36 || len(fw["rules"].(map[string]any)["inbound"].([]any)) != 2 {
		t.Fatalf("bad firewall: %v", fw)
	}
	// A rule without displayName comes back with null, like the live API.
	code, out = c.do("POST", "/v1/firewalls", `{"name":"anon","status":"active","rules":{"inbound":[{"protocol":"tcp","destPorts":["22"],"srcCidr":{"ipv4":["AnyIPv4"]},"action":"accept","status":"active"}]}}`)
	if code != 201 {
		t.Fatalf("anon firewall: %d %v", code, out)
	}
	anon := first(out)["rules"].(map[string]any)["inbound"].([]any)[0].(map[string]any)
	if anon["displayName"] != nil {
		t.Fatalf("omitted displayName should be null: %v", anon)
	}
	if code, out = c.do("PATCH", "/v1/firewalls/"+id, `{"name":"web2","status":"inactive"}`); code != 200 || first(out)["name"] != "web2" || first(out)["status"] != "inactive" {
		t.Fatalf("patch: %d %v", code, out)
	}
	if code, out = c.do("PUT", "/v1/firewalls/"+id, `{"rules":{"inbound":[]}}`); code != 200 || len(first(out)["rules"].(map[string]any)["inbound"].([]any)) != 1 {
		t.Fatalf("put: %d %v", code, out)
	}

	_, inst := c.do("POST", "/v1/compute/instances", `{"period":1}`)
	iid := fmt.Sprintf("%.0f", first(inst)["instanceId"])
	if code, _ := c.do("POST", "/v1/firewalls/"+id+"/instances/999", ""); code != 404 {
		t.Fatalf("unknown instance: %d", code)
	}
	if code, _ := c.do("POST", "/v1/firewalls/"+id+"/instances/"+iid, ""); code != 201 {
		t.Fatalf("assign: %d", code)
	}
	if code, _ := c.do("POST", "/v1/firewalls/"+id+"/instances/"+iid, ""); code != 409 {
		t.Fatalf("double assign: %d", code)
	}
	_, out = c.do("GET", "/v1/firewalls?instanceIds="+iid, "")
	got := first(out)
	if len(got["instances"].([]any)) != 1 || got["instanceStatus"].([]any)[0].(map[string]any)["status"] != "ok" {
		t.Fatalf("assignment not visible: %v", got)
	}
	if _, out = c.do("GET", "/v1/firewalls?name=nomatch", ""); len(out["data"].([]any)) != 0 {
		t.Fatalf("name filter: %v", out)
	}
	if code, _ := c.do("DELETE", "/v1/firewalls/"+id+"/instances/"+iid, ""); code != 200 {
		t.Fatalf("unassign: %d", code)
	}
	if code, _ := c.do("DELETE", "/v1/firewalls/"+id+"/instances/"+iid, ""); code != 404 {
		t.Fatalf("second unassign: %d", code)
	}
	if code, out := c.do("GET", "/v1/firewalls/preset-rules?name=http", ""); code != 200 || len(out["data"].([]any)) != 2 {
		t.Fatalf("presets: %d %v", code, out)
	}
	if code, _ := c.do("DELETE", "/v1/firewalls/"+id, ""); code != 204 {
		t.Fatalf("delete: %d", code)
	}
	if code, _ := c.do("GET", "/v1/firewalls/"+id, ""); code != 404 {
		t.Fatalf("get after delete: %d", code)
	}
}

func TestUsersAndRoles(t *testing.T) {
	cfg := config.Config{TenantID: "DE", CustomerID: "1", APIUser: "owner@example.com", ClientID: "cid", ClientSecret: "csecret"}
	h, err := server.New(cfg, store.NewMemory(), []server.Service{
		tags.New(), secrets.New(), images.New(), iam.NewUsers(), iam.NewRoles(),
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	c := &client{t: t, ts: ts, token: tokenFor(t, ts.URL)}

	// Seeded owner and default roles.
	code, out := c.do("GET", "/v1/users", "")
	if code != 200 || len(out["data"].([]any)) != 1 || first(out)["owner"] != true || first(out)["email"] != "owner@example.com" {
		t.Fatalf("seed users: %d %v", code, out)
	}
	ownerID := first(out)["userId"].(string)
	if _, out = c.do("GET", "/v1/roles?type=default", ""); len(out["data"].([]any)) != 7 {
		t.Fatalf("default roles: %v", out)
	}
	if code, _ := c.do("PUT", "/v1/roles/1", `{"name":"x","admin":false,"accessAllResources":false}`); code != 403 {
		t.Fatalf("modify default role: %d", code)
	}
	if code, _ := c.do("DELETE", "/v1/users/"+ownerID, ""); code != 403 {
		t.Fatalf("delete owner: %d", code)
	}

	// Roles with a tag-scoped permission.
	_, tg := c.do("POST", "/v1/tags", `{"name":"Web","color":"#ff0000"}`)
	tagID := fmt.Sprintf("%.0f", first(tg)["tagId"])
	for _, bad := range []string{
		`{"admin":false,"accessAllResources":false}`,
		`{"name":"r","admin":false,"accessAllResources":false,"permissions":[{"apiName":"/v1/tags","actions":["PEEK"]}]}`,
		`{"name":"r","admin":false,"accessAllResources":false,"permissions":[{"apiName":"/v1/tags","actions":["READ"],"resources":[424242]}]}`,
	} {
		if code, _ := c.do("POST", "/v1/roles", bad); code != 400 {
			t.Fatalf("expected 400 for %s, got %d", bad, code)
		}
	}
	code, out = c.do("POST", "/v1/roles", `{"name":"ops","admin":false,"accessAllResources":false,"permissions":[{"apiName":"/v1/compute/instances","actions":["READ","UPDATE"],"resources":[`+tagID+`]}]}`)
	if code != 201 {
		t.Fatalf("create role: %d %v", code, out)
	}
	roleID := fmt.Sprintf("%.0f", first(out)["roleId"])
	_, out = c.do("GET", "/v1/roles/"+roleID, "")
	res := first(out)["permissions"].([]any)[0].(map[string]any)["resources"].([]any)
	if first(out)["type"] != "custom" || res[0].(map[string]any)["tagName"] != "Web" {
		t.Fatalf("role view: %v", first(out))
	}
	if _, out = c.do("GET", "/v1/roles?tagName=web", ""); len(out["data"].([]any)) != 1 {
		t.Fatalf("tagName filter: %v", out)
	}
	if code, out = c.do("PUT", "/v1/roles/"+roleID, `{"name":"ops2","admin":false,"accessAllResources":true}`); code != 200 {
		t.Fatalf("put role: %d %v", code, out)
	}

	// Users.
	for _, bad := range []string{
		`{"firstName":"A","lastName":"B","email":"nope","enabled":true,"totp":false,"locale":"en"}`,
		`{"firstName":"A","lastName":"B","email":"a@b.example","enabled":true,"totp":false,"locale":"xx"}`,
		`{"firstName":"A","lastName":"B","email":"a@b.example","enabled":true,"totp":false,"locale":"en","roles":[777]}`,
		`{"firstName":"A","lastName":"B","email":"a@b.example","totp":false,"locale":"en"}`,
	} {
		if code, _ := c.do("POST", "/v1/users", bad); code != 400 {
			t.Fatalf("expected 400 for %s, got %d", bad, code)
		}
	}
	newUser := `{"firstName":"Ada","lastName":"Test","email":"ada@example.com","enabled":true,"totp":false,"locale":"en","roles":[` + roleID + `]}`
	code, out = c.do("POST", "/v1/users", newUser)
	if code != 201 {
		t.Fatalf("create user: %d %v", code, out)
	}
	uid := first(out)["userId"].(string)
	if code, _ := c.do("POST", "/v1/users", newUser); code != 409 {
		t.Fatalf("duplicate email: %d", code)
	}
	if code, _ := c.do("DELETE", "/v1/roles/"+roleID, ""); code != 409 {
		t.Fatalf("delete assigned role: %d", code)
	}
	_, out = c.do("GET", "/v1/users/"+uid, "")
	if u := first(out); u["emailVerified"] != false || u["owner"] != false || len(u["roles"].([]any)) != 1 {
		t.Fatalf("user view: %v", u)
	}
	if _, out = c.do("GET", "/v1/users?search=ADA", ""); len(out["data"].([]any)) != 1 {
		t.Fatalf("search: %v", out)
	}
	if _, out = c.do("GET", "/v1/users?owner=true", ""); len(out["data"].([]any)) != 1 {
		t.Fatalf("owner filter: %v", out)
	}
	if code, _ := c.do("PATCH", "/v1/users/"+uid, `{"enabled":false,"roles":[]}`); code != 200 {
		t.Fatalf("patch user: %d", code)
	}
	if code, _ := c.do("POST", "/v1/users/"+uid+"/reset-password", ""); code != 204 {
		t.Fatalf("reset-password: %d", code)
	}
	if code, _ := c.do("POST", "/v1/users/nope/reset-password", ""); code != 404 {
		t.Fatalf("reset-password unknown: %d", code)
	}
	if _, out = c.do("GET", "/v1/users/is-password-set?userId="+uid, ""); first(out)["isPasswordSet"] != false {
		t.Fatalf("is-password-set: %v", out)
	}
	if _, out = c.do("GET", "/v1/users/client", ""); first(out)["clientId"] != "cid" {
		t.Fatalf("client: %v", out)
	}
	if code, out := c.do("PUT", "/v1/users/client/secret", ""); code != 200 || first(out)["secret"] == "" {
		t.Fatalf("rotate secret: %d %v", code, out)
	} else if first(out)["secret"] == "csecret" {
		t.Fatalf("rotate secret did not change")
	}
	if _, out := c.do("GET", "/v1/users/client", ""); first(out)["secret"] == "csecret" {
		t.Fatalf("client secret not updated: %v", out)
	}
	if code, out := c.do("POST", "/v1/users/sso-token", ""); code != 200 || first(out)["ssoToken"] == "" {
		t.Fatalf("sso: %d %v", code, out)
	}
	if code, _ := c.do("DELETE", "/v1/users/"+uid, ""); code != 204 {
		t.Fatalf("delete user: %d", code)
	}
	if code, _ := c.do("DELETE", "/v1/roles/"+roleID, ""); code != 204 {
		t.Fatalf("delete role: %d", code)
	}
	if code, out := c.do("GET", "/v1/roles/api-permissions?apiName=tags", ""); code != 200 || len(out["data"].([]any)) != 6 {
		t.Fatalf("api-permissions: %d %v", code, out)
	}
}

func TestAudits(t *testing.T) {
	cfg := config.Config{TenantID: "DE", CustomerID: "1", APIUser: "owner@example.com"}
	inst := instances.New(runtime.Noop{})
	h, err := server.New(cfg, store.NewMemory(), []server.Service{
		tags.New(), secrets.New(), images.New(), inst, instances.NewSnapshots(inst), audit.New(),
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	c := &client{t: t, ts: ts, token: tokenFor(t, ts.URL)}

	count := func(path string) int {
		_, out := c.do("GET", path, "")
		return len(out["data"].([]any))
	}
	if count("/v1/tags/audits") != 0 {
		t.Fatal("expected empty trail")
	}

	// Tag: create, update, failed call (not audited), delete.
	_, tg := c.do("POST", "/v1/tags", `{"name":"Web","color":"#ff0000"}`)
	tid := fmt.Sprintf("%.0f", first(tg)["tagId"])
	c.do("PATCH", "/v1/tags/"+tid, `{"name":"Web2"}`)
	c.do("PATCH", "/v1/tags/9999", `{"name":"x"}`) // 404: must not be recorded
	_, out := c.do("GET", "/v1/tags/audits?tagId="+tid, "")
	data := out["data"].([]any)
	if len(data) != 2 {
		t.Fatalf("tag audits: %v", out)
	}
	newest, oldest := data[0].(map[string]any), data[1].(map[string]any)
	if newest["action"] != "UPDATED" || oldest["action"] != "CREATED" {
		t.Fatalf("order/actions: %v", data)
	}
	if oldest["requestId"] != rid || oldest["username"] != "owner@example.com" || oldest["traceId"] == "" {
		t.Fatalf("metadata: %v", oldest)
	}
	if newest["changes"].(map[string]any)["new"].(map[string]any)["name"] != "Web2" {
		t.Fatalf("changes: %v", newest["changes"])
	}
	if count("/v1/tags/audits?tagId=9999") != 0 || count("/v1/tags/audits?requestId=nope") != 0 {
		t.Fatal("filters should exclude")
	}
	if code, _ := c.do("GET", "/v1/tags/audits?startDate=garbage", ""); code != 400 {
		t.Fatalf("bad date: %d", code)
	}
	if count("/v1/tags/audits?startDate=2000-01-01&endDate=2999-01-01") != 2 || count("/v1/tags/audits?startDate=2999-01-01") != 0 {
		t.Fatal("date range filter")
	}

	// Secret values never reach the trail.
	c.do("POST", "/v1/secrets", `{"name":"k","type":"password","value":"Hunter2hunter!@"}`)
	_, out = c.do("GET", "/v1/secrets/audits", "")
	if raw := fmt.Sprint(out); strings.Contains(raw, "Hunter2hunter") {
		t.Fatalf("secret leaked into audit trail: %s", raw)
	}
	if count("/v1/secrets/audits") != 1 {
		t.Fatal("secret create not audited")
	}

	// Instance, action, assignment, snapshot, cancel.
	_, in := c.do("POST", "/v1/compute/instances", `{"period":1}`)
	iid := fmt.Sprintf("%.0f", first(in)["instanceId"])
	c.do("POST", "/v1/compute/instances/"+iid+"/actions/stop", "")
	c.do("POST", "/v1/tags/"+tid+"/assignments/instance/"+iid, "")
	c.do("POST", "/v1/compute/instances/"+iid+"/snapshots", `{"name":"s1"}`)
	if count("/v1/compute/instances/actions/audits?instanceId="+iid) != 1 {
		t.Fatal("action not audited")
	}
	_, out = c.do("GET", "/v1/compute/instances/actions/audits?instanceId="+iid, "")
	change := first(out)["changes"].(map[string]any)["new"].(map[string]any)
	if change["instanceAction"] != "stop" || change["instanceId"] != iid {
		t.Fatalf("action audit changes: %v", change)
	}
	if count("/v1/tags/assignments/audits?resourceId="+iid) != 1 {
		t.Fatal("assignment not audited")
	}
	_, out = c.do("GET", "/v1/compute/snapshots/audits?instanceId="+iid, "")
	if len(out["data"].([]any)) != 1 || first(out)["snapshotId"] == nil || first(out)["action"] != "CREATED" {
		t.Fatalf("snapshot audit: %v", out)
	}
	c.do("POST", "/v1/compute/instances/"+iid+"/cancel", `{}`)
	_, out = c.do("GET", "/v1/compute/instances/audits?instanceId="+iid, "")
	if len(out["data"].([]any)) != 2 || first(out)["action"] != "DELETED" {
		t.Fatalf("instance audits: %v", out)
	}
	c.do("DELETE", "/v1/tags/"+tid, "")
	_, out = c.do("GET", "/v1/tags/audits?tagId="+tid, "")
	if first(out)["action"] != "DELETED" || len(out["data"].([]any)) != 3 {
		t.Fatalf("tag delete audit: %v", out)
	}
}

func TestDataCentersAndImageTags(t *testing.T) {
	cfg := config.Config{TenantID: "DE", CustomerID: "1"}
	h, err := server.New(cfg, store.NewMemory(), []server.Service{images.New(), datacenters.New()})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	c := &client{t: t, ts: ts, token: tokenFor(t, ts.URL)}

	code, out := c.do("GET", "/v1/data-centers?size=50", "")
	if code != 200 || len(out["data"].([]any)) != 15 {
		t.Fatalf("data centers: %d %v", code, out)
	}
	dc := first(out)
	for _, k := range []string{"name", "slug", "capabilities", "s3Url", "regionName", "regionSlug"} {
		if dc[k] == nil {
			t.Fatalf("data center lacks %s: %v", k, dc)
		}
	}
	if _, out = c.do("GET", "/v1/data-centers?regionSlug=EU", ""); len(out["data"].([]any)) != 4 {
		t.Fatalf("regionSlug filter: %v", out)
	}
	_, out = c.do("GET", "/v1/compute/images", "")
	if tags, ok := first(out)["tags"].([]any); !ok || len(tags) != 0 {
		t.Fatalf("image should carry an empty tags array: %v", first(out))
	}
}

func TestPrivateNetworkLifecycle(t *testing.T) {
	c, drv := newP4(t, 0)
	_, out := c.do("POST", "/v1/private-networks", `{"name":"first"}`)
	p1 := fmt.Sprintf("/v1/private-networks/%.0f", first(out)["privateNetworkId"])
	_, out = c.do("POST", "/v1/private-networks", `{"name":"second"}`)
	p2 := fmt.Sprintf("/v1/private-networks/%.0f", first(out)["privateNetworkId"])

	iid, ipath := c.newInstance(`{"period":1}`)
	in := fmt.Sprintf("/instances/%.0f", iid)

	// The add-on is required before joining.
	if code, _ := c.do("POST", p1+in, ""); code != 402 {
		t.Fatalf("assign without add-on: %d", code)
	}
	if code, _ := c.do("POST", fmt.Sprintf("/v1/compute/instances/%.0f/upgrade", iid), `{"privateNetworking":{}}`); code != 200 {
		t.Fatalf("enable add-on: %d", code)
	}

	// The first network requires a reinstall.
	if code, _ := c.do("POST", p1+in, ""); code != 201 {
		t.Fatalf("assign first: %d", code)
	}
	statusOf := func(path string) string {
		_, o := c.do("GET", path, "")
		insts := first(o)["instances"].([]any)
		if len(insts) != 1 {
			t.Fatalf("%s members: %v", path, insts)
		}
		return insts[0].(map[string]any)["status"].(string)
	}
	if st := statusOf(p1); st != "reinstall" {
		t.Fatalf("first membership = %q, want reinstall", st)
	}
	if drv.has(fmt.Sprintf("attach:%.0f:10001", iid)) {
		t.Fatalf("first network attached before reinstall: %v", drv.calls)
	}
	// A restart alone must not satisfy the reinstall requirement.
	if code, _ := c.do("POST", ipath+"/actions/restart", ""); code != 201 {
		t.Fatalf("restart: %d", code)
	}
	if st := statusOf(p1); st != "reinstall" {
		t.Fatalf("restart changed first membership to %q", st)
	}
	// Reinstall activates it.
	if code, _ := c.do("PUT", ipath, `{"imageId":"d64d5c6c-9dda-4e38-8174-0ee282474d8a"}`); code != 200 {
		t.Fatalf("reinstall: %d", code)
	}
	if st := statusOf(p1); st != "ok" {
		t.Fatalf("first membership after reinstall = %q", st)
	}
	// A second network reports ok immediately, but its NIC only appears after
	// the next restart (the live API hides this pending state).
	if code, _ := c.do("POST", p2+in, ""); code != 201 {
		t.Fatalf("assign second: %d", code)
	}
	if st := statusOf(p2); st != "ok" {
		t.Fatalf("second membership = %q, want ok", st)
	}
	if drv.has(fmt.Sprintf("attach:%.0f:10002", iid)) {
		t.Fatalf("second network attached before restart: %v", drv.calls)
	}
	if code, _ := c.do("POST", ipath+"/actions/restart", ""); code != 201 {
		t.Fatalf("restart second: %d", code)
	}
	if !drv.has(fmt.Sprintf("attach:%.0f:10002", iid)) {
		t.Fatalf("second network not attached after restart: %v", drv.calls)
	}
	if st := statusOf(p2); st != "ok" {
		t.Fatalf("second membership after restart = %q", st)
	}
	// The member exposes every private IP the instance owns, like the live API.
	_, o := c.do("GET", p2, "")
	v4 := first(o)["instances"].([]any)[0].(map[string]any)["privateIpConfig"].(map[string]any)["v4"].([]any)
	if len(v4) != 2 || v4[0].(map[string]any)["ip"] != "10.0.0.1" || v4[1].(map[string]any)["ip"] != "10.0.4.1" {
		t.Fatalf("multi-network private ips: %v", v4)
	}
	_, o = c.do("GET", p1, "")
	if n := len(first(o)["instances"].([]any)[0].(map[string]any)["privateIpConfig"].(map[string]any)["v4"].([]any)); n != 2 {
		t.Fatalf("first network should list both IPs, got %d", n)
	}
}
