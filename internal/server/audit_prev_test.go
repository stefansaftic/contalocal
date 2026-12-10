package server_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"

	"github.com/stefansaftic/contalocal/internal/audit"
	"github.com/stefansaftic/contalocal/internal/config"
	"github.com/stefansaftic/contalocal/internal/server"
	"github.com/stefansaftic/contalocal/internal/services/iam"
	"github.com/stefansaftic/contalocal/internal/services/tags"
	"github.com/stefansaftic/contalocal/internal/store"
)

func tokenForUser(t *testing.T, base, user string) string {
	t.Helper()
	resp, err := http.PostForm(base+"/auth/realms/contalocal/protocol/openid-connect/token",
		url.Values{"grant_type": {"password"}, "username": {user}, "password": {"p"},
			"client_id": {"c"}, "client_secret": {"s"}})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&tok)
	return tok.AccessToken
}

func TestAuditPrevAndChangedBy(t *testing.T) {
	cfg := config.Config{TenantID: "DE", CustomerID: "1", APIUser: "owner@example.com", ClientID: "cid", ClientSecret: "csecret"}
	h, err := server.New(cfg, store.NewMemory(), []server.Service{
		tags.New(), iam.NewUsers(), audit.New(),
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	c := &client{t: t, ts: ts, token: tokenFor(t, ts.URL)}

	code, out := c.do("POST", "/v1/tags", `{"name":"web","color":"#123456"}`)
	if code != 201 {
		t.Fatalf("create tag: %d %v", code, out)
	}
	tid := fmtID(first(out)["tagId"])

	if code, out := c.do("PATCH", "/v1/tags/"+tid, `{"name":"web2"}`); code != 200 {
		t.Fatalf("patch tag: %d %v", code, out)
	}
	code, out = c.do("GET", "/v1/tags/audits?tagId="+tid, "")
	if code != 200 || len(out["data"].([]any)) != 2 {
		t.Fatalf("tag audits: %d %v", code, out)
	}
	newest := first(out)
	changes := newest["changes"].(map[string]any)
	prev := changes["prev"].(map[string]any)
	if prev["name"] != "web" || prev["color"] != "#123456" {
		t.Fatalf("changes.prev: %v", prev)
	}
	if changes["new"].(map[string]any)["name"] != "web2" {
		t.Fatalf("changes.new: %v", changes["new"])
	}
	if newest["action"] != "UPDATED" {
		t.Fatalf("action: %v", newest["action"])
	}

	if code, _ := c.do("DELETE", "/v1/tags/"+tid, ""); code != 204 {
		t.Fatalf("delete tag: %d", code)
	}
	_, out = c.do("GET", "/v1/tags/audits?tagId="+tid, "")
	deleted := first(out)
	dch := deleted["changes"].(map[string]any)
	if deleted["action"] != "DELETED" {
		t.Fatalf("delete action: %v", deleted["action"])
	}
	if dch["prev"].(map[string]any)["name"] != "web2" {
		t.Fatalf("delete prev: %v", dch)
	}
	if _, has := dch["new"]; has {
		t.Fatalf("delete should not carry changes.new: %v", dch)
	}

	// A second user's token must be attributed in changedBy/username.
	code, out = c.do("POST", "/v1/users",
		`{"firstName":"Sub","lastName":"User","email":"sub@example.com","enabled":true,"totp":false,"locale":"en"}`)
	if code != 201 {
		t.Fatalf("create user: %d %v", code, out)
	}
	uid, _ := first(out)["userId"].(string)
	sub := &client{t: t, ts: ts, token: tokenForUser(t, ts.URL, "sub@example.com")}
	if code, out := sub.do("POST", "/v1/tags", `{"name":"sub-tag"}`); code != 201 {
		t.Fatalf("sub create tag: %d %v", code, out)
	}
	_, out = c.do("GET", "/v1/tags/audits", "")
	entry := first(out)
	if entry["changedBy"] != uid || entry["username"] != "sub@example.com" {
		t.Fatalf("attribution: changedBy=%v username=%v want %s", entry["changedBy"], entry["username"], uid)
	}
}

func fmtID(v any) string {
	switch t := v.(type) {
	case float64:
		return strconv.Itoa(int(t))
	case string:
		return t
	}
	return ""
}
