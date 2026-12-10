package server_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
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
		// Nothing listens on port 1, so the usage stats exercise the fallback
		// path instead of depending on a gateway being up.
		S3URL: "http://127.0.0.1:1", S3InternalURL: "http://127.0.0.1:1",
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
		obj["s3Url"] != cfg.S3URL || obj["displayName"] != "Object storage 1" {
		t.Fatalf("object fields: %v", obj)
	}
	// No gateway is reachable, so usage is reported as zero rather than failing.
	if obj["usedSpaceTB"] != float64(0) || obj["usedSpacePercentage"] != float64(0) {
		t.Fatalf("usage without gateway: %v", obj)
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

func TestObjectStorageUsageStats(t *testing.T) {
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			fmt.Fprint(w, `<ListAllMyBucketsResult><Buckets><Bucket><Name>backups</Name></Bucket></Buckets></ListAllMyBucketsResult>`)
		case "/backups":
			fmt.Fprint(w, `<ListBucketResult>
				<IsTruncated>false</IsTruncated>
				<Contents><Key>a</Key><Size>500000000000</Size></Contents>
				<Contents><Key>b</Key><Size>250000000000</Size></Contents>
			</ListBucketResult>`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer gateway.Close()

	cfg := config.Config{
		TenantID: "DE", CustomerID: "1", APIUser: "owner@example.com",
		S3URL: gateway.URL, S3AccessKey: "key", S3SecretKey: "secret",
	}
	c := newObjectStorageClient(t, cfg)
	code, out := c.do("POST", "/v1/object-storages", `{"region":"EU","totalPurchasedSpaceTB":1}`)
	if code != 201 {
		t.Fatalf("create: %d %v", code, out)
	}
	id := first(out)["objectStorageId"].(string)
	if first(out)["usedSpaceTB"] != 0.75 || first(out)["usedSpacePercentage"] != float64(75) {
		t.Fatalf("usage on create: %v", first(out))
	}

	// The list and get responses carry the same required usage fields.
	_, out = c.do("GET", "/v1/object-storages", "")
	if got := first(out); got["usedSpaceTB"] != 0.75 || got["usedSpacePercentage"] != float64(75) {
		t.Fatalf("usage on list: %v", got)
	}
	_, out = c.do("GET", "/v1/object-storages/"+id, "")
	if got := first(out); got["usedSpaceTB"] != 0.75 || got["usedSpacePercentage"] != float64(75) {
		t.Fatalf("usage on get: %v", got)
	}

	code, out = c.do("GET", "/v1/object-storages/"+id+"/stats", "")
	if code != 200 {
		t.Fatalf("stats: %d %v", code, out)
	}
	st := first(out)
	if st["usedSpaceTB"] != 0.75 || st["usedSpacePercentage"] != float64(75) || st["numberOfObjects"] != float64(2) {
		t.Fatalf("stats from gateway: %v", st)
	}
}

func TestObjectStorageBrowser(t *testing.T) {
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			fmt.Fprint(w, `<ListAllMyBucketsResult><Buckets>
				<Bucket><Name>backups</Name><CreationDate>2026-01-02T03:04:05.000Z</CreationDate></Bucket>
			</Buckets></ListAllMyBucketsResult>`)
		case "/backups":
			if r.URL.Query().Get("prefix") != "dir/" || r.URL.Query().Get("delimiter") != "/" {
				t.Errorf("listing query: %v", r.URL.Query())
			}
			fmt.Fprint(w, `<ListBucketResult><IsTruncated>false</IsTruncated>
				<Contents><Key>dir/a.txt</Key><Size>5</Size><LastModified>2026-01-02T03:04:05.000Z</LastModified><ETag>&quot;abc&quot;</ETag></Contents>
				<CommonPrefixes><Prefix>dir/sub/</Prefix></CommonPrefixes>
			</ListBucketResult>`)
		case "/backups/dir/a.txt":
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, "hello")
		case "/missing":
			w.WriteHeader(404)
			fmt.Fprint(w, `<Error><Code>NoSuchBucket</Code></Error>`)
		default:
			t.Errorf("unexpected gateway path %q", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer gateway.Close()

	cfg := config.Config{
		TenantID: "DE", CustomerID: "1", APIUser: "owner@example.com",
		S3URL: gateway.URL, S3AccessKey: "key", S3SecretKey: "secret",
	}
	c := newObjectStorageClient(t, cfg)

	code, out := c.do("GET", "/_contalocal/s3/buckets", "")
	if code != 200 {
		t.Fatalf("buckets: %d %v", code, out)
	}
	buckets := out["buckets"].([]any)
	if len(buckets) != 1 || buckets[0].(map[string]any)["name"] != "backups" {
		t.Fatalf("buckets payload: %v", out)
	}

	code, out = c.do("GET", "/_contalocal/s3/buckets/backups/objects?prefix=dir%2F", "")
	if code != 200 {
		t.Fatalf("objects: %d %v", code, out)
	}
	objects := out["objects"].([]any)
	if len(objects) != 1 || objects[0].(map[string]any)["key"] != "dir/a.txt" ||
		objects[0].(map[string]any)["etag"] != "abc" {
		t.Fatalf("objects payload: %v", out)
	}
	if prefixes := out["prefixes"].([]any); len(prefixes) != 1 || prefixes[0] != "dir/sub/" {
		t.Fatalf("prefixes: %v", out)
	}

	resp, err := http.Get(c.ts.URL + "/_contalocal/s3/buckets/backups/object?key=dir%2Fa.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || string(body) != "hello" {
		t.Fatalf("download: %d %q", resp.StatusCode, body)
	}
	if !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment;") {
		t.Fatalf("content disposition: %q", resp.Header.Get("Content-Disposition"))
	}

	for path, want := range map[string]int{
		"/_contalocal/s3/buckets/Bad_Bucket/objects": 400,
		"/_contalocal/s3/buckets/backups/object":     400,
		"/_contalocal/s3/buckets/missing/objects":    404,
	} {
		resp, err := http.Get(c.ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("%s = %d, want %d", path, resp.StatusCode, want)
		}
	}
}

func TestObjectStorageBrowserWrites(t *testing.T) {
	var uploaded, contentType string
	var deleted []string
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "PUT" && r.URL.Path == "/newbucket":
			w.WriteHeader(204)
		case r.Method == "DELETE" && r.URL.Path == "/newbucket":
			w.WriteHeader(204)
		case r.Method == "PUT" && r.URL.Path == "/backups/up.txt":
			body, _ := io.ReadAll(r.Body)
			uploaded, contentType = string(body), r.Header.Get("Content-Type")
			w.WriteHeader(204)
		case r.Method == "DELETE" && r.URL.Path == "/backups/dir/a.txt":
			deleted = append(deleted, r.URL.Path)
			w.WriteHeader(204)
		case r.URL.Path == "/backups":
			w.WriteHeader(409)
			fmt.Fprint(w, `<Error><Code>BucketAlreadyOwnedByYou</Code></Error>`)
		case r.URL.Path == "/nonempty":
			w.WriteHeader(409)
			fmt.Fprint(w, `<Error><Code>BucketNotEmpty</Code></Error>`)
		default:
			t.Errorf("unexpected gateway request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer gateway.Close()

	cfg := config.Config{TenantID: "DE", CustomerID: "1", S3URL: gateway.URL, S3AccessKey: "key", S3SecretKey: "secret"}
	c := newObjectStorageClient(t, cfg)

	send := func(method, path, body, ctype string) int {
		t.Helper()
		req, err := http.NewRequest(method, c.ts.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if ctype != "" {
			req.Header.Set("Content-Type", ctype)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}

	if code := send("PUT", "/_contalocal/s3/buckets/newbucket", "", ""); code != 204 {
		t.Fatalf("create bucket: %d", code)
	}
	if code := send("PUT", "/_contalocal/s3/buckets/backups/object?key=up.txt", "payload", "text/plain"); code != 204 {
		t.Fatalf("upload: %d", code)
	}
	if uploaded != "payload" || contentType != "text/plain" {
		t.Fatalf("uploaded %q as %q", uploaded, contentType)
	}
	if code := send("DELETE", "/_contalocal/s3/buckets/backups/object?key=dir%2Fa.txt", "", ""); code != 204 {
		t.Fatalf("delete object: %d", code)
	}
	if len(deleted) != 1 || deleted[0] != "/backups/dir/a.txt" {
		t.Fatalf("deleted = %v", deleted)
	}
	if code := send("DELETE", "/_contalocal/s3/buckets/newbucket", "", ""); code != 204 {
		t.Fatalf("delete bucket: %d", code)
	}

	if code := send("PUT", "/_contalocal/s3/buckets/backups", "", ""); code != 409 {
		t.Fatalf("duplicate bucket: %d", code)
	}
	if code := send("DELETE", "/_contalocal/s3/buckets/nonempty", "", ""); code != 409 {
		t.Fatalf("non-empty bucket: %d", code)
	}
	if code := send("PUT", "/_contalocal/s3/buckets/backups/object", "x", "text/plain"); code != 400 {
		t.Fatalf("missing key: %d", code)
	}
	if code := send("PUT", "/_contalocal/s3/buckets/Bad_Bucket/object?key=x", "x", "text/plain"); code != 400 {
		t.Fatalf("bad bucket: %d", code)
	}
}

func TestUsageCacheInvalidatedByWrites(t *testing.T) {
	var objects int
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/":
			fmt.Fprint(w, `<ListAllMyBucketsResult><Buckets><Bucket><Name>bucket1</Name></Bucket></Buckets></ListAllMyBucketsResult>`)
		case r.URL.Path == "/bucket1" && r.Method == "GET":
			fmt.Fprint(w, `<ListBucketResult><IsTruncated>false</IsTruncated>`)
			for i := 0; i < objects; i++ {
				fmt.Fprint(w, `<Contents><Key>new.txt</Key><Size>3</Size></Contents>`)
			}
			fmt.Fprint(w, `</ListBucketResult>`)
		case r.URL.Path == "/bucket1/new.txt" && r.Method == "PUT":
			_, _ = io.Copy(io.Discard, r.Body)
			objects++
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected gateway request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer gateway.Close()

	cfg := config.Config{TenantID: "DE", CustomerID: "1", S3URL: gateway.URL, S3AccessKey: "key", S3SecretKey: "secret"}
	c := newObjectStorageClient(t, cfg)
	code, out := c.do("POST", "/v1/object-storages", `{"region":"EU","totalPurchasedSpaceTB":1}`)
	if code != 201 {
		t.Fatalf("create: %d %v", code, out)
	}
	id := first(out)["objectStorageId"].(string)

	// The create response caches an empty gateway.
	code, out = c.do("GET", "/v1/object-storages/"+id+"/stats", "")
	if code != 200 || first(out)["numberOfObjects"] != float64(0) {
		t.Fatalf("initial stats: %d %v", code, out)
	}

	req, _ := http.NewRequest("PUT", c.ts.URL+"/_contalocal/s3/buckets/bucket1/object?key=new.txt", strings.NewReader("abc"))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 204 {
		t.Fatalf("upload: %d", resp.StatusCode)
	}

	code, out = c.do("GET", "/v1/object-storages/"+id+"/stats", "")
	if code != 200 || first(out)["numberOfObjects"] != float64(1) {
		t.Fatalf("stats after upload: %d %v", code, out)
	}
}
