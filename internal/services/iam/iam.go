// Package iam implements /v1/users and /v1/roles.
//
// The emulator seeds one owner user (the configured API user) and two default
// roles on first use. Roles and users are stored and validated, but they are
// not used to authorise requests: any valid token may call any endpoint.
package iam

import (
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"fmt"
	"strconv"
	"sync"

	"github.com/stefansaftic/contalocal/internal/server"
	"github.com/stefansaftic/contalocal/internal/store"
)

// defaultRolesJSON is the real default-role list captured from the API.
//
//go:embed default_roles.json
var defaultRolesJSON []byte

const (
	collUsers = "users"
	collRoles = "roles"
	collTags  = "tags"
	timeFmt   = "2006-01-02T15:04:05.000Z"

	ownerID       = "00000000-0000-4000-8000-0000000000aa"
	customRoleIDs = 10000 // custom role ids are customRoleIDs + counter
)

// core is shared by the users and roles services.
type core struct {
	d  server.Deps
	mu *sync.Mutex
}

func str(v any) string { s, _ := v.(string); return s }

func key(id int64) string { return strconv.FormatInt(id, 10) }

func newUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func ids(d store.Doc, field string) []int64 {
	var out []int64
	arr, _ := d[field].([]any)
	for _, v := range arr {
		if f, ok := v.(float64); ok {
			out = append(out, int64(f))
		}
	}
	return out
}

// seed creates the default roles and the owner user if the store is empty.
// Callers hold c.mu.
func (c *core) seed() error {
	roles, err := c.d.Store.List(collRoles)
	if err != nil {
		return err
	}
	if len(roles) == 0 {
		var defaults []store.Doc
		if err := json.Unmarshal(defaultRolesJSON, &defaults); err != nil {
			return err
		}
		for _, r := range defaults {
			r["tenantId"], r["customerId"] = c.d.Cfg.TenantID, c.d.Cfg.CustomerID
			id, _ := r["roleId"].(float64)
			if err := c.d.Store.Put(collRoles, key(int64(id)), r); err != nil {
				return err
			}
		}
	}
	users, err := c.d.Store.List(collUsers)
	if err != nil || len(users) > 0 {
		return err
	}
	return c.d.Store.Put(collUsers, ownerID, store.Doc{
		"tenantId": c.d.Cfg.TenantID, "customerId": c.d.Cfg.CustomerID, "userId": ownerID,
		"firstName": "Local", "lastName": "Owner", "email": c.d.Cfg.APIUser, "emailVerified": true,
		"enabled": true, "totp": false, "secondaryEmail": false, "secondaryEmailAddress": nil,
		"locale": "en", "owner": true, "sendInvoiceEmail": false, "_default": true,
		"_roles": []any{},
	})
}
