package server_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stefansaftic/contalocal/internal/config"
	"github.com/stefansaftic/contalocal/internal/runtime"
	"github.com/stefansaftic/contalocal/internal/server"
	"github.com/stefansaftic/contalocal/internal/services/datacenters"
	"github.com/stefansaftic/contalocal/internal/services/firewalls"
	"github.com/stefansaftic/contalocal/internal/services/iam"
	"github.com/stefansaftic/contalocal/internal/services/images"
	"github.com/stefansaftic/contalocal/internal/services/instances"
	"github.com/stefansaftic/contalocal/internal/services/secrets"
	"github.com/stefansaftic/contalocal/internal/services/tags"
	"github.com/stefansaftic/contalocal/internal/store"
)

func parityClient(t *testing.T) *client {
	t.Helper()
	cfg := config.Config{
		TenantID: "DE", CustomerID: "1", APIUser: "owner@example.com",
		ClientID: "cid", ClientSecret: "csecret",
	}
	inst := instances.New(runtime.Noop{})
	h, err := server.New(cfg, store.NewMemory(), []server.Service{
		tags.New(), secrets.New(), images.New(), inst, firewalls.New(),
		datacenters.New(), iam.NewUsers(), iam.NewRoles(),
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

func TestParityListEnvelope(t *testing.T) {
	c := parityClient(t)

	code, out := c.do("GET", "/v1/tags", "")
	if code != 200 {
		t.Fatalf("tags: %d", code)
	}
	pg := out["_pagination"].(map[string]any)
	if pg["totalElements"] != float64(0) || pg["totalPages"] != float64(0) {
		t.Fatalf("empty pagination: %v", pg)
	}
	links := out["_links"].(map[string]any)
	for _, k := range []string{"self", "first", "previous", "next", "last"} {
		if _, ok := links[k]; !ok {
			t.Fatalf("missing link %q: %v", k, links)
		}
	}
	if links["self"] != "/v1/tags" || links["first"] != "/v1/tags?size=10" || links["last"] != "" {
		t.Fatalf("links: %v", links)
	}

	_, out = c.do("GET", "/v1/tags?size=200", "")
	pg = out["_pagination"].(map[string]any)
	if pg["size"] != float64(100) {
		t.Fatalf("size should be clamped to 100: %v", pg)
	}
	if links := out["_links"].(map[string]any); links["self"] != "/v1/tags" || links["first"] != "/v1/tags?size=100" {
		t.Fatalf("clamped links: %v", links)
	}

	_, out = c.do("GET", "/v1/tags?size=0", "")
	pg = out["_pagination"].(map[string]any)
	if pg["size"] != float64(10) || pg["totalPages"] == nil {
		t.Fatalf("size=0 should use the default page size: %v", pg)
	}

	for _, tc := range []struct {
		path string
		msg  any
	}{
		{"/v1/tags?size=-1", []any{"size must not be less than 0"}},
		{"/v1/tags?page=0", []any{"page must not be less than 1"}},
		{"/v1/tags?orderBy=name:XYZ", []any{"Order by (name:XYZ) invalid format. It should be <field_name>:<asc/desc>"}},
	} {
		code, out = c.do("GET", tc.path, "")
		if code != 400 {
			t.Fatalf("%s: %d", tc.path, code)
		}
		got, _ := json.Marshal(out["message"])
		want, _ := json.Marshal(tc.msg)
		if string(got) != string(want) {
			t.Fatalf("%s: message %s, want %s", tc.path, got, want)
		}
	}

	// The error envelope has no "error" field.
	req, _ := http.NewRequest("GET", c.ts.URL+"/v1/tags", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	if resp.StatusCode != 401 || body["message"] != "Unauthorized" {
		t.Fatalf("unauthorized: %d %s", resp.StatusCode, raw)
	}
	if _, has := body["error"]; has {
		t.Fatalf("error field should be absent: %s", raw)
	}

	req, _ = http.NewRequest("GET", c.ts.URL+"/v1/tags", nil)
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("x-request-id", "bad")
	resp2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	raw2, _ := io.ReadAll(resp2.Body)
	_ = json.Unmarshal(raw2, &body)
	if resp2.StatusCode != 400 || body["message"] != "Bad Request x-request-id header not valid, please provide valid uuid4 for x-request-id" {
		t.Fatalf("bad request id: %d %s", resp2.StatusCode, raw2)
	}
}

func TestParityCatalog(t *testing.T) {
	c := parityClient(t)

	for _, tc := range []struct {
		path  string
		total float64
	}{
		{"/v1/compute/images", 48},
		{"/v1/data-centers", 15},
		{"/v1/roles", 7},
		{"/v1/firewalls/preset-rules", 34},
		{"/v1/roles/api-permissions", 141},
	} {
		code, out := c.do("GET", tc.path, "")
		if code != 200 {
			t.Fatalf("%s: %d", tc.path, code)
		}
		pg := out["_pagination"].(map[string]any)
		if pg["totalElements"] != tc.total {
			t.Fatalf("%s: totalElements=%v, want %v", tc.path, pg["totalElements"], tc.total)
		}
	}

	if code, _ := c.do("GET", "/v1/compute/images/db1409d2-ed92-4f2f-978e-7b2fa4a1ec90", ""); code != 404 {
		t.Fatalf("legacy cntb image should be gone: %d", code)
	}

	_, out := c.do("GET", "/v1/compute/images?size=100", "")
	seen := map[string]string{}
	for _, d := range out["data"].([]any) {
		m := d.(map[string]any)
		seen[m["imageId"].(string)] = m["name"].(string)
	}
	if seen["afecbb85-e2fc-46f0-9684-b46b1faf00bb"] != "ubuntu-22.04" {
		t.Fatalf("default image id should be ubuntu-22.04: %v", seen["afecbb85-e2fc-46f0-9684-b46b1faf00bb"])
	}
	if len(seen) != 48 {
		t.Fatalf("image list should not include the legacy alias: %d", len(seen))
	}
}

func TestParityObjectShapes(t *testing.T) {
	c := parityClient(t)

	code, out := c.do("POST", "/v1/tags", `{"name":"web","color":"#0A78C3","description":"d"}`)
	if code != 201 {
		t.Fatalf("tag create: %d %v", code, out)
	}
	tag := first(out)
	if len(tag) != 3 || tag["tagId"] == nil {
		t.Fatalf("tag create should return only ids: %v", tag)
	}
	tagID := fmt.Sprintf("%.0f", tag["tagId"])
	code, out = c.do("PATCH", "/v1/tags/"+tagID, `{"description":"u"}`)
	if code != 200 || out["data"] != nil || out["_links"] == nil {
		t.Fatalf("tag patch: %d %v", code, out)
	}

	code, out = c.do("POST", "/v1/secrets", `{"name":"s","type":"password","value":"Parity1!!"}`)
	if code != 201 {
		t.Fatalf("secret create: %d %v", code, out)
	}
	sec := first(out)
	if _, has := sec["value"]; has || sec["updatedAt"] != nil {
		t.Fatalf("secret create should omit value and null updatedAt: %v", sec)
	}
	if out["_links"].(map[string]any)["self"] != "/v1/secrets" {
		t.Fatalf("secret create self link: %v", out["_links"])
	}
	secretID := fmt.Sprintf("%.0f", sec["secretId"])
	_, out = c.do("GET", "/v1/secrets/"+secretID, "")
	if first(out)["value"] != "Parity1!!" {
		t.Fatalf("secret get should include value: %v", out)
	}
	code, out = c.do("PATCH", "/v1/secrets/"+secretID, `{"value":"Parity2!!"}`)
	if code != 200 || out["data"] != nil {
		t.Fatalf("secret patch: %d %v", code, out)
	}

	rule := `{"protocol":"tcp","destPorts":["22"],"srcCidr":{"ipv4":["0.0.0.0/0"],"ipv6":[]},"action":"accept","status":"active","displayName":"Allow SSH"}`
	code, out = c.do("POST", "/v1/firewalls", `{"name":"fw","status":"active","rules":{"inbound":[`+rule+`]}}`)
	if code != 201 {
		t.Fatalf("firewall create: %d %v", code, out)
	}
	rules := first(out)["rules"].(map[string]any)["inbound"].([]any)
	if len(rules) != 2 || rules[1].(map[string]any)["displayName"] != "Block all traffic" {
		t.Fatalf("firewall should append the default block rule: %v", rules)
	}
	code, _ = c.do("POST", "/v1/firewalls", `{"name":"bad","status":"active","rules":{"inbound":[{"protocol":"tcp","destPorts":["22"],"srcCidr":{"ipv4":[],"ipv6":[]},"action":"accept","status":"active"}]}}`)
	if code != 400 {
		t.Fatalf("firewall empty CIDR should be rejected: %d", code)
	}

	code, out = c.do("POST", "/v1/roles", `{"name":"r","admin":false,"accessAllResources":true,"permissions":[]}`)
	if code != 201 {
		t.Fatalf("role create: %d %v", code, out)
	}
	roleID := fmt.Sprintf("%.0f", first(out)["roleId"])
	_, out = c.do("GET", "/v1/roles/"+roleID, "")
	if _, has := first(out)["permissions"]; has {
		t.Fatalf("empty permissions should be omitted: %v", first(out))
	}
}

func TestParityCustomImage(t *testing.T) {
	c := parityClient(t)
	code, out := c.do("POST", "/v1/compute/images", `{"name":"cirros","description":"d","url":"https://example.com/cirros.qcow2","osType":"Linux","version":"0.6.2"}`)
	if code != 201 {
		t.Fatalf("image create: %d %v", code, out)
	}
	id := first(out)["imageId"].(string)
	_, out = c.do("GET", "/v1/compute/images/"+id, "")
	img := first(out)
	if img["status"] != "downloaded" || img["standardImage"] != false || img["format"] != "qcow2" || img["sizeMb"] != float64(0) {
		t.Fatalf("custom image shape: %v", img)
	}
	if v, has := img["errorMessage"]; !has || v != nil {
		t.Fatalf("custom image errorMessage should be null: %v", img)
	}
	_, out = c.do("GET", "/v1/compute/images/stats", "")
	stats := first(out)
	if stats["totalSizeMb"] != float64(25600) || stats["freeSizeMb"] != float64(25600) || stats["currentImagesCount"] != float64(1) {
		t.Fatalf("image stats: %v", stats)
	}
	if code, _ = c.do("DELETE", "/v1/compute/images/"+id, ""); code != 204 {
		t.Fatalf("image delete: %d", code)
	}
}

func TestParityInstanceShape(t *testing.T) {
	c := parityClient(t)
	code, out := c.do("POST", "/v1/compute/instances", `{"imageId":"afecbb85-e2fc-46f0-9684-b46b1faf00bb","productId":"V153","period":1}`)
	if code != 201 {
		t.Fatalf("instance create: %d %v", code, out)
	}
	id := fmt.Sprintf("%.0f", first(out)["instanceId"])
	_, out = c.do("GET", "/v1/compute/instances/"+id, "")
	ins := first(out)
	for _, k := range []string{"gpuVendor", "gpuModel", "cancelDate", "applicationId"} {
		if v, has := ins[k]; !has || v != nil {
			t.Fatalf("instance should have null %s: %v", k, ins)
		}
	}
	if _, has := ins["errorMessage"]; has {
		t.Fatalf("running instance should omit errorMessage: %v", ins)
	}
	if ins["displayName"] != "" || ins["productName"] != "Cloud VPS 4 (2026)" {
		t.Fatalf("instance defaults: %v", ins)
	}
	if ins["name"] != "vmd1" {
		t.Fatalf("instance name = %v, want vmd1", ins["name"])
	}
	code, out = c.do("GET", "/v1/compute/instances/"+id+"/products/available", "")
	if code != 200 || len(out["data"].([]any)) != 0 {
		t.Fatalf("available products: %d %v", code, out)
	}
	code, _ = c.do("GET", "/v1/compute/instances/"+id+"/regionChange/check", "")
	if code != 204 {
		t.Fatalf("region check: %d", code)
	}
}
