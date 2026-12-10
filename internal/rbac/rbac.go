// Package rbac enforces the role permissions of the emulated IAM API.
//
// The documented model maps every operation to an apiName (a path template such
// as /v1/tags/:tagId) and an action (CREATE, READ, UPDATE, DELETE). A role
// grants apiName/action pairs and admin roles grant everything. Enforcement is
// opt-in through CONTA_LOCAL_STRICT_AUTH so the default emulator keeps accepting
// any token, which is what makes `cntb` and Terraform work without setup.
package rbac

import (
	_ "embed"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/stefansaftic/contalocal/internal/store"
)

// apiPermissionsJSON is the real GET /v1/roles/api-permissions list. It is also
// the action catalogue: the path template in the document is the permission a
// role has to grant.
//
//go:embed api_permissions.json
var apiPermissionsJSON []byte

const (
	collUsers = "users"
	collRoles = "roles"
)

// Permission is one entry of the public permission catalogue.
type Permission struct {
	APIName string   `json:"apiName"`
	Actions []string `json:"actions"`
}

var (
	permissionsOnce sync.Once
	permissions     []Permission
)

// Permissions returns the permission catalogue in its documented order.
func Permissions() []Permission {
	permissionsOnce.Do(func() {
		_ = json.Unmarshal(apiPermissionsJSON, &permissions)
	})
	return permissions
}

var (
	braceParam = regexp.MustCompile(`\{([^}/]+)\}`)
)

// PermissionName converts a route pattern to the apiName used by roles and the
// permission catalogue.
func PermissionName(pattern string) string {
	return braceParam.ReplaceAllString(pattern, ":$1")
}

// permissionKey normalises either notation, so a role written with {name} still
// matches the catalogue's :name.
func permissionKey(name string) string {
	if strings.Contains(name, "{") {
		return PermissionName(name)
	}
	return name
}

// Checker answers whether a token subject may perform an operation.
type Checker struct {
	store   store.Store
	owner   string
	catalog map[string][]string
}

// New builds a checker over the IAM collections. owner is the configured API
// user, who is allowed everything even before the IAM seed has run.
func New(st store.Store, owner string) *Checker {
	catalog := make(map[string][]string, len(Permissions()))
	for _, p := range Permissions() {
		catalog[permissionKey(p.APIName)] = p.Actions
	}
	return &Checker{store: st, owner: owner, catalog: catalog}
}

// Allow reports whether subject may call method on the route pattern.
func (c *Checker) Allow(subject, method, pattern string) bool {
	user, ok := c.user(subject)
	if !ok {
		// Before the IAM data is seeded there is only the configured owner.
		return strings.EqualFold(subject, c.owner)
	}
	if enabled, ok := user["enabled"].(bool); ok && !enabled {
		return false
	}
	if owner, _ := user["owner"].(bool); owner {
		return true
	}
	api := permissionKey(pattern)
	action := c.requiredAction(api, method)
	for _, id := range intList(user["_roles"]) {
		role, ok, err := c.store.Get(collRoles, strconv.FormatInt(id, 10))
		if err != nil || !ok {
			continue
		}
		if admin, _ := role["admin"].(bool); admin {
			return true
		}
		if roleGrants(role, api, action) {
			return true
		}
	}
	return false
}

// requiredAction picks the action an operation needs. The catalogue wins when
// it lists a single action, because not every operation follows its HTTP method
// (cancel instance is a POST that needs UPDATE). Unknown paths fall back to the
// method.
func (c *Checker) requiredAction(api, method string) string {
	byMethod := map[string]string{
		"GET": "READ", "POST": "CREATE", "PUT": "UPDATE", "PATCH": "UPDATE", "DELETE": "DELETE",
	}[method]
	actions := c.catalog[api]
	if len(actions) == 0 {
		return byMethod
	}
	for _, a := range actions {
		if a == byMethod {
			return byMethod
		}
	}
	return actions[0]
}

func (c *Checker) user(subject string) (store.Doc, bool) {
	if subject == "" {
		return nil, false
	}
	users, err := c.store.List(collUsers)
	if err != nil {
		return nil, false
	}
	for _, u := range users {
		if strings.EqualFold(str(u["email"]), subject) || str(u["userId"]) == subject {
			return u, true
		}
	}
	return nil, false
}

// roleGrants reports whether a role's permissions cover api+action. Tag-scoped
// resources are stored but not applied; see the README.
func roleGrants(role store.Doc, api, action string) bool {
	perms, _ := role["permissions"].([]any)
	for _, p := range perms {
		m, _ := p.(map[string]any)
		if permissionKey(str(m["apiName"])) != api {
			continue
		}
		for _, a := range stringList(m["actions"]) {
			if a == action {
				return true
			}
		}
	}
	return false
}

func intList(v any) []int64 {
	arr, _ := v.([]any)
	out := make([]int64, 0, len(arr))
	for _, e := range arr {
		switch n := e.(type) {
		case float64:
			out = append(out, int64(n))
		case int64:
			out = append(out, n)
		}
	}
	return out
}

func stringList(v any) []string {
	arr, _ := v.([]any)
	out := make([]string, 0, len(arr))
	for _, e := range arr {
		if s, ok := e.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func str(v any) string {
	s, _ := v.(string)
	return s
}
