package server_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stefansaftic/contalocal/internal/auth"
	"github.com/stefansaftic/contalocal/internal/catalog"
	"github.com/stefansaftic/contalocal/internal/config"
	"github.com/stefansaftic/contalocal/internal/runtime"
	"github.com/stefansaftic/contalocal/internal/server"
	"github.com/stefansaftic/contalocal/internal/services/domains"
	"github.com/stefansaftic/contalocal/internal/services/iam"
	"github.com/stefansaftic/contalocal/internal/services/instances"
	"github.com/stefansaftic/contalocal/internal/services/secrets"
	"github.com/stefansaftic/contalocal/internal/services/tags"
	"github.com/stefansaftic/contalocal/internal/store"
)

func strictToken(t *testing.T, base, user, pass, cid, secret string) string {
	t.Helper()
	resp, err := http.PostForm(base+auth.TokenPath, url.Values{
		"grant_type": {"password"}, "username": {user}, "password": {pass},
		"client_id": {cid}, "client_secret": {secret},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("token for %s: %d", user, resp.StatusCode)
	}
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tok); err != nil {
		t.Fatal(err)
	}
	return tok.AccessToken
}

func strictClient(t *testing.T) (*client, config.Config) {
	t.Helper()
	cfg := config.Config{
		TenantID: "DE", CustomerID: "1", APIUser: "owner@example.com", APIPassword: "pw",
		ClientID: "cid", ClientSecret: "csecret", StrictAuth: true,
	}
	h, err := server.New(cfg, store.NewMemory(), []server.Service{
		iam.NewUsers(), iam.NewRoles(), iam.NewAccounts(), tags.New(), secrets.New(),
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	c := &client{t: t, ts: ts}
	c.token = strictToken(t, ts.URL, cfg.APIUser, cfg.APIPassword, cfg.ClientID, cfg.ClientSecret)
	return c, cfg
}

// switchTo mints a token for an existing user through /v1/me/action/switchAccount.
func switchTo(t *testing.T, c *client, email string) *client {
	t.Helper()
	code, out := c.do("POST", "/v1/me/action/switchAccount",
		fmt.Sprintf(`{"tenantId":"DE","customerId":"1","email":%q}`, email))
	if code != 200 {
		t.Fatalf("switch to %s: %d %v", email, code, out)
	}
	tok, _ := first(out)["token"].(string)
	if tok == "" {
		t.Fatalf("switch token: %v", out)
	}
	return &client{t: t, ts: c.ts, token: tok}
}

func TestRBACStrictMode(t *testing.T) {
	c, _ := strictClient(t)

	// The owner bypasses role checks (Full Access), even though the seeded owner
	// user carries no role.
	if code, _ := c.do("GET", "/v1/tags", ""); code != 200 {
		t.Fatalf("owner read: %d", code)
	}
	if code, out := c.do("POST", "/v1/tags", `{"name":"web"}`); code != 201 {
		t.Fatalf("owner create: %d %v", code, out)
	}

	// A role that only reads tags.
	code, out := c.do("POST", "/v1/roles",
		`{"name":"Tags reader","admin":false,"accessAllResources":true,"permissions":[{"apiName":"/v1/tags","actions":["READ"]}]}`)
	if code != 201 {
		t.Fatalf("create role: %d %v", code, out)
	}
	roleID := fmtID(first(out)["roleId"])
	code, out = c.do("POST", "/v1/users",
		fmt.Sprintf(`{"firstName":"Tag","lastName":"Reader","email":"reader@example.com","enabled":true,"totp":false,"locale":"en","roles":[%s]}`, roleID))
	if code != 201 {
		t.Fatalf("create reader: %d %v", code, out)
	}

	reader := switchTo(t, c, "reader@example.com")
	if code, _ := reader.do("GET", "/v1/tags", ""); code != 200 {
		t.Fatalf("reader read: %d", code)
	}
	code, out = reader.do("POST", "/v1/tags", `{"name":"nope"}`)
	if code != 403 || out["message"] != "Forbidden resource" {
		t.Fatalf("reader create should be forbidden: %d %v", code, out)
	}
	if code, _ := reader.do("GET", "/v1/secrets", ""); code != 403 {
		t.Fatalf("reader secrets: %d", code)
	}
	if code, _ := reader.do("DELETE", "/v1/tags/1", ""); code != 403 {
		t.Fatalf("reader delete: %d", code)
	}

	// Widening the role takes effect immediately, without a new token.
	code, out = c.do("PUT", "/v1/roles/"+roleID,
		`{"name":"Tags reader","admin":false,"accessAllResources":true,"permissions":[{"apiName":"/v1/tags","actions":["READ","CREATE"]}]}`)
	if code != 200 {
		t.Fatalf("update role: %d %v", code, out)
	}
	if code, out := reader.do("POST", "/v1/tags", `{"name":"reader-tag"}`); code != 201 {
		t.Fatalf("reader create after grant: %d %v", code, out)
	}

	// A user without roles and a disabled user are denied.
	c.do("POST", "/v1/users",
		`{"firstName":"No","lastName":"Role","email":"norole@example.com","enabled":true,"totp":false,"locale":"en"}`)
	if code, _ := switchTo(t, c, "norole@example.com").do("GET", "/v1/tags", ""); code != 403 {
		t.Fatalf("roleless user: %d", code)
	}
	c.do("POST", "/v1/users",
		`{"firstName":"Off","lastName":"User","email":"off@example.com","enabled":false,"totp":false,"locale":"en","roles":[1]}`)
	if code, _ := switchTo(t, c, "off@example.com").do("GET", "/v1/tags", ""); code != 403 {
		t.Fatalf("disabled user: %d", code)
	}

	// The permission catalogue still serves the real list through the roles API.
	code, out = c.do("GET", "/v1/roles/api-permissions?apiName=tags", "")
	if code != 200 || len(out["data"].([]any)) == 0 {
		t.Fatalf("api-permissions: %d %v", code, out)
	}
}

func TestRBACDisabledByDefault(t *testing.T) {
	c := newClient(t, config.Config{})
	if code, out := c.do("POST", "/v1/tags", `{"name":"any-token"}`); code != 201 {
		t.Fatalf("default mode should not enforce roles: %d %v", code, out)
	}
}

// The IAM response and the enforcement use the same catalogue.
func TestRBACPermissionCatalogue(t *testing.T) {
	c, _ := strictClient(t)
	code, out := c.do("GET", "/v1/roles/api-permissions?apiName=/v1/tags", "")
	if code != 200 {
		t.Fatalf("catalogue: %d", code)
	}
	found := false
	for _, raw := range out["data"].([]any) {
		entry := raw.(map[string]any)
		if entry["apiName"] == "/v1/tags/:tagId" {
			found = true
			if len(entry["actions"].([]any)) == 0 {
				t.Fatalf("empty actions: %v", entry)
			}
		}
	}
	if !found {
		t.Fatalf("catalogue lacks /v1/tags/:tagId: %v", out)
	}
}

// The domains DELETE dispatcher serves two operations; authorization must use
// the permission of the operation it actually runs.
func TestRBACDomainDeleteDispatcher(t *testing.T) {
	cfg := config.Config{
		TenantID: "DE", CustomerID: "1", APIUser: "owner@example.com", APIPassword: "pw",
		ClientID: "cid", ClientSecret: "csecret", StrictAuth: true,
	}
	h, err := server.New(cfg, store.NewMemory(), []server.Service{
		iam.NewUsers(), iam.NewRoles(), iam.NewAccounts(), domains.New(),
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	c := &client{t: t, ts: ts}
	c.token = strictToken(t, ts.URL, cfg.APIUser, cfg.APIPassword, cfg.ClientID, cfg.ClientSecret)

	body := `{"handleType":"person","firstName":"A","lastName":"B","email":"a@example.com","gender":"na",` +
		`"address":{"street":"S","streetNumber":"1","city":"C","country":"DE","zipCode":"1"},` +
		`"phone":{"prefix":"+1","number":"1"}}`
	code, out := c.do("POST", "/v1/domains/handles", body)
	if code != 201 {
		t.Fatalf("create handle: %d %v", code, out)
	}
	handleID := first(out)["handleId"].(string)

	code, out = c.do("POST", "/v1/roles",
		`{"name":"Handle deleter","admin":false,"accessAllResources":true,"permissions":[{"apiName":"/v1/domains/handles/:handleId","actions":["DELETE"]}]}`)
	if code != 201 {
		t.Fatalf("create role: %d %v", code, out)
	}
	roleID := fmtID(first(out)["roleId"])
	if code, out := c.do("POST", "/v1/users",
		fmt.Sprintf(`{"firstName":"H","lastName":"D","email":"hd@example.com","enabled":true,"totp":false,"locale":"en","roles":[%s]}`, roleID)); code != 201 {
		t.Fatalf("create user: %d %v", code, out)
	}
	reader := switchTo(t, c, "hd@example.com")

	if code, out := reader.do("DELETE", "/v1/domains/handles/"+handleID, ""); code != 204 {
		t.Fatalf("authorized handle delete: %d %v", code, out)
	}
	if code, _ := reader.do("DELETE", "/v1/domains/example.com/transfer-out", ""); code != 403 {
		t.Fatalf("transfer-out should need its own permission: %d", code)
	}
}

func TestRBACTagScope(t *testing.T) {
	cfg := config.Config{
		TenantID: "DE", CustomerID: "1", APIUser: "owner@example.com", APIPassword: "pw",
		ClientID: "cid", ClientSecret: "csecret", StrictAuth: true,
	}
	st := store.NewMemory()
	h, err := server.New(cfg, st, []server.Service{
		iam.NewUsers(), iam.NewRoles(), iam.NewAccounts(), tags.New(),
		instances.New(runtime.Noop{}),
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	c := &client{t: t, ts: ts}
	c.token = strictToken(t, ts.URL, cfg.APIUser, cfg.APIPassword, cfg.ClientID, cfg.ClientSecret)

	for _, id := range []int64{42, 43} {
		if err := st.Put(catalog.CollInstances, fmt.Sprint(id), store.Doc{
			"instanceId": id, "status": "running", "name": "vmd" + fmt.Sprint(id),
		}); err != nil {
			t.Fatal(err)
		}
	}

	code, out := c.do("POST", "/v1/tags", `{"name":"allowed"}`)
	if code != 201 {
		t.Fatalf("create tag: %d %v", code, out)
	}
	tagID := fmtID(first(out)["tagId"])
	if code, out := c.do("POST", "/v1/tags/"+tagID+"/assignments/instance/42", ""); code != 201 {
		t.Fatalf("assign tag: %d %v", code, out)
	}

	code, out = c.do("POST", "/v1/roles", fmt.Sprintf(`{
		"name":"Tagged reader","admin":false,"accessAllResources":false,
		"permissions":[
			{"apiName":"/v1/compute/instances/:instanceId","actions":["READ"],"resources":[%s]},
			{"apiName":"/v1/compute/instances","actions":["READ"],"resources":[%s]}
		]}`, tagID, tagID))
	if code != 201 {
		t.Fatalf("create role: %d %v", code, out)
	}
	roleID := fmtID(first(out)["roleId"])
	if code, out := c.do("POST", "/v1/users", fmt.Sprintf(
		`{"firstName":"T","lastName":"R","email":"tagged@example.com","enabled":true,"totp":false,"locale":"en","roles":[%s]}`, roleID)); code != 201 {
		t.Fatalf("create user: %d %v", code, out)
	}
	reader := switchTo(t, c, "tagged@example.com")

	if code, out := reader.do("GET", "/v1/compute/instances/42", ""); code != 200 {
		t.Fatalf("tagged instance: %d %v", code, out)
	}
	if code, _ := reader.do("GET", "/v1/compute/instances/43", ""); code != 403 {
		t.Fatalf("untagged instance should be forbidden: %d", code)
	}
	if code, _ := reader.do("GET", "/v1/compute/instances", ""); code != 200 {
		t.Fatalf("list should be allowed (not filtered): %d", code)
	}
}
