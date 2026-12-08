package server_test

import (
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/stefansaftic/contalocal/internal/audit"
	"github.com/stefansaftic/contalocal/internal/config"
	"github.com/stefansaftic/contalocal/internal/server"
	"github.com/stefansaftic/contalocal/internal/services/objectstorage"
	"github.com/stefansaftic/contalocal/internal/store"
)

func newObjectStorageClient(t *testing.T, cfg config.Config) *client {
	t.Helper()
	h, err := server.New(cfg, store.NewMemory(), []server.Service{
		objectstorage.New(), audit.New(),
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

func TestObjectStorageLifecycle(t *testing.T) {
	cfg := config.Config{
		TenantID: "DE", CustomerID: "54321", APIUser: "owner@example.com",
		S3URL: "http://127.0.0.1:7480", S3InternalURL: "http://host.docker.internal:7480",
		S3AccessKey: "test", S3SecretKey: "secret",
	}
	c := newObjectStorageClient(t, cfg)

	code, out := c.do("POST", "/v1/object-storages",
		`{"region":"EU","totalPurchasedSpaceTB":0.25}`)
	if code != 201 {
		t.Fatalf("create: %d %v", code, out)
	}
	obj := first(out)
	id := obj["objectStorageId"].(string)
	if len(id) != 36 || obj["dataCenter"] != "EU" || obj["region"] != "European Union" {
		t.Fatalf("object: %v", obj)
	}
	if obj["status"] != "READY" || obj["totalPurchasedSpaceTB"] != 0.25 ||
		obj["s3Url"] != "http://127.0.0.1:7480" || obj["displayName"] != "Object storage 1" {
		t.Fatalf("object fields: %v", obj)
	}
	if tenant := obj["s3TenantId"].(string); len(tenant) != 32 {
		t.Fatalf("s3TenantId: %v", obj["s3TenantId"])
	}
	as := obj["autoScaling"].(map[string]any)
	if as["state"] != "disabled" || as["sizeLimitTB"] != float64(0) {
		t.Fatalf("autoScaling: %v", as)
	}
	if self := out["_links"].(map[string]any)["self"]; self != "/v1/object-storages/"+id {
		t.Fatalf("self: %v", self)
	}

	if code, _ := c.do("POST", "/v1/object-storages", `{"region":"EU"}`); code != 409 {
		t.Fatalf("duplicate region: %d", code)
	}
	if code, _ := c.do("POST", "/v1/object-storages", `{"region":"MOON"}`); code != 400 {
		t.Fatalf("invalid region: %d", code)
	}
	if code, _ := c.do("POST", "/v1/object-storages", `{"region":"SIN","totalPurchasedSpaceTB":0}`); code != 400 {
		t.Fatalf("invalid space: %d", code)
	}

	// Other regions and an explicit display name / autoscaling settings.
	code, out = c.do("POST", "/v1/object-storages",
		`{"region":"SIN","totalPurchasedSpaceTB":1.5,"displayName":"Backups",`+
			`"autoScaling":{"state":"enabled","sizeLimitTB":5}}`)
	if code != 201 {
		t.Fatalf("create SIN: %d %v", code, out)
	}
	if o := first(out); o["dataCenter"] != "SIN" || o["region"] != "Asia (Singapore)" ||
		o["displayName"] != "Backups" {
		t.Fatalf("SIN object: %v", o)
	}
	if as := first(out)["autoScaling"].(map[string]any); as["state"] != "enabled" ||
		as["sizeLimitTB"] != float64(5) {
		t.Fatalf("SIN autoscaling: %v", as)
	}

	// Filters.
	for _, q := range []string{"region=EU", "dataCenterName=European", "displayName=backup"} {
		_, out := c.do("GET", "/v1/object-storages?"+q, "")
		if n := len(out["data"].([]any)); n != 1 {
			t.Fatalf("filter %s: %d %v", q, n, out)
		}
	}
	if _, out := c.do("GET", "/v1/object-storages?region=SIN", ""); len(out["data"].([]any)) != 1 {
		t.Fatalf("filter SIN: %v", out)
	}

	code, out = c.do("GET", "/v1/object-storages/"+id, "")
	if code != 200 || first(out)["objectStorageId"] != id {
		t.Fatalf("get: %d %v", code, out)
	}
	if code, _ := c.do("GET", "/v1/object-storages/nope", ""); code != 404 {
		t.Fatalf("missing: %d", code)
	}

	// Display names are unique and non-empty.
	if code, _ := c.do("PATCH", "/v1/object-storages/"+id, `{"displayName":"Backups"}`); code != 409 {
		t.Fatalf("duplicate display name: %d", code)
	}
	if code, _ := c.do("PATCH", "/v1/object-storages/"+id, `{"displayName":""}`); code != 400 {
		t.Fatalf("empty display name: %d", code)
	}
	code, out = c.do("PATCH", "/v1/object-storages/"+id, `{"displayName":"Primary"}`)
	if code != 200 || first(out)["displayName"] != "Primary" {
		t.Fatalf("rename: %d %v", code, out)
	}

	// Resize up, no downgrade, and autoscaling changes.
	if code, _ := c.do("POST", "/v1/object-storages/"+id+"/resize",
		`{"totalPurchasedSpaceTB":0.1}`); code != 400 {
		t.Fatalf("downgrade: %d", code)
	}
	code, out = c.do("POST", "/v1/object-storages/"+id+"/resize",
		`{"totalPurchasedSpaceTB":2,"autoScaling":{"state":"enabled","sizeLimitTB":10}}`)
	if code != 200 {
		t.Fatalf("resize: %d %v", code, out)
	}
	if o := first(out); o["totalPurchasedSpaceTB"] != float64(2) {
		t.Fatalf("resize result: %v", o)
	}
	if as := first(out)["autoScaling"].(map[string]any); as["sizeLimitTB"] != float64(10) {
		t.Fatalf("resize autoscaling: %v", as)
	}

	code, out = c.do("GET", "/v1/object-storages/"+id+"/stats", "")
	if code != 200 {
		t.Fatalf("stats: %d %v", code, out)
	}
	st := first(out)
	if st["usedSpaceTB"] != float64(0) || st["usedSpacePercentage"] != float64(0) ||
		st["numberOfObjects"] != float64(0) {
		t.Fatalf("stats fields: %v", st)
	}

	// Cancelling accepts a date or no body at all (the Terraform provider
	// sends no body).
	code, out = c.do("PATCH", "/v1/object-storages/"+id+"/cancel", `{"cancelDate":"2030-01-01"}`)
	if code != 200 || first(out)["cancelDate"] != "2030-01-01" {
		t.Fatalf("cancel: %d %v", code, out)
	}
	if code, _ := c.do("PATCH", "/v1/object-storages/"+id+"/cancel", `{"cancelDate":"not-a-date"}`); code != 400 {
		t.Fatalf("bad cancel date: %d", code)
	}
	if code, _ := c.do("PATCH", "/v1/object-storages/"+id+"/cancel", ""); code != 200 {
		t.Fatalf("cancel without body: %d", code)
	}

	// Audits: create, rename, resize and two cancels are recorded.
	_, out = c.do("GET", "/v1/object-storages/audits?objectStorageId="+id, "")
	data := out["data"].([]any)
	if len(data) != 5 {
		t.Fatalf("audits: %d %v", len(data), out)
	}
	if newest := data[0].(map[string]any); newest["action"] != "UPDATED" {
		t.Fatalf("newest audit: %v", newest)
	}

	// Emulator-only connection details.
	code, out = c.do("GET", "/_contalocal/object-storage", "")
	if code != 200 || out["endpoint"] != cfg.S3URL || out["accessKey"] != "test" ||
		out["secretKey"] != "secret" || out["backend"] != "s3gw (Ceph RGW)" {
		t.Fatalf("connection: %d %v", code, out)
	}
	if _, has := out["endpoint"]; !has {
		t.Fatal("missing endpoint")
	}
}

func TestObjectStorageGeneratedNames(t *testing.T) {
	c := newObjectStorageClient(t, config.Config{TenantID: "DE", CustomerID: "1"})
	for i, region := range []string{"EU", "US-central", "SIN"} {
		code, out := c.do("POST", "/v1/object-storages",
			`{"region":"`+region+`","totalPurchasedSpaceTB":0.25}`)
		if code != 201 {
			t.Fatalf("create %s: %d %v", region, code, out)
		}
		want := "Object storage " + strconv.Itoa(i+1)
		if got := first(out)["displayName"]; got != want {
			t.Fatalf("generated name %d: %v", i, got)
		}
	}
}

func TestObjectStorageCredentials(t *testing.T) {
	uid := "00000000-0000-4000-8000-0000000000aa"
	cfg := config.Config{TenantID: "DE", CustomerID: "54321", APIUser: "owner@example.com",
		S3AccessKey: "test", S3SecretKey: "secret"}
	c := newObjectStorageClient(t, cfg)
	code, out := c.do("POST", "/v1/object-storages",
		`{"region":"EU","totalPurchasedSpaceTB":0.25,"displayName":"Backups"}`)
	if code != 201 {
		t.Fatalf("create: %d %v", code, out)
	}
	id := first(out)["objectStorageId"].(string)

	code, out = c.do("GET", "/v1/users/"+uid+"/object-storages/credentials", "")
	if code != 200 {
		t.Fatalf("list credentials: %d %v", code, out)
	}
	cred := first(out)
	credID := int64(cred["credentialId"].(float64))
	if cred["accessKey"] != "test" || cred["secretKey"] != "secret" ||
		cred["objectStorageId"] != id || cred["region"] != "European Union" ||
		cred["displayName"] != "Backups" {
		t.Fatalf("credential: %v", cred)
	}
	if _, out = c.do("GET", "/v1/users/"+uid+"/object-storages/credentials?objectStorageId="+id, ""); len(out["data"].([]any)) != 1 {
		t.Fatalf("filter by id: %v", out)
	}
	if _, out = c.do("GET", "/v1/users/"+uid+"/object-storages/credentials?region=EU", ""); len(out["data"].([]any)) != 1 {
		t.Fatalf("filter by region: %v", out)
	}

	path := "/v1/users/" + uid + "/object-storages/" + id + "/credentials/" + strconv.FormatInt(credID, 10)
	code, out = c.do("GET", path, "")
	if code != 200 || first(out)["credentialId"] != float64(credID) {
		t.Fatalf("get credential: %d %v", code, out)
	}
	if code, _ := c.do("GET", path+"0", ""); code != 404 {
		t.Fatalf("unknown credential: %d", code)
	}
	if code, out := c.do("PATCH", path, ""); code != 501 {
		t.Fatalf("rotate credential: %d %v", code, out)
	}
}
