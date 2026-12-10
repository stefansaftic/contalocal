package rbac

import (
	"testing"

	"github.com/stefansaftic/contalocal/internal/store"
)

func TestPermissionName(t *testing.T) {
	for in, want := range map[string]string{
		"/v1/tags/{tagId}": "/v1/tags/:tagId",
		"/v1/tags/{tagId}/assignments/{resourceType}/{resourceId}": "/v1/tags/:tagId/assignments/:resourceType/:resourceId",
		"/v1/compute/instances/{instanceId}/actions/start":         "/v1/compute/instances/:instanceId/actions/start",
		"/v1/tags":        "/v1/tags",
		"/v1/tags/:tagId": "/v1/tags/:tagId",
	} {
		if got := PermissionName(in); got != want {
			t.Fatalf("PermissionName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRequiredActionUsesCatalogue(t *testing.T) {
	c := New(store.NewMemory(), "owner@example.com")
	cases := []struct {
		api, method, want string
	}{
		// A POST that updates, per the documented catalogue.
		{"/v1/compute/instances/:instanceId/cancel", "POST", "UPDATE"},
		{"/v1/tags", "GET", "READ"},
		{"/v1/tags", "POST", "CREATE"},
		{"/v1/secrets/:secretId", "PATCH", "UPDATE"},
		{"/v1/secrets/:secretId", "DELETE", "DELETE"},
		{"/v1/users/client/secret", "PUT", "UPDATE"},
		// Not in the catalogue: fall back to the HTTP method.
		{"/v1/troubleshooting/checks", "POST", "CREATE"},
		{"/v1/troubleshooting/checks", "GET", "READ"},
	}
	for _, tc := range cases {
		if got := c.requiredAction(tc.api, tc.method); got != tc.want {
			t.Fatalf("%s %s: action = %s, want %s", tc.method, tc.api, got, tc.want)
		}
	}
}

func TestAllow(t *testing.T) {
	st := store.NewMemory()
	mustPut := func(coll, id string, doc store.Doc) {
		t.Helper()
		if err := st.Put(coll, id, doc); err != nil {
			t.Fatal(err)
		}
	}
	mustPut(collUsers, "owner", store.Doc{
		"userId": "owner", "email": "owner@example.com", "enabled": true, "owner": true,
		"_roles": []any{},
	})
	mustPut(collUsers, "reader", store.Doc{
		"userId": "reader", "email": "reader@example.com", "enabled": true, "owner": false,
		"_roles": []any{float64(8)},
	})
	mustPut(collUsers, "admin", store.Doc{
		"userId": "admin", "email": "admin@example.com", "enabled": true, "owner": false,
		"_roles": []any{float64(9)},
	})
	mustPut(collUsers, "disabled", store.Doc{
		"userId": "disabled", "email": "disabled@example.com", "enabled": false, "owner": false,
		"_roles": []any{float64(9)},
	})
	mustPut(collUsers, "norole", store.Doc{
		"userId": "norole", "email": "norole@example.com", "enabled": true, "owner": false,
		"_roles": []any{},
	})
	mustPut(collRoles, "8", store.Doc{
		"roleId": float64(8), "admin": false, "accessAllResources": true,
		"permissions": []any{
			map[string]any{"apiName": "/v1/tags", "actions": []any{"READ"}},
			// Written in mux notation; must still match the catalogue's :tagId.
			map[string]any{"apiName": "/v1/secrets/{secretId}", "actions": []any{"READ"}},
		},
	})
	mustPut(collRoles, "9", store.Doc{
		"roleId": float64(9), "admin": true, "accessAllResources": true,
		"permissions": []any{},
	})

	c := New(st, "owner@example.com")
	cases := []struct {
		name, subject, method, pattern string
		want                           bool
	}{
		{"owner user", "owner@example.com", "DELETE", "/v1/tags/{tagId}", true},
		{"configured owner before seed", "owner@example.com", "POST", "/v1/users", true},
		{"unknown subject", "ghost@example.com", "GET", "/v1/tags", false},
		{"granted read", "reader@example.com", "GET", "/v1/tags", true},
		{"missing create", "reader@example.com", "POST", "/v1/tags", false},
		{"other api", "reader@example.com", "GET", "/v1/firewalls", false},
		{"concrete read", "reader@example.com", "GET", "/v1/secrets/{secretId}", true},
		{"brace notation", "reader@example.com", "GET", "/v1/secrets/{secretId}", true},
		{"brace notation denies write", "reader@example.com", "PATCH", "/v1/secrets/{secretId}", false},
		{"admin role", "admin@example.com", "POST", "/v1/users", true},
		{"disabled user", "disabled@example.com", "GET", "/v1/tags", false},
		{"user without roles", "norole@example.com", "GET", "/v1/tags", false},
		{"user id subject", "reader", "GET", "/v1/tags", true},
	}
	for _, tc := range cases {
		if got := c.Allow(tc.subject, tc.method, tc.pattern); got != tc.want {
			t.Fatalf("%s: Allow(%q, %s %s) = %v, want %v",
				tc.name, tc.subject, tc.method, tc.pattern, got, tc.want)
		}
	}
}
