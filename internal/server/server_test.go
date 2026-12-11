package server_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stefansaftic/contalocal/internal/config"
	"github.com/stefansaftic/contalocal/internal/server"
	"github.com/stefansaftic/contalocal/internal/services/secrets"
	"github.com/stefansaftic/contalocal/internal/services/tags"
	"github.com/stefansaftic/contalocal/internal/store"
)

const rid = "4f1d4e0a-8d3c-4b0e-9c5b-1a2b3c4d5e6f"

type client struct {
	t     *testing.T
	ts    *httptest.Server
	token string
}

func newClient(t *testing.T, cfg config.Config) *client {
	t.Helper()
	h, err := server.New(cfg, store.NewMemory(), []server.Service{tags.New(), secrets.New()})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	c := &client{t: t, ts: ts}
	c.token = tokenFor(t, ts.URL)
	return c
}

func (c *client) do(method, path, body string) (int, map[string]any) {
	c.t.Helper()
	req, _ := http.NewRequest(method, c.ts.URL+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("x-request-id", rid)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

func TestAuth(t *testing.T) {
	c := newClient(t, config.Config{TenantID: "DE", CustomerID: "1"})
	req, _ := http.NewRequest("GET", c.ts.URL+"/v1/tags", nil)
	if resp, _ := http.DefaultClient.Do(req); resp.StatusCode != 401 {
		t.Fatalf("no token: %d", resp.StatusCode)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if resp, _ := http.DefaultClient.Do(req); resp.StatusCode != 400 {
		t.Fatalf("missing x-request-id: %d", resp.StatusCode)
	}
	req.Header.Set("Authorization", "Bearer "+c.token+"x")
	req.Header.Set("x-request-id", rid)
	if resp, _ := http.DefaultClient.Do(req); resp.StatusCode != 401 {
		t.Fatalf("bad token: %d", resp.StatusCode)
	}
}

func TestStrictAuthRejectsBadCredentials(t *testing.T) {
	h, _ := server.New(config.Config{StrictAuth: true, ClientID: "c", ClientSecret: "s", APIUser: "u", APIPassword: "p"},
		store.NewMemory(), []server.Service{tags.New()})
	ts := httptest.NewServer(h)
	defer ts.Close()
	resp, _ := http.PostForm(ts.URL+"/auth/realms/contalocal/protocol/openid-connect/token",
		url.Values{"grant_type": {"password"}, "username": {"u"}, "password": {"wrong"}, "client_id": {"c"}, "client_secret": {"s"}})
	if resp.StatusCode != 401 {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

func TestTagsLifecycle(t *testing.T) {
	c := newClient(t, config.Config{TenantID: "DE", CustomerID: "1"})
	code, out := c.do("POST", "/v1/tags", `{"name":"web","color":"#fff"}`)
	if code != 201 {
		t.Fatalf("create: %d %v", code, out)
	}
	if id := out["data"].([]any)[0].(map[string]any)["tagId"]; id != float64(1) {
		t.Fatalf("tagId = %v", id)
	}
	if d := out["data"].([]any)[0].(map[string]any)["description"]; d != nil {
		t.Fatalf("omitted description should be null: %v", d)
	}
	if code, _ = c.do("POST", "/v1/tags", `{"color":"#fff"}`); code != 400 {
		t.Fatalf("missing name: %d", code)
	}
	_, _ = c.do("POST", "/v1/tags", `{"name":"db","color":"#000"}`)
	if code, _ := c.do("POST", "/v1/tags", `{"name":"web","color":"#fff"}`); code != 409 {
		t.Fatalf("duplicate tag name should be 409: %d", code)
	}

	code, out = c.do("GET", "/v1/tags?size=1&orderBy=name:DESC", "")
	data := out["data"].([]any)
	if code != 200 || len(data) != 1 || data[0].(map[string]any)["name"] != "web" {
		t.Fatalf("list: %d %v", code, out)
	}
	if p := out["_pagination"].(map[string]any); p["totalElements"] != float64(2) || p["totalPages"] != float64(2) {
		t.Fatalf("pagination: %v", p)
	}
	if out["_links"].(map[string]any)["next"] == nil {
		t.Fatal("expected next link")
	}

	if code, _ = c.do("PATCH", "/v1/tags/1", `{"name":"web2"}`); code != 200 {
		t.Fatalf("patch: %d", code)
	}
	_, out = c.do("GET", "/v1/tags/1", "")
	if out["data"].([]any)[0].(map[string]any)["name"] != "web2" {
		t.Fatalf("patch not applied: %v", out)
	}
	if code, _ = c.do("PATCH", "/v1/tags/1", `{"name":"db"}`); code != 409 {
		t.Fatalf("rename to an existing tag name should be 409: %d", code)
	}

	// assignments
	if code, _ = c.do("POST", "/v1/tags/1/assignments/instance/42", ""); code != 201 {
		t.Fatalf("assign: %d", code)
	}
	if code, _ = c.do("POST", "/v1/tags/1/assignments/instance/42", ""); code != 409 {
		t.Fatalf("dup assign: %d", code)
	}
	if code, _ = c.do("POST", "/v1/tags/1/assignments/bogus/42", ""); code != 400 {
		t.Fatalf("bad type: %d", code)
	}
	_, out = c.do("GET", "/v1/tags/1/assignments", "")
	a := out["data"].([]any)[0].(map[string]any)
	if a["tagName"] != "web2" || a["resourceId"] != "42" {
		t.Fatalf("assignment: %v", a)
	}

	// deleting the tag removes assignments
	if code, _ = c.do("DELETE", "/v1/tags/1", ""); code != 204 {
		t.Fatalf("delete: %d", code)
	}
	if code, _ = c.do("GET", "/v1/tags/1", ""); code != 404 {
		t.Fatalf("get deleted: %d", code)
	}
}

func TestSecrets(t *testing.T) {
	c := newClient(t, config.Config{TenantID: "DE", CustomerID: "1"})
	if code, _ := c.do("POST", "/v1/secrets", `{"name":"p","type":"password","value":"weakpass"}`); code != 201 {
		t.Fatalf("8-character password should be accepted: %d", code)
	}
	if code, _ := c.do("POST", "/v1/secrets", `{"name":"short","type":"password","value":"weak"}`); code != 400 {
		t.Fatalf("short password should be rejected: %d", code)
	}
	if code, _ := c.do("POST", "/v1/secrets", `{"name":"p","type":"password","value":"weakpass"}`); code != 409 {
		t.Fatalf("duplicate secret name should be 409: %d", code)
	}
	_, _ = c.do("POST", "/v1/secrets", `{"name":"k","type":"ssh","value":"ssh-ed25519 AAAA test"}`)

	_, out := c.do("GET", "/v1/secrets", "")
	for _, d := range out["data"].([]any) {
		if _, has := d.(map[string]any)["value"]; has {
			t.Fatal("list leaked secret value")
		}
	}
	_, out = c.do("GET", "/v1/secrets/1", "")
	if out["data"].([]any)[0].(map[string]any)["value"] != "weakpass" {
		t.Fatalf("get lacks value: %v", out)
	}
	if code, _ := c.do("GET", "/v1/secrets?type=ssh", ""); code != 200 {
		t.Fatal(code)
	}
	if code, _ := c.do("DELETE", "/v1/secrets/1", ""); code != 204 {
		t.Fatalf("delete: %d", code)
	}
}

func TestNotImplementedAndCoverage(t *testing.T) {
	c := newClient(t, config.Config{})
	code, out := c.do("GET", "/v1/compute/instances", "")
	if code != 501 || !strings.Contains(out["message"].(string), "not implemented") {
		t.Fatalf("got %d %v", code, out)
	}
	resp, _ := http.Get(c.ts.URL + "/_contalocal/coverage")
	var cov struct{ Implemented []any }
	_ = json.NewDecoder(resp.Body).Decode(&cov)
	if len(cov.Implemented) != 14 {
		t.Fatalf("coverage ops = %d", len(cov.Implemented))
	}
}

func TestServiceFilter(t *testing.T) {
	c := newClient(t, config.Config{Services: []string{"tags"}})
	if code, _ := c.do("GET", "/v1/secrets", ""); code != 501 {
		t.Fatalf("secrets should be disabled: %d", code)
	}
	if _, err := server.New(config.Config{Services: []string{"nope"}}, store.NewMemory(), nil); err == nil {
		t.Fatal("unknown service accepted")
	}
}

func tokenFor(t *testing.T, base string) string {
	t.Helper()
	resp, err := http.PostForm(base+"/auth/realms/contalocal/protocol/openid-connect/token",
		url.Values{"grant_type": {"password"}, "username": {"u"}, "password": {"p"}, "client_id": {"c"}, "client_secret": {"s"}})
	if err != nil {
		t.Fatal(err)
	}
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&tok)
	return tok.AccessToken
}

func TestTokensSurviveRestart(t *testing.T) {
	cfg := config.Config{ClientID: "c", ClientSecret: "s", APIPassword: "p"}
	mk := func() *httptest.Server {
		h, _ := server.New(cfg, store.NewMemory(), []server.Service{tags.New()})
		return httptest.NewServer(h)
	}
	first := mk()
	tok := tokenFor(t, first.URL)
	first.Close()
	second := mk() // "restarted" emulator, same configuration
	defer second.Close()
	req, _ := http.NewRequest("GET", second.URL+"/v1/tags", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("x-request-id", rid)
	if resp, _ := http.DefaultClient.Do(req); resp.StatusCode != 200 {
		t.Fatalf("token from before restart rejected: %d", resp.StatusCode)
	}
	// a different secret must not accept it
	cfg.ClientSecret = "other"
	third := mk()
	defer third.Close()
	req2, _ := http.NewRequest("GET", third.URL+"/v1/tags", nil)
	req2.Header.Set("Authorization", "Bearer "+tok)
	req2.Header.Set("x-request-id", rid)
	if resp, _ := http.DefaultClient.Do(req2); resp.StatusCode != 401 {
		t.Fatalf("token accepted under a different secret: %d", resp.StatusCode)
	}
}
