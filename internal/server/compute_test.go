package server_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stefansaftic/contalocal/internal/config"
	"github.com/stefansaftic/contalocal/internal/runtime"
	"github.com/stefansaftic/contalocal/internal/server"
	"github.com/stefansaftic/contalocal/internal/services/images"
	"github.com/stefansaftic/contalocal/internal/services/instances"
	"github.com/stefansaftic/contalocal/internal/services/secrets"
	"github.com/stefansaftic/contalocal/internal/services/tags"
	"github.com/stefansaftic/contalocal/internal/store"

	"net/http/httptest"
)

func newComputeClient(t *testing.T, latency time.Duration) *client {
	t.Helper()
	cfg := config.Config{TenantID: "DE", CustomerID: "1", Latency: latency}
	h, err := server.New(cfg, store.NewMemory(), []server.Service{
		tags.New(), secrets.New(), images.New(), instances.New(runtime.Noop{}),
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

func first(out map[string]any) map[string]any { return out["data"].([]any)[0].(map[string]any) }

func (c *client) status(id any) string {
	_, out := c.do("GET", fmt.Sprintf("/v1/compute/instances/%.0f", id), "")
	return first(out)["status"].(string)
}

func (c *client) waitStatus(id any, want string) {
	c.t.Helper()
	for i := 0; i < 100; i++ {
		if c.status(id) == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	c.t.Fatalf("instance %v never reached %q (now %q)", id, want, c.status(id))
}

func TestImages(t *testing.T) {
	c := newComputeClient(t, 0)
	code, out := c.do("GET", "/v1/compute/images?standardImage=true", "")
	if code != 200 || out["_pagination"].(map[string]any)["totalElements"].(float64) < 3 {
		t.Fatalf("standard images: %d %v", code, out)
	}
	if code, _ = c.do("DELETE", "/v1/compute/images/afecbb85-e2fc-46f0-9684-b46b1faf00bb", ""); code != 403 {
		t.Fatalf("delete standard: %d", code)
	}
	if code, _ = c.do("POST", "/v1/compute/images", `{"name":"x","url":"ftp://a/b","osType":"Linux","version":"1"}`); code != 400 {
		t.Fatalf("bad url: %d", code)
	}
	code, out = c.do("POST", "/v1/compute/images", `{"name":"mine","url":"https://example.com/a.iso","osType":"Linux","version":"1"}`)
	if code != 201 {
		t.Fatalf("create: %d %v", code, out)
	}
	id := first(out)["imageId"].(string)
	if code, _ = c.do("POST", "/v1/compute/images", `{"name":"mine","url":"https://example.com/a.iso","osType":"Linux","version":"1"}`); code != 409 {
		t.Fatalf("dup name: %d", code)
	}
	_, out = c.do("GET", "/v1/compute/images/"+id, "")
	if g := first(out); g["format"] != "iso" || g["standardImage"] != false {
		t.Fatalf("image: %v", g)
	}
	if code, _ = c.do("PATCH", "/v1/compute/images/"+id, `{"description":"d"}`); code != 200 {
		t.Fatalf("patch: %d", code)
	}
	_, out = c.do("GET", "/v1/compute/images/stats", "")
	if first(out)["currentImagesCount"] != float64(1) {
		t.Fatalf("stats: %v", out)
	}
	if code, _ = c.do("DELETE", "/v1/compute/images/"+id, ""); code != 204 {
		t.Fatalf("delete: %d", code)
	}
}

func TestInstanceLifecycleInstant(t *testing.T) {
	c := newComputeClient(t, 0)
	if code, _ := c.do("POST", "/v1/compute/instances", `{}`); code != 400 {
		t.Fatalf("missing period: %d", code)
	}
	if code, _ := c.do("POST", "/v1/compute/instances", `{"period":1,"imageId":"nope"}`); code != 400 {
		t.Fatalf("bad image: %d", code)
	}
	if code, _ := c.do("POST", "/v1/compute/instances", `{"period":1,"sshKeys":[99]}`); code != 400 {
		t.Fatalf("missing ssh secret: %d", code)
	}
	_, _ = c.do("POST", "/v1/secrets", `{"name":"k","type":"ssh","value":"ssh-ed25519 AAAA test"}`)
	_, _ = c.do("POST", "/v1/secrets", `{"name":"p","type":"password","value":"Abcdef1!@x"}`)

	code, out := c.do("POST", "/v1/compute/instances",
		`{"period":1,"displayName":"web","sshKeys":[1],"rootPassword":2,"defaultUser":"root"}`)
	if code != 201 {
		t.Fatalf("create: %d %v", code, out)
	}
	cr := first(out)
	if cr["status"] != "provisioning" {
		t.Fatalf("create status = %v", cr["status"])
	}
	id := cr["instanceId"]

	// instant latency: already settled
	_, out = c.do("GET", fmt.Sprintf("/v1/compute/instances/%.0f", id), "")
	inst := first(out)
	if inst["status"] != "running" || inst["displayName"] != "web" || inst["defaultUser"] != "root" {
		t.Fatalf("instance: %v", inst)
	}
	for k := range inst {
		if k[0] == '_' {
			t.Fatalf("internal field leaked: %s", k)
		}
	}
	ip := inst["ipConfig"].(map[string]any)["v4"].(map[string]any)["ip"]
	if ip == "" || inst["macAddress"] == "" {
		t.Fatalf("network fields: %v", inst)
	}

	path := fmt.Sprintf("/v1/compute/instances/%.0f", id)
	act := func(a string) int { code, _ := c.do("POST", path+"/actions/"+a, ""); return code }
	if act("start") != 400 {
		t.Fatal("start on running should be 400")
	}
	if act("stop") != 201 || c.status(id) != "stopped" {
		t.Fatalf("stop -> %s", c.status(id))
	}
	// The live API starts a stopped instance on restart.
	if act("restart") != 201 || c.status(id) != "running" {
		t.Fatalf("restart on stopped -> %s", c.status(id))
	}
	if act("start") != 400 {
		t.Fatal("second start on running should be 400")
	}
	if act("stop") != 201 || c.status(id) != "stopped" {
		t.Fatalf("stop -> %s", c.status(id))
	}
	if act("start") != 201 || c.status(id) != "running" {
		t.Fatalf("start -> %s", c.status(id))
	}
	if act("rescue") != 201 || c.status(id) != "rescue" {
		t.Fatalf("rescue -> %s", c.status(id))
	}
	if act("shutdown") != 201 || c.status(id) != "stopped" {
		t.Fatalf("shutdown -> %s", c.status(id))
	}
	if act("resetPassword") != 201 || c.status(id) != "running" {
		t.Fatalf("resetPassword -> %s", c.status(id))
	}
	code, out = c.do("POST", path+"/actions/restart", "")
	if code != 201 || first(out)["action"] != "restart" {
		t.Fatalf("restart: %d %v", code, out)
	}

	// reinstall onto another image
	code, _ = c.do("PUT", path, `{"imageId":"d64d5c6c-9dda-4e38-8174-0ee282474d8a"}`)
	if code != 200 {
		t.Fatalf("reinstall: %d", code)
	}
	_, out = c.do("GET", path, "")
	if g := first(out); g["imageId"] != "d64d5c6c-9dda-4e38-8174-0ee282474d8a" || g["status"] != "running" {
		t.Fatalf("after reinstall: %v", g)
	}

	// patch + list filters
	if code, _ = c.do("PATCH", path, `{"displayName":"renamed"}`); code != 200 {
		t.Fatalf("patch: %d", code)
	}
	_, out = c.do("GET", "/v1/compute/instances?status=running&search=renam", "")
	if out["_pagination"].(map[string]any)["totalElements"] != float64(1) {
		t.Fatalf("filter: %v", out)
	}
	_, out = c.do("GET", "/v1/compute/instances?status=stopped", "")
	if out["_pagination"].(map[string]any)["totalElements"] != float64(0) {
		t.Fatalf("filter stopped: %v", out)
	}

	// cancel removes it (default cancelDate = today)
	if code, _ = c.do("POST", path+"/cancel", ""); code != 201 {
		t.Fatalf("cancel: %d", code)
	}
	if code, _ = c.do("GET", path, ""); code != 404 {
		t.Fatalf("after cancel: %d", code)
	}
}

func TestInstanceCancelFutureKeepsInstance(t *testing.T) {
	c := newComputeClient(t, 0)
	_, out := c.do("POST", "/v1/compute/instances", `{"period":1}`)
	id := first(out)["instanceId"]
	path := fmt.Sprintf("/v1/compute/instances/%.0f", id)
	code, out := c.do("POST", path+"/cancel", `{"cancelDate":"2999-01-31"}`)
	if code != 201 || first(out)["cancelDate"] != "2999-01-31" {
		t.Fatalf("cancel: %d %v", code, out)
	}
	_, out = c.do("GET", path, "")
	if first(out)["cancelDate"] != "2999-01-31" || first(out)["status"] != "running" {
		t.Fatalf("instance: %v", first(out))
	}
	if code, _ = c.do("POST", path+"/cancel", `{"cancelDate":"garbage"}`); code != 400 {
		t.Fatalf("bad date: %d", code)
	}
}

func TestInstanceAsyncTransitions(t *testing.T) {
	c := newComputeClient(t, 30*time.Millisecond)
	_, out := c.do("POST", "/v1/compute/instances", `{"period":1}`)
	id := first(out)["instanceId"]
	if s := c.status(id); s != "provisioning" {
		t.Fatalf("immediately after create: %s", s)
	}
	path := fmt.Sprintf("/v1/compute/instances/%.0f", id)
	if code, _ := c.do("POST", path+"/actions/stop", ""); code != 409 {
		t.Fatalf("stop while provisioning should conflict: %d", code)
	}
	// cosmetic patch while provisioning must not stall the transition
	if code, _ := c.do("PATCH", path, `{"displayName":"x"}`); code != 200 {
		t.Fatalf("patch: %d", code)
	}
	c.waitStatus(id, "installing")
	c.waitStatus(id, "running")
	if code, _ := c.do("POST", path+"/actions/stop", ""); code != 201 {
		t.Fatalf("stop: %d", code)
	}
	if s := c.status(id); s != "running" {
		t.Fatalf("stop applies after latency, got %s", s)
	}
	c.waitStatus(id, "stopped")
	if code, _ := c.do("POST", path+"/actions/resetPassword", ""); code != 201 {
		t.Fatal("resetPassword")
	}
	if s := c.status(id); s != "reset_password" {
		t.Fatalf("got %s", s)
	}
	c.waitStatus(id, "running")
}

func TestInstanceNotFound(t *testing.T) {
	c := newComputeClient(t, 0)
	for _, p := range []string{"/v1/compute/instances/1", "/v1/compute/instances/abc"} {
		if code, _ := c.do("GET", p, ""); code != 404 {
			t.Fatalf("%s: %d", p, code)
		}
	}
	if code, _ := c.do("POST", "/v1/compute/instances/1/actions/start", ""); code != 404 {
		t.Fatal("action on missing instance")
	}
	if code, out := c.do("GET", "/v1/compute/instances/1/products/available", ""); code != 404 {
		t.Fatalf("products/available: %d %v", code, out)
	}
}

func TestInstanceAddOnsAndUpgrade(t *testing.T) {
	c := newComputeClient(t, 0)
	// add-ons are {id:int, quantity:int} per the spec (clients parse ids as integers)
	_, out := c.do("POST", "/v1/compute/instances", `{"period":1,"addOns":{"backup":{}}}`)
	id := first(out)["instanceId"]
	path := fmt.Sprintf("/v1/compute/instances/%.0f", id)
	_, out = c.do("GET", path, "")
	ao := first(out)["addOns"].([]any)
	if len(ao) != 1 {
		t.Fatalf("addOns: %v", ao)
	}
	a := ao[0].(map[string]any)
	if _, isNum := a["id"].(float64); !isNum || a["quantity"] != float64(1) {
		t.Fatalf("add-on id must be numeric: %v", a)
	}

	if code, _ := c.do("POST", path+"/upgrade", `{}`); code != 400 {
		t.Fatalf("empty upgrade: %d", code)
	}
	if code, out := c.do("POST", path+"/upgrade", `{"offerId":203}`); code != 501 {
		t.Fatalf("product upgrade: %d %v", code, out)
	}
	// A request that includes an add-on the instance already has is rejected,
	// like the live API; add the missing one on its own instead.
	if code, out := c.do("POST", path+"/upgrade", `{"privateNetworking":{},"backup":{}}`); code != 409 {
		t.Fatalf("upgrade with existing add-on: %d %v", code, out)
	}
	if code, out := c.do("POST", path+"/upgrade", `{"privateNetworking":{}}`); code != 200 || first(out)["instanceId"] != id {
		t.Fatalf("upgrade: %d %v", code, out)
	}
	if code, _ := c.do("POST", path+"/upgrade", `{"privateNetworking":{}}`); code != 409 {
		t.Fatalf("re-adding an add-on should be 409, got %d", code)
	}
	_, out = c.do("GET", path, "")
	if n := len(first(out)["addOns"].([]any)); n != 2 {
		t.Fatalf("expected backup + privateNetworking, got %v", first(out)["addOns"])
	}
	if code, _ := c.do("POST", "/v1/compute/instances/1/upgrade", `{"backup":{}}`); code != 404 {
		t.Fatalf("unknown instance: %d", code)
	}
}

func TestInstanceOmitsEmptySSHKeys(t *testing.T) {
	c := newComputeClient(t, 0)
	_, out := c.do("POST", "/v1/compute/instances", `{"period":1}`)
	id := first(out)["instanceId"].(float64)
	_, out = c.do("GET", fmt.Sprintf("/v1/compute/instances/%.0f", id), "")
	if _, ok := first(out)["sshKeys"]; ok {
		t.Fatalf("sshKeys should be omitted when empty: %v", first(out))
	}
}

func TestCNTBDefaultImageRejected(t *testing.T) {
	// `cntb create instance` with no --imageId sends Ubuntu 20.04, but the
	// real API no longer knows that image. The emulator must reject it too.
	c := newComputeClient(t, 0)
	code, out := c.do("POST", "/v1/compute/instances",
		`{"imageId":"db1409d2-ed92-4f2f-978e-7b2fa4a1ec90","productId":"V153","period":1,"defaultUser":"admin"}`)
	if code != 400 {
		t.Fatalf("legacy cntb image should be rejected: %d %v", code, out)
	}
	if code, _ := c.do("GET", "/v1/compute/images/db1409d2-ed92-4f2f-978e-7b2fa4a1ec90", ""); code != 404 {
		t.Fatalf("legacy image get: %d", code)
	}
}

func TestAdminDeleteInstance(t *testing.T) {
	c := newComputeClient(t, 0)
	_, out := c.do("POST", "/v1/compute/instances", `{"period":1}`)
	path := fmt.Sprintf("/v1/compute/instances/%.0f", first(out)["instanceId"])
	req, _ := http.NewRequest("DELETE", c.ts.URL+"/_contalocal"+strings.TrimPrefix(path, "/v1/compute"), nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 204 {
		t.Fatalf("admin delete: %v %v", resp, err)
	}
	if code, _ := c.do("GET", path, ""); code != 404 {
		t.Fatalf("instance still there: %d", code)
	}
	req2, _ := http.NewRequest("DELETE", c.ts.URL+"/_contalocal/instances/1", nil)
	if resp, _ := http.DefaultClient.Do(req2); resp.StatusCode != 404 {
		t.Fatalf("unknown instance: %d", resp.StatusCode)
	}
}

func TestZeroSecretIDsMeanUnset(t *testing.T) {
	// The Terraform provider sends rootPassword/sshKeys 0 when none is configured.
	c := newComputeClient(t, 0)
	code, out := c.do("POST", "/v1/compute/instances", `{"period":1,"rootPassword":0,"sshKeys":[0]}`)
	if code != 201 {
		t.Fatalf("zero secret ids rejected: %d %v", code, out)
	}
	if code, _ := c.do("POST", "/v1/compute/instances", `{"period":1,"rootPassword":4242}`); code != 400 {
		t.Fatalf("unknown secret id should still be rejected: %d", code)
	}
}

func TestInstanceRegionChange(t *testing.T) {
	c := newComputeClient(t, 0)
	_, out := c.do("POST", "/v1/compute/instances", `{"period":1}`)
	id := first(out)["instanceId"]
	path := fmt.Sprintf("/v1/compute/instances/%.0f", id)

	if code, _ := c.do("POST", path+"/regionChange", `{}`); code != 400 {
		t.Fatalf("empty region change: %d", code)
	}
	if code, _ := c.do("POST", path+"/regionChange", `{"region":"EU"}`); code != 400 {
		t.Fatalf("missing method: %d", code)
	}
	if code, _ := c.do("POST", path+"/regionChange", `{"region":"MOON","method":"installation"}`); code != 400 {
		t.Fatalf("unknown region: %d", code)
	}
	code, out := c.do("POST", path+"/regionChange", `{"region":"US-central","method":"installation"}`)
	if code != 200 {
		t.Fatalf("region change: %d %v", code, out)
	}
	if first(out)["ticketNumber"] == nil {
		t.Fatalf("ticket number: %v", out)
	}
	if self := out["_links"].(map[string]any)["self"]; self != path+"/regionChange" {
		t.Fatalf("self link: %v", self)
	}

	_, out = c.do("GET", path, "")
	inst := first(out)
	if inst["region"] != "US-central" || inst["regionName"] != "United States (Central)" ||
		inst["dataCenter"] != "United States (Central) 1" {
		t.Fatalf("region not applied: %v", inst)
	}
	if code, _ := c.do("GET", path+"/regionChange/check", ""); code != 204 {
		t.Fatalf("region change check: %d", code)
	}
	if code, _ := c.do("POST", "/v1/compute/instances/1/regionChange",
		`{"region":"EU","method":"installation"}`); code != 404 {
		t.Fatalf("unknown instance: %d", code)
	}
}
