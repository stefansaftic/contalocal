package server_test

import (
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/stefansaftic/contalocal/internal/catalog"
	"github.com/stefansaftic/contalocal/internal/config"
	"github.com/stefansaftic/contalocal/internal/server"
	"github.com/stefansaftic/contalocal/internal/services/troubleshooting"
	"github.com/stefansaftic/contalocal/internal/store"
)

func troubleClient(t *testing.T) (*client, store.Store) {
	t.Helper()
	cfg := config.Config{TenantID: "DE", CustomerID: "1", APIUser: "owner@example.com", ClientID: "cid", ClientSecret: "csecret"}
	st := store.NewMemory()
	h, err := server.New(cfg, st, []server.Service{troubleshooting.New()})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	c := &client{t: t, ts: ts}
	c.token = tokenFor(t, ts.URL)
	return c, st
}

func seedInstance(t *testing.T, st store.Store, id int64, status string) {
	t.Helper()
	if err := st.Put(catalog.CollInstances, fmt.Sprint(id), store.Doc{
		"instanceId": id, "status": status,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestTroubleshootingTemplates(t *testing.T) {
	c, _ := troubleClient(t)

	code, out := c.do("GET", "/v1/troubleshooting/check-collection-templates", "")
	if code != 200 || len(out["data"].([]any)) != 2 {
		t.Fatalf("templates: %d %v", code, out)
	}
	tmpl := out["data"].([]any)[0].(map[string]any)
	if tmpl["name"] != "Instance checks" || tmpl["objectType"] != "vserver" || tmpl["internal"] != false {
		t.Fatalf("template: %v", tmpl)
	}
	code, out = c.do("GET", "/v1/troubleshooting/check-collection-templates/1", "")
	if code != 200 || len(first(out)["checkTemplates"].([]any)) != 3 {
		t.Fatalf("template 1: %d %v", code, out)
	}
	if code, _ := c.do("GET", "/v1/troubleshooting/check-collection-templates/999", ""); code != 404 {
		t.Fatalf("unknown template: %d", code)
	}
}

func TestTroubleshootingChecks(t *testing.T) {
	c, st := troubleClient(t)
	seedInstance(t, st, 42, "running")

	code, out := c.do("POST", "/v1/troubleshooting/checks",
		`{"objectType":"vserver","objectId":"42","checkTemplateId":1}`)
	if code != 201 {
		t.Fatalf("create check: %d %v", code, out)
	}
	check := first(out)
	if check["status"] != "successful" || check["name"] != "Instance state" || check["objectId"] != "42" {
		t.Fatalf("check: %v", check)
	}
	if check["checkCollectionId"] != nil || check["checkId"] == nil {
		t.Fatalf("standalone check ids: %v", check)
	}
	if rem := check["remedyTemplates"].([]any); len(rem) != 1 || rem[0].(map[string]any)["name"] != "instance_restart_remedy_name" {
		t.Fatalf("check remedies: %v", rem)
	}

	// No snapshots and no firewall: warn, not failed.
	if _, out = c.do("POST", "/v1/troubleshooting/checks",
		`{"objectType":"vserver","objectId":"42","checkTemplateId":2}`); first(out)["status"] != "warn" {
		t.Fatalf("snapshot check: %v", out)
	}
	if _, out = c.do("POST", "/v1/troubleshooting/checks",
		`{"objectType":"vserver","objectId":"42","checkTemplateId":3}`); first(out)["status"] != "warn" {
		t.Fatalf("firewall check: %v", out)
	}

	// Emulated state drives the result: a snapshot and a firewall change warn
	// into successful.
	_ = st.Put(catalog.CollSnapshots, "42/snap1", store.Doc{"instanceId": int64(42), "snapshotId": "snap1"})
	_ = st.Put("firewalls", "fw1", store.Doc{"firewallId": float64(1), "_members": []any{float64(42)}})
	if _, out = c.do("POST", "/v1/troubleshooting/checks",
		`{"objectType":"vserver","objectId":"42","checkTemplateId":2}`); first(out)["status"] != "successful" {
		t.Fatalf("snapshot check with snapshot: %v", out)
	}
	if _, out = c.do("POST", "/v1/troubleshooting/checks",
		`{"objectType":"vserver","objectId":"42","checkTemplateId":3}`); first(out)["status"] != "successful" {
		t.Fatalf("firewall check with firewall: %v", out)
	}

	// A missing instance fails, and a stopped one fails the state check.
	if _, out = c.do("POST", "/v1/troubleshooting/checks",
		`{"objectType":"vserver","objectId":"99","checkTemplateId":1}`); first(out)["status"] != "failed" {
		t.Fatalf("missing instance: %v", out)
	}
	seedInstance(t, st, 43, "stopped")
	if _, out = c.do("POST", "/v1/troubleshooting/checks",
		`{"objectType":"vserver","objectId":"43","checkTemplateId":1}`); first(out)["status"] != "failed" {
		t.Fatalf("stopped instance: %v", out)
	}
	if _, out = c.do("POST", "/v1/troubleshooting/checks",
		`{"objectType":"vserver","objectId":"43","checkTemplateId":2}`); first(out)["status"] != "skipped" {
		t.Fatalf("stopped instance snapshot: %v", out)
	}

	// Validation.
	for _, body := range []string{
		`{"objectType":"bucket","objectId":"42","checkTemplateId":1}`,
		`{"objectType":"vserver","objectId":"","checkTemplateId":1}`,
		`{"objectType":"vserver","objectId":"42"}`,
		`{"objectType":"vserver","objectId":"42","checkTemplateId":999}`,
		`{"objectType":"vserver","objectId":"42","checkTemplateId":1,"checkCollectionId":999}`,
	} {
		if code, _ := c.do("POST", "/v1/troubleshooting/checks", body); code != 400 {
			t.Fatalf("body %s: %d", body, code)
		}
	}

	// Filters and get.
	code, out = c.do("GET", "/v1/troubleshooting/checks?objectId=42&status=successful", "")
	if code != 200 || len(out["data"].([]any)) != 3 {
		t.Fatalf("filtered checks: %d %v", code, out)
	}
	id := fmtID(check["checkId"])
	if code, out = c.do("GET", "/v1/troubleshooting/checks/"+id, ""); code != 200 || first(out)["checkId"] != check["checkId"] {
		t.Fatalf("get check: %d %v", code, out)
	}
	if code, _ := c.do("GET", "/v1/troubleshooting/checks/999", ""); code != 404 {
		t.Fatalf("unknown check: %d", code)
	}

	// Cancel requires the documented body and moves the check to cancelled.
	if code, _ := c.do("PATCH", "/v1/troubleshooting/checks/"+id, `{}`); code != 400 {
		t.Fatalf("cancel without status: %d", code)
	}
	code, out = c.do("PATCH", "/v1/troubleshooting/checks/"+id, `{"status":"cancelled"}`)
	if code != 200 || first(out)["status"] != "cancelled" {
		t.Fatalf("cancel check: %d %v", code, out)
	}
}

func TestTroubleshootingCollections(t *testing.T) {
	c, st := troubleClient(t)
	seedInstance(t, st, 42, "running")

	code, out := c.do("POST", "/v1/troubleshooting/check-collections",
		`{"objectType":"vserver","objectId":"42","checkCollectionTemplateId":1}`)
	if code != 201 {
		t.Fatalf("create collection: %d %v", code, out)
	}
	coll := first(out)
	if coll["status"] != "warn" || coll["checkCollectionTemplateId"] != float64(1) {
		t.Fatalf("collection: %v", coll)
	}
	checks := coll["checks"].([]any)
	if len(checks) != 3 {
		t.Fatalf("collection checks: %v", checks)
	}
	for _, raw := range checks {
		if raw.(map[string]any)["checkCollectionId"] != coll["checkCollectionId"] {
			t.Fatalf("check not linked to collection: %v", raw)
		}
	}
	if tree := coll["checkTemplates"].([]any); len(tree) != 3 {
		t.Fatalf("collection tree: %v", tree)
	}

	id := fmtID(coll["checkCollectionId"])
	code, out = c.do("GET", "/v1/troubleshooting/check-collections/"+id, "")
	if code != 200 || len(first(out)["checks"].([]any)) != 3 {
		t.Fatalf("get collection: %d %v", code, out)
	}
	code, out = c.do("GET", "/v1/troubleshooting/check-collections/"+id+"?excludeCheckStatuses=warn", "")
	if code != 200 || len(first(out)["checks"].([]any)) != 1 {
		t.Fatalf("exclude warn: %d %v", code, out)
	}
	code, out = c.do("GET", "/v1/troubleshooting/check-collections?objectId=42&excludeCheckStatuses=warn,failed", "")
	if code != 200 || len(first(out)["checks"].([]any)) != 1 {
		t.Fatalf("exclude list: %d %v", code, out)
	}

	// A missing instance fails the collection; a stopped one skips the
	// dependent checks.
	if _, out = c.do("POST", "/v1/troubleshooting/check-collections",
		`{"objectType":"vserver","objectId":"99","checkCollectionTemplateId":2}`); first(out)["status"] != "failed" {
		t.Fatalf("missing instance collection: %v", out)
	}

	// Cancelling the collection cancels its checks.
	code, out = c.do("PATCH", "/v1/troubleshooting/check-collections/"+id, `{"status":"cancelled"}`)
	if code != 200 || first(out)["status"] != "cancelled" {
		t.Fatalf("cancel collection: %d %v", code, out)
	}
	for _, raw := range first(out)["checks"].([]any) {
		if raw.(map[string]any)["status"] != "cancelled" {
			t.Fatalf("check not cancelled: %v", raw)
		}
	}

	for _, body := range []string{
		`{"objectType":"vserver","objectId":"42"}`,
		`{"objectType":"vserver","objectId":"42","checkCollectionTemplateId":999}`,
		`{"objectType":"bucket","objectId":"42","checkCollectionTemplateId":1}`,
	} {
		if code, _ := c.do("POST", "/v1/troubleshooting/check-collections", body); code != 400 {
			t.Fatalf("body %s: %d", body, code)
		}
	}
}

func TestTroubleshootingRemedies(t *testing.T) {
	c, st := troubleClient(t)
	seedInstance(t, st, 42, "running")

	code, out := c.do("POST", "/v1/troubleshooting/remedies",
		`{"objectType":"vserver","objectId":"42","remedyTemplateId":1}`)
	if code != 201 {
		t.Fatalf("create remedy: %d %v", code, out)
	}
	rem := first(out)
	if rem["status"] != "successful" || rem["note"] != "instance_reboot_successful" ||
		rem["internalNote"] != "instance_reboot_successful_internal" || rem["name"] != "Instance restart" {
		t.Fatalf("remedy: %v", rem)
	}

	// The no-instance path reports the failure translation keys.
	_, out = c.do("POST", "/v1/troubleshooting/remedies",
		`{"objectType":"vserver","objectId":"99","remedyTemplateId":1}`)
	failed := first(out)
	if failed["status"] != "failed" || failed["note"] != "fail_remedy_failed" || failed["internalNote"] != "remedy_internal_error_internal" {
		t.Fatalf("failed remedy: %v", failed)
	}

	for _, body := range []string{
		`{"objectType":"vserver","objectId":"42"}`,
		`{"objectType":"vserver","objectId":"42","remedyTemplateId":999}`,
		`{"objectType":"bucket","objectId":"42","remedyTemplateId":1}`,
	} {
		if code, _ := c.do("POST", "/v1/troubleshooting/remedies", body); code != 400 {
			t.Fatalf("body %s: %d", body, code)
		}
	}

	code, out = c.do("GET", "/v1/troubleshooting/remedies?status=failed", "")
	if code != 200 || len(out["data"].([]any)) != 1 {
		t.Fatalf("filter remedies: %d %v", code, out)
	}
	id := fmtID(rem["remedyId"])
	if code, out = c.do("GET", "/v1/troubleshooting/remedies/"+id, ""); code != 200 || first(out)["remedyId"] != rem["remedyId"] {
		t.Fatalf("get remedy: %d %v", code, out)
	}
	if code, _ := c.do("GET", "/v1/troubleshooting/remedies/999", ""); code != 404 {
		t.Fatalf("unknown remedy: %d", code)
	}
	if code, _ := c.do("PATCH", "/v1/troubleshooting/remedies/"+id, `{}`); code != 400 {
		t.Fatalf("cancel without status: %d", code)
	}
	if code, out = c.do("PATCH", "/v1/troubleshooting/remedies/"+id, `{"status":"cancelled"}`); code != 200 || first(out)["status"] != "cancelled" {
		t.Fatalf("cancel remedy: %d %v", code, out)
	}
}
