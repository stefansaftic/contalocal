package server_test

import (
	"fmt"
	"net"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stefansaftic/contalocal/internal/config"
	"github.com/stefansaftic/contalocal/internal/runtime"
	"github.com/stefansaftic/contalocal/internal/server"
	"github.com/stefansaftic/contalocal/internal/services/dns"
	"github.com/stefansaftic/contalocal/internal/services/images"
	"github.com/stefansaftic/contalocal/internal/services/instances"
	"github.com/stefansaftic/contalocal/internal/store"
)

func newDNSClient(t *testing.T) *client {
	t.Helper()
	return newDNSClientWithConfig(t, config.Config{TenantID: "DE", CustomerID: "1"})
}

func newDNSClientWithConfig(t *testing.T, cfg config.Config) *client {
	t.Helper()
	h, err := server.New(cfg, store.NewMemory(), []server.Service{
		images.New(), instances.New(runtime.Noop{}), dns.New(),
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	c := &client{t: t, ts: ts}
	c.token = tokenFor(t, ts.URL)
	return c
}

func createDNSInstance(t *testing.T, c *client) (string, map[string]any) {
	t.Helper()
	code, out := c.do("POST", "/v1/compute/instances",
		`{"imageId":"afecbb85-e2fc-46f0-9684-b46b1faf00bb","productId":"V153","period":1}`)
	if code != 201 {
		t.Fatalf("create instance: %d %v", code, out)
	}
	id := fmt.Sprintf("%.0f", first(out)["instanceId"])
	_, out = c.do("GET", "/v1/compute/instances/"+id, "")
	return id, first(out)
}

func ptrs(t *testing.T, c *client, query string) []map[string]any {
	t.Helper()
	code, out := c.do("GET", "/v1/dns/ptrs"+query, "")
	if code != 200 {
		t.Fatalf("list PTRs: %d %v", code, out)
	}
	raw := out["data"].([]any)
	res := make([]map[string]any, 0, len(raw))
	for _, v := range raw {
		res = append(res, v.(map[string]any))
	}
	return res
}

func TestDNSInstanceNameAndPTRs(t *testing.T) {
	c := newDNSClient(t)
	_, ins := createDNSInstance(t, c)
	if got := ins["name"].(string); !strings.HasPrefix(got, "vmd") || strings.Contains(got, "-") {
		t.Fatalf("instance name = %q", got)
	}
	name := ins["name"].(string)
	if name != "vmd1" {
		t.Fatalf("first instance name = %q, want vmd1", name)
	}

	recs := ptrs(t, c, "")
	if len(recs) != 2 {
		t.Fatalf("expected a v4 and a v6 PTR, got %v", recs)
	}
	seen := map[string]bool{}
	for _, r := range recs {
		if r["ptr"] != name+".contalocal.internal" || r["ttl"].(float64) != 86400 {
			t.Fatalf("PTR defaults: %v", r)
		}
		seen[r["ip"].(string)] = true
	}
	ipc := ins["ipConfig"].(map[string]any)
	v4 := ipc["v4"].(map[string]any)["ip"].(string)
	if !seen[v4] {
		t.Fatalf("no v4 PTR for %s: %v", v4, recs)
	}
	// PTR records render IPv6 in the API's expanded form, so compare parsed.
	v6 := ipc["v6"].(map[string]any)["ip"].(string)
	found := false
	for ip := range seen {
		found = found || (net.ParseIP(ip) != nil && net.ParseIP(ip).Equal(net.ParseIP(v6)))
	}
	if !found {
		t.Fatalf("no v6 PTR for %s: %v", v6, recs)
	}

	// Filters match the real API: ips, search, customerId and tenantId.
	if got := ptrs(t, c, "?ips="+v4); len(got) != 1 || got[0]["ip"] != v4 {
		t.Fatalf("ips filter: %v", got)
	}
	if got := ptrs(t, c, "?search=vmd1"); len(got) != 2 {
		t.Fatalf("search filter: %v", got)
	}
	if got := ptrs(t, c, "?customerId=1"); len(got) != 2 {
		t.Fatalf("customer filter: %v", got)
	}
	if got := ptrs(t, c, "?size=1"); len(got) != 1 {
		t.Fatalf("size: %v", got)
	}
	code, out := c.do("GET", "/v1/dns/ptrs", "")
	if pg := out["_pagination"].(map[string]any); code != 200 || pg["size"].(float64) != 100 {
		t.Fatalf("PTR list should default to size 100: %v", pg)
	}
}

func TestDNSUsesConfiguredInstanceDomain(t *testing.T) {
	c := newDNSClientWithConfig(t, config.Config{
		TenantID: "DE", CustomerID: "1", InstanceDomain: "example.test",
	})
	_, ins := createDNSInstance(t, c)
	if ins["name"] != "vmd1" {
		t.Fatalf("name: %v", ins["name"])
	}
	recs := ptrs(t, c, "")
	if len(recs) != 2 {
		t.Fatalf("PTRs: %v", recs)
	}
	for _, r := range recs {
		if r["ptr"] != "vmd1.example.test" {
			t.Fatalf("PTR domain not applied: %v", r)
		}
	}
}

func TestDNSPTRCRUDAndInstanceCleanup(t *testing.T) {
	c := newDNSClient(t)
	id, ins := createDNSInstance(t, c)
	ipc := ins["ipConfig"].(map[string]any)
	v4 := ipc["v4"].(map[string]any)["ip"].(string)
	v6 := ipc["v6"].(map[string]any)["ip"].(string)

	code, out := c.do("GET", "/v1/dns/ptrs/"+v4, "")
	if code != 200 || first(out)["ptr"] != "vmd1.contalocal.internal" {
		t.Fatalf("get PTR: %d %v", code, out)
	}
	if code, out := c.do("GET", "/v1/dns/ptrs/"+v6, ""); code != 200 || first(out)["ptr"] != "vmd1.contalocal.internal" {
		t.Fatalf("get v6 PTR: %d %v", code, out)
	}
	if code, _ := c.do("GET", "/v1/dns/ptrs/192.0.2.5", ""); code != 404 {
		t.Fatalf("missing PTR: %d", code)
	}

	// IPv4 PTRs cannot be created through the API.
	code, out = c.do("POST", "/v1/dns/ptrs", `{"ip":"192.0.2.5","ptr":"x.example.com","ttl":86400}`)
	if code != 400 || !isMessage(out, "Please enter a valid IP v6 address") {
		t.Fatalf("create IPv4 PTR: %d %v", code, out)
	}
	code, out = c.do("POST", "/v1/dns/ptrs", `{"ip":"`+v6+`","ptr":"not a hostname","ttl":86400}`)
	if code != 400 || !isMessage(out, "Please enter a valid domain for PTR") {
		t.Fatalf("create bad PTR: %d %v", code, out)
	}

	// Updating the IPv6 record, then deleting it, works.
	code, out = c.do("PUT", "/v1/dns/ptrs/"+v6, `{"ptr":"custom.example.com"}`)
	if code != 204 {
		t.Fatalf("update PTR: %d %v", code, out)
	}
	if _, out := c.do("GET", "/v1/dns/ptrs/"+v6, ""); first(out)["ptr"] != "custom.example.com" {
		t.Fatalf("updated PTR: %v", out)
	}
	if code, _ := c.do("DELETE", "/v1/dns/ptrs/"+v6, ""); code != 204 {
		t.Fatalf("delete PTR: %d", code)
	}
	if code, _ := c.do("GET", "/v1/dns/ptrs/"+v6, ""); code != 404 {
		t.Fatalf("deleted PTR still present: %d", code)
	}
	// IPv4 PTRs cannot be deleted and stay in place.
	if code, out := c.do("DELETE", "/v1/dns/ptrs/"+v4, ""); code != 400 || !isMessage(out, "Please enter a valid IP v6 address") {
		t.Fatalf("delete IPv4 PTR: %d %v", code, out)
	}
	if got := ptrs(t, c, ""); len(got) != 1 || got[0]["ip"] != v4 {
		t.Fatalf("IPv4 PTR should remain: %v", got)
	}

	// Cancelling the instance releases its remaining PTR.
	if code, _ := c.do("POST", "/v1/compute/instances/"+id+"/cancel", ""); code != 201 {
		t.Fatalf("cancel: %d", code)
	}
	if got := ptrs(t, c, ""); len(got) != 0 {
		t.Fatalf("PTRs should be gone after cancel: %v", got)
	}
}

func TestDNSPTRCreateUpdatesRecord(t *testing.T) {
	c := newDNSClient(t)
	_, ins := createDNSInstance(t, c)
	v6 := ins["ipConfig"].(map[string]any)["v6"].(map[string]any)["ip"].(string)
	code, out := c.do("POST", "/v1/dns/ptrs", `{"ip":"`+v6+`","ptr":"extra.example.com","ttl":3600}`)
	if code != 201 || first(out)["ptr"] != "extra.example.com" || first(out)["ttl"].(float64) != 3600 {
		t.Fatalf("create PTR: %d %v", code, out)
	}
	if _, out := c.do("GET", "/v1/dns/ptrs/"+v6, ""); first(out)["ptr"] != "extra.example.com" {
		t.Fatalf("create did not store canonical IP: %v", out)
	}
}

func isMessage(out map[string]any, want string) bool {
	raw, ok := out["message"].([]any)
	if !ok {
		return false
	}
	for _, v := range raw {
		if v == want {
			return true
		}
	}
	return false
}
