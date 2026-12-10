package server_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stefansaftic/contalocal/internal/config"
	"github.com/stefansaftic/contalocal/internal/server"
	"github.com/stefansaftic/contalocal/internal/services/iam"
	"github.com/stefansaftic/contalocal/internal/services/tags"
	"github.com/stefansaftic/contalocal/internal/store"
)

func TestMeAccounts(t *testing.T) {
	cfg := config.Config{TenantID: "DE", CustomerID: "1", APIUser: "owner@example.com", ClientID: "cid", ClientSecret: "csecret"}
	h, err := server.New(cfg, store.NewMemory(), []server.Service{
		iam.NewUsers(), iam.NewAccounts(), tags.New(),
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	c := &client{t: t, ts: ts, token: tokenFor(t, ts.URL)}

	code, out := c.do("GET", "/v1/me/accounts", "")
	if code != 200 {
		t.Fatalf("accounts: %d %v", code, out)
	}
	if got := len(out["data"].([]any)); got != 1 {
		t.Fatalf("accounts len = %d", got)
	}
	acc := out["data"].([]any)[0].(map[string]any)
	if acc["tenantId"] != "DE" || acc["customerId"] != "1" || acc["email"] != "owner@example.com" {
		t.Fatalf("account: %v", acc)
	}
	if acc["default"] != true || acc["owner"] != true || acc["roleName"] != "Full Access" {
		t.Fatalf("account flags: %v", acc)
	}

	if code, out := c.do("PATCH", "/v1/me/account/DE/1", `{"default":true}`); code != 200 {
		t.Fatalf("make default: %d %v", code, out)
	}
	if code, _ := c.do("PATCH", "/v1/me/account/DE/2", `{"default":true}`); code != 404 {
		t.Fatalf("unknown account: %d", code)
	}
	if code, _ := c.do("PATCH", "/v1/me/account/DE/1", `{}`); code != 400 {
		t.Fatalf("missing default: %d", code)
	}

	code, out = c.do("POST", "/v1/me/action/switchAccount",
		`{"tenantId":"DE","customerId":"1","email":"owner@example.com"}`)
	if code != 200 {
		t.Fatalf("switch: %d %v", code, out)
	}
	entry := out["data"].([]any)[0].(map[string]any)
	tok, _ := entry["token"].(string)
	refresh, _ := entry["refreshToken"].(string)
	if tok == "" || refresh == "" {
		t.Fatalf("switch tokens: %v", entry)
	}

	req, _ := http.NewRequest("GET", ts.URL+"/v1/tags", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("x-request-id", rid)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("token from switchAccount rejected: %d", resp.StatusCode)
	}

	if code, _ := c.do("POST", "/v1/me/action/switchAccount",
		`{"tenantId":"DE","customerId":"1","email":"nobody@example.com"}`); code != 404 {
		t.Fatalf("unknown email: %d", code)
	}
	if code, _ := c.do("POST", "/v1/me/action/switchAccount", `{}`); code != 400 {
		t.Fatalf("missing fields: %d", code)
	}
}
