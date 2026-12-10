package server_test

import (
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/stefansaftic/contalocal/internal/audit"
	"github.com/stefansaftic/contalocal/internal/config"
	"github.com/stefansaftic/contalocal/internal/server"
	"github.com/stefansaftic/contalocal/internal/services/domains"
	"github.com/stefansaftic/contalocal/internal/store"
)

func domainsClient(t *testing.T) *client {
	t.Helper()
	cfg := config.Config{TenantID: "DE", CustomerID: "1", APIUser: "owner@example.com", ClientID: "cid", ClientSecret: "csecret"}
	h, err := server.New(cfg, store.NewMemory(), []server.Service{domains.New(), audit.New()})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	c := &client{t: t, ts: ts}
	c.token = tokenFor(t, ts.URL)
	return c
}

func makeHandle(t *testing.T, c *client, email string) string {
	t.Helper()
	body := fmt.Sprintf(`{
		"handleType":"person","firstName":"John","lastName":"Doe","email":%q,"gender":"male",
		"address":{"street":"Main","streetNumber":"1","city":"Berlin","country":"DE","zipCode":"10115"},
		"phone":{"prefix":"+49","number":"12345"}}`, email)
	code, out := c.do("POST", "/v1/domains/handles", body)
	if code != 201 {
		t.Fatalf("create handle: %d %v", code, out)
	}
	id, _ := first(out)["handleId"].(string)
	if id == "" {
		t.Fatalf("handle id: %v", out)
	}
	return id
}

func TestHandles(t *testing.T) {
	c := domainsClient(t)
	a := makeHandle(t, c, "a@example.com")
	b := makeHandle(t, c, "b@example.com")

	if firstMust(t, c, "GET", "/v1/domains/handles/"+a)["isDefault"] != true {
		t.Fatal("first handle should be default")
	}
	if firstMust(t, c, "GET", "/v1/domains/handles/"+b)["isDefault"] != false {
		t.Fatal("second handle should not be default")
	}

	code, out := c.do("PUT", "/v1/domains/handles/"+b, `{"phone":{"prefix":"+44","number":"999"}}`)
	if code != 200 {
		t.Fatalf("update handle: %d %v", code, out)
	}
	if first(out)["phone"].(map[string]any)["prefix"] != "+44" {
		t.Fatalf("handle phone: %v", first(out))
	}
	if first(out)["firstName"] != "John" {
		t.Fatalf("handle update should preserve fields: %v", first(out))
	}

	if code, _ := c.do("PATCH", "/v1/domains/handles/"+b+"/default", ""); code != 200 {
		t.Fatalf("set default: %d", code)
	}
	if firstMust(t, c, "GET", "/v1/domains/handles/"+a)["isDefault"] != false {
		t.Fatal("old default not cleared")
	}
	if firstMust(t, c, "GET", "/v1/domains/handles/"+b)["isDefault"] != true {
		t.Fatal("new default not set")
	}

	if code, _ := c.do("GET", "/v1/domains/handles?handleType=person", ""); code != 200 {
		t.Fatalf("list handles: %d", code)
	}
	if code, _ := c.do("POST", "/v1/domains/handles", `{"handleType":"company"}`); code != 400 {
		t.Fatalf("invalid handle type: %d", code)
	}

	// Unused handle can be deleted; a used one cannot.
	unused := makeHandle(t, c, "c@example.com")
	if code, _ := c.do("DELETE", "/v1/domains/handles/"+unused, ""); code != 204 {
		t.Fatalf("delete unused handle: %d", code)
	}
}

func TestDomains(t *testing.T) {
	c := domainsClient(t)
	h := makeHandle(t, c, "owner@example.com")

	body := fmt.Sprintf(`{"domain":"Example.COM","handles":{"owner":%q,"admin":%q,"tech":%q,"zone":%q},
		"nameservers":[{"hostname":"ns1.example.com"}]}`, h, h, h, h)
	code, out := c.do("POST", "/v1/domains", body)
	if code != 201 {
		t.Fatalf("create domain: %d %v", code, out)
	}
	dom := first(out)
	if dom["domain"] != "example.com" || dom["status"] != "ready" {
		t.Fatalf("domain: %v", dom)
	}
	details := dom["domainDetails"].(map[string]any)
	if details["sld"] != "example" || details["tld"] != "com" {
		t.Fatalf("domain details: %v", details)
	}
	if len(dom["nameservers"].([]any)) != 1 || dom["nameservers"].([]any)[0] != "ns1.example.com" {
		t.Fatalf("nameservers: %v", dom["nameservers"])
	}
	if dom["cancelDate"] != nil {
		t.Fatalf("cancelDate should be null: %v", dom["cancelDate"])
	}

	if code, _ := c.do("POST", "/v1/domains", body); code != 409 {
		t.Fatalf("duplicate domain: %d", code)
	}
	if firstMust(t, c, "GET", "/v1/domains/Example.COM")["domain"] != "example.com" {
		t.Fatal("case-insensitive get")
	}
	if code, out := c.do("GET", "/v1/domains", ""); code != 200 || len(out["data"].([]any)) != 1 {
		t.Fatalf("list domains: %d %v", code, out)
	}

	code, out = c.do("PATCH", "/v1/domains/example.com",
		`{"nameservers":[{"hostname":"ns1.example.com"},{"hostname":"ns2.example.com"}]}`)
	if code != 200 || len(first(out)["nameservers"].([]any)) != 2 {
		t.Fatalf("patch domain: %d %v", code, out)
	}

	code, out = c.do("POST", "/v1/domains/example.com/cancel", `{}`)
	if code != 200 {
		t.Fatalf("cancel: %d %v", code, out)
	}
	if first(out)["cancelDate"] == "" || first(out)["cancelDate"] == nil {
		t.Fatalf("cancel date: %v", first(out))
	}
	if code, _ := c.do("POST", "/v1/domains/example.com/revoke-cancellation", ""); code != 204 {
		t.Fatalf("revoke cancellation: %d", code)
	}
	if firstMust(t, c, "GET", "/v1/domains/example.com")["cancelDate"] != nil {
		t.Fatal("cancelDate not cleared")
	}

	code, out = c.do("POST", "/v1/domains/example.com/generate-auth-code", "")
	if code != 200 || first(out)["authCode"] == "" {
		t.Fatalf("auth code: %d %v", code, out)
	}

	if code, _ := c.do("POST", "/v1/domains/example.com/transfer-out", ""); code != 204 {
		t.Fatalf("confirm transfer out: %d", code)
	}
	dom = firstMust(t, c, "GET", "/v1/domains/example.com")
	if dom["status"] != "transferring out" || dom["transferOutConfirmation"] != true {
		t.Fatalf("transfer state: %v", dom)
	}
	if code, _ := c.do("DELETE", "/v1/domains/example.com/transfer-out", ""); code != 204 {
		t.Fatalf("revoke transfer out: %d", code)
	}
	dom = firstMust(t, c, "GET", "/v1/domains/example.com")
	if dom["status"] != "ready" || dom["transferOutConfirmation"] != false {
		t.Fatalf("transfer revoke state: %v", dom)
	}

	if code, _ := c.do("POST", "/v1/registries-domains/free-example.com/check-availability", ""); code != 204 {
		t.Fatalf("available domain: %d", code)
	}
	if code, _ := c.do("POST", "/v1/registries-domains/example.com/check-availability", ""); code != 404 {
		t.Fatalf("taken domain: %d", code)
	}
	if code, _ := c.do("POST", "/v1/registries-domains/not_a_domain/check-availability", ""); code != 400 {
		t.Fatalf("invalid domain: %d", code)
	}

	// A handle referenced by a domain cannot be deleted.
	if code, _ := c.do("DELETE", "/v1/domains/handles/"+h, ""); code != 409 {
		t.Fatalf("delete used handle: %d", code)
	}
	if code, _ := c.do("POST", "/v1/domains", fmt.Sprintf(`{"domain":"other.com","handles":{"owner":"CA999999","admin":"CA999999","tech":"CA999999","zone":"CA999999"},"nameservers":[{"hostname":"ns1.other.com"}]}`)); code != 400 {
		t.Fatalf("unknown handle: %d", code)
	}

	// Domain mutations are audited, and updates carry the previous state.
	code, out = c.do("GET", "/v1/domains/audits?domain=example.com", "")
	if code != 200 {
		t.Fatalf("domain audits: %d %v", code, out)
	}
	foundPrev := false
	for _, e := range out["data"].([]any) {
		changes, _ := e.(map[string]any)["changes"].(map[string]any)
		if prev, ok := changes["prev"].(map[string]any); ok && prev["domain"] == "example.com" {
			foundPrev = true
		}
	}
	if !foundPrev {
		t.Fatalf("no changes.prev in domain audits: %v", out)
	}
}

func firstMust(t *testing.T, c *client, method, path string) map[string]any {
	t.Helper()
	code, out := c.do(method, path, "")
	if code != 200 {
		t.Fatalf("%s %s: %d %v", method, path, code, out)
	}
	return first(out)
}
