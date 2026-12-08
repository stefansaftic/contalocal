package server_test

import (
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/stefansaftic/contalocal/internal/audit"
	"github.com/stefansaftic/contalocal/internal/config"
	"github.com/stefansaftic/contalocal/internal/server"
	"github.com/stefansaftic/contalocal/internal/services/dns"
	"github.com/stefansaftic/contalocal/internal/store"
)

// TestDNSZoneLifecycle covers the zone CRUD surface, including the NS records
// ContaLocal seeds for every new zone.
func TestDNSZoneLifecycle(t *testing.T) {
	c := newDNSClient(t)

	code, out := c.do("POST", "/v1/dns/zones", `{"zoneName":"Example.COM."}`)
	if code != 201 {
		t.Fatalf("create zone: %d %v", code, out)
	}
	zone := first(out)
	if zone["zoneName"] != "example.com" || zone["tenantId"] != "DE" || zone["customerId"] != "1" {
		t.Fatalf("zone: %v", zone)
	}
	if self := out["_links"].(map[string]any)["self"]; self != "/v1/dns/zones/example.com" {
		t.Fatalf("self link: %v", self)
	}

	if code, out := c.do("POST", "/v1/dns/zones", `{"zoneName":"example.com"}`); code != 409 {
		t.Fatalf("duplicate zone: %d %v", code, out)
	}
	if code, _ := c.do("POST", "/v1/dns/zones", `{"zoneName":"not a domain"}`); code != 400 {
		t.Fatalf("invalid zone: %d", code)
	}
	if code, _ := c.do("GET", "/v1/dns/zones/missing.example", ""); code != 404 {
		t.Fatalf("missing zone: %d", code)
	}

	code, out = c.do("GET", "/v1/dns/zones", "")
	if code != 200 {
		t.Fatalf("list zones: %d %v", code, out)
	}
	if data := out["data"].([]any); len(data) != 1 || data[0].(map[string]any)["zoneName"] != "example.com" {
		t.Fatalf("zones: %v", out)
	}
	if code, out = c.do("GET", "/v1/dns/zones?zoneName=example.com", ""); code != 200 || len(out["data"].([]any)) != 1 {
		t.Fatalf("filtered zones: %d %v", code, out)
	}
	if code, out = c.do("GET", "/v1/dns/zones?zoneName=other.com", ""); code != 200 || len(out["data"].([]any)) != 0 {
		t.Fatalf("filtered zones: %d %v", code, out)
	}

	// Every new zone is seeded with the three ContaLocal name servers.
	code, out = c.do("GET", "/v1/dns/zones/example.com/records?size=100", "")
	if code != 200 {
		t.Fatalf("list records: %d %v", code, out)
	}
	records := out["data"].([]any)
	if len(records) != 3 {
		t.Fatalf("seeded records: %v", records)
	}
	for i, ns := range []string{"ns1.contalocal.internal.", "ns2.contalocal.internal.", "ns3.contalocal.internal."} {
		rec := records[i].(map[string]any)
		if rec["type"] != "NS" || rec["name"] != "" || rec["data"] != ns {
			t.Fatalf("seed %d: %v", i, rec)
		}
		if rec["port"] != nil || rec["weight"] != nil || rec["flag"] != nil || rec["tag"] != nil {
			t.Fatalf("seed %d should have null type-specific fields: %v", i, rec)
		}
	}

	if code, _ = c.do("DELETE", "/v1/dns/zones/example.com", ""); code != 204 {
		t.Fatalf("delete zone: %d", code)
	}
	if code, _ = c.do("GET", "/v1/dns/zones/example.com", ""); code != 404 {
		t.Fatalf("deleted zone: %d", code)
	}
	if code, _ = c.do("GET", "/v1/dns/zones/example.com/records", ""); code != 404 {
		t.Fatalf("deleted zone records: %d", code)
	}
}

// TestDNSZoneRecordCRUD covers every supported record type, filtering,
// updates and deletion.
func TestDNSZoneRecordCRUD(t *testing.T) {
	c := newDNSClient(t)
	if code, out := c.do("POST", "/v1/dns/zones", `{"zoneName":"example.com"}`); code != 201 {
		t.Fatalf("create zone: %d %v", code, out)
	}

	create := func(body string) map[string]any {
		t.Helper()
		code, out := c.do("POST", "/v1/dns/zones/example.com/records", body)
		if code != 201 {
			t.Fatalf("create record %s: %d %v", body, code, out)
		}
		return first(out)
	}
	a := create(`{"name":"www","type":"A","ttl":3600,"prio":0,"data":"203.0.113.10"}`)
	if a["name"] != "www" || a["type"] != "A" || a["data"] != "203.0.113.10" || a["ttl"] != float64(3600) {
		t.Fatalf("A record: %v", a)
	}
	if a["port"] != nil || a["weight"] != nil || a["flag"] != nil || a["tag"] != nil {
		t.Fatalf("A type-specific fields should be null: %v", a)
	}
	id := int64(a["recordId"].(float64))

	create(`{"name":"v6","type":"AAAA","ttl":3600,"data":"2001:db8::10"}`)
	cname := create(`{"name":"blog","type":"CNAME","ttl":3600,"data":"www.example.com"}`)
	if cname["data"] != "www.example.com" {
		t.Fatalf("CNAME: %v", cname)
	}
	mx := create(`{"name":"@","type":"MX","ttl":3600,"prio":10,"data":"mail.example.com"}`)
	if mx["name"] != "" || mx["prio"] != float64(10) {
		t.Fatalf("MX: %v", mx)
	}
	txt := create(`{"name":"@","type":"TXT","ttl":3600,"data":"v=spf1 mx -all"}`)
	if txt["data"] != "v=spf1 mx -all" {
		t.Fatalf("TXT: %v", txt)
	}
	srv := create(`{"name":"_sip._tcp","type":"SRV","ttl":3600,"prio":10,"weight":5,"port":5060,"data":"sip.example.com"}`)
	if srv["name"] != "_sip._tcp" || srv["prio"] != float64(10) || srv["weight"] != float64(5) ||
		srv["port"] != float64(5060) {
		t.Fatalf("SRV: %v", srv)
	}
	caa := create(`{"name":"@","type":"CAA","ttl":3600,"flag":0,"tag":"issue","data":"letsencrypt.org"}`)
	if caa["flag"] != float64(0) || caa["tag"] != "issue" || caa["data"] != "letsencrypt.org" {
		t.Fatalf("CAA: %v", caa)
	}

	// Apex names are accepted as "@" or as the zone, and returned relative.
	if apex := create(`{"name":"example.com","type":"A","ttl":60,"data":"203.0.113.20"}`); apex["name"] != "" {
		t.Fatalf("apex name: %v", apex)
	}
	// A fully qualified name inside the zone is stored relative to it.
	if fq := create(`{"name":"deep.www.example.com","type":"A","ttl":60,"data":"203.0.113.21"}`); fq["name"] != "deep.www" {
		t.Fatalf("fqdn name: %v", fq)
	}

	if code, out := c.do("POST", "/v1/dns/zones/example.com/records",
		`{"name":"bad","type":"NS","ttl":60,"data":"ns.example.com"}`); code != 400 {
		t.Fatalf("unsupported type: %d %v", code, out)
	}
	if code, _ := c.do("POST", "/v1/dns/zones/example.com/records",
		`{"name":"bad","type":"A","ttl":60,"data":""}`); code != 400 {
		t.Fatalf("empty data: %d", code)
	}
	if code, _ := c.do("POST", "/v1/dns/zones/missing.example/records",
		`{"name":"www","type":"A","ttl":60,"data":"203.0.113.10"}`); code != 404 {
		t.Fatalf("record in missing zone: %d", code)
	}

	// search matches name, type and data.
	_, out := c.do("GET", "/v1/dns/zones/example.com/records?size=100&search=deep", "")
	if hits := len(out["data"].([]any)); hits != 1 {
		t.Fatalf("search deep: %d %v", hits, out["data"])
	}
	if _, out = c.do("GET", "/v1/dns/zones/example.com/records?size=100&search=SRV", ""); len(out["data"].([]any)) != 1 {
		t.Fatalf("search SRV: %v", out["data"])
	}
	if _, out = c.do("GET", "/v1/dns/zones/example.com/records?size=100&search=www.example.com", ""); len(out["data"].([]any)) != 1 {
		t.Fatalf("search data: %v", out["data"])
	}

	// Updating replaces all mutable attributes; the record keeps its name.
	code, out := c.do("PATCH", "/v1/dns/zones/example.com/records/"+strconv.FormatInt(id, 10),
		`{"type":"A","ttl":7200,"prio":0,"data":"203.0.113.11"}`)
	if code != 200 {
		t.Fatalf("update record: %d %v", code, out)
	}
	updated := first(out)
	if updated["data"] != "203.0.113.11" || updated["ttl"] != float64(7200) || updated["name"] != "www" {
		t.Fatalf("updated: %v", updated)
	}

	// Switching to SRV populates port and weight.
	code, out = c.do("PATCH", "/v1/dns/zones/example.com/records/"+strconv.FormatInt(id, 10),
		`{"type":"SRV","ttl":60,"prio":1,"weight":2,"port":3,"data":"sip.example.com"}`)
	if code != 200 {
		t.Fatalf("update to SRV: %d %v", code, out)
	}
	if rec := first(out); rec["port"] != float64(3) || rec["weight"] != float64(2) {
		t.Fatalf("SRV update: %v", rec)
	}

	path := "/v1/dns/zones/example.com/records/" + strconv.FormatInt(id, 10)
	if code, _ := c.do("DELETE", path, ""); code != 204 {
		t.Fatalf("delete record: %d", code)
	}
	if code, _ := c.do("DELETE", path, ""); code != 404 {
		t.Fatalf("delete missing record: %d", code)
	}
}

// TestDNSZoneRecordBulkDelete reports unknown ids as failedIds and removes the
// rest.
func TestDNSZoneRecordBulkDelete(t *testing.T) {
	c := newDNSClient(t)
	if code, out := c.do("POST", "/v1/dns/zones", `{"zoneName":"example.com"}`); code != 201 {
		t.Fatalf("create zone: %d %v", code, out)
	}
	ids := []int64{}
	for _, host := range []string{"one", "two", "three"} {
		code, out := c.do("POST", "/v1/dns/zones/example.com/records",
			`{"name":"`+host+`","type":"A","ttl":60,"data":"203.0.113.10"}`)
		if code != 201 {
			t.Fatalf("create %s: %d %v", host, code, out)
		}
		ids = append(ids, int64(first(out)["recordId"].(float64)))
	}
	body := `{"recordIds":[` + strconv.FormatInt(ids[0], 10) + `,` +
		strconv.FormatInt(ids[1], 10) + `,999999]}`
	code, out := c.do("DELETE", "/v1/dns/zones/example.com/records/bulk", body)
	if code != 200 {
		t.Fatalf("bulk delete: %d %v", code, out)
	}
	res := first(out)
	failed := res["failedIds"].([]any)
	if len(failed) != 1 || failed[0] != float64(999999) {
		t.Fatalf("failedIds: %v", res)
	}
	_, out = c.do("GET", "/v1/dns/zones/example.com/records?size=100", "")
	// three NS seeds + the one remaining A record
	if n := len(out["data"].([]any)); n != 4 {
		t.Fatalf("remaining records: %d %v", n, out["data"])
	}
}

// TestDNSZoneAudits covers the two DNS audit endpoints.
func TestDNSZoneAudits(t *testing.T) {
	cfg := config.Config{TenantID: "DE", CustomerID: "1", APIUser: "owner@example.com"}
	h, err := server.New(cfg, store.NewMemory(), []server.Service{audit.New(), dns.New()})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	c := &client{t: t, ts: ts, token: tokenFor(t, ts.URL)}

	c.do("POST", "/v1/dns/zones", `{"zoneName":"example.com"}`)
	_, out := c.do("GET", "/v1/dns/zones/audits", "")
	data := out["data"].([]any)
	if len(data) != 1 {
		t.Fatalf("zone audits: %v", out)
	}
	created := data[0].(map[string]any)
	if created["action"] != "CREATED" || created["zoneName"] != "example.com" {
		t.Fatalf("zone audit: %v", created)
	}

	_, rec := c.do("POST", "/v1/dns/zones/example.com/records",
		`{"name":"www","type":"A","ttl":60,"data":"203.0.113.10"}`)
	rid := int64(first(rec)["recordId"].(float64))
	_, out = c.do("GET", "/v1/dns/records/audits?zoneName=example.com", "")
	data = out["data"].([]any)
	if len(data) != 1 {
		t.Fatalf("record audits: %v", out)
	}
	recAudit := data[0].(map[string]any)
	if recAudit["action"] != "CREATED" || recAudit["zoneName"] != "example.com" ||
		recAudit["recordId"] != float64(rid) {
		t.Fatalf("record audit: %v", recAudit)
	}

	c.do("PATCH", "/v1/dns/zones/example.com/records/"+strconv.FormatInt(rid, 10),
		`{"type":"A","ttl":120,"data":"203.0.113.11"}`)
	c.do("DELETE", "/v1/dns/zones/example.com/records/"+strconv.FormatInt(rid, 10), "")
	if _, out = c.do("GET", "/v1/dns/records/audits?zoneName=example.com", ""); len(out["data"].([]any)) != 3 {
		t.Fatalf("record audit trail: %v", out)
	}

	c.do("DELETE", "/v1/dns/zones/example.com", "")
	if _, out = c.do("GET", "/v1/dns/zones/audits?zoneName=example.com", ""); len(out["data"].([]any)) != 2 {
		t.Fatalf("zone audit trail: %v", out)
	}
}
