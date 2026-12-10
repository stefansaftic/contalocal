// Package instances implements /v1/compute/instances: CRUD, lifecycle actions,
// reinstall and cancel, driven by an async state machine and a runtime driver.
package instances

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/stefansaftic/contalocal/internal/addressing"
	"github.com/stefansaftic/contalocal/internal/catalog"
	"github.com/stefansaftic/contalocal/internal/httpx"
	"github.com/stefansaftic/contalocal/internal/runtime"
	"github.com/stefansaftic/contalocal/internal/server"
	"github.com/stefansaftic/contalocal/internal/services/dns"
	"github.com/stefansaftic/contalocal/internal/services/firewalls"
	"github.com/stefansaftic/contalocal/internal/services/images"
	"github.com/stefansaftic/contalocal/internal/services/networks"
	"github.com/stefansaftic/contalocal/internal/services/secrets"
	"github.com/stefansaftic/contalocal/internal/store"
)

const (
	Coll     = "instances"
	idOffset = addressing.IDOffset
	timeFmt  = "2006-01-02T15:04:05.000Z"
)

var errNotFound = errors.New("instance not found")

var regions = catalog.Regions

type Service struct {
	d   server.Deps
	drv runtime.Driver
	m   *machine
}

func New(drv runtime.Driver) *Service { return &Service{drv: drv} }

func (*Service) Name() string { return "instances" }

// ensure initialises shared state once; the snapshots service calls it too so
// both share one state machine regardless of registration order.
func (s *Service) ensure(d server.Deps) {
	if s.m == nil {
		s.d = d
		s.m = newMachine(d.Store, d.Cfg.Latency)
	}
}

func (s *Service) Register(r *server.Router, d server.Deps) {
	s.ensure(d)
	r.HandleOpen("GET", "/_contalocal/instances/{instanceId}/connection", s.connection)
	r.HandleOpen("DELETE", "/_contalocal/instances/{instanceId}", s.adminDelete)
	s.reconcile()
	r.Handle("GET", "/v1/compute/instances", s.list)
	r.Handle("POST", "/v1/compute/instances", s.create)
	r.Handle("GET", "/v1/compute/instances/{instanceId}", s.get)
	r.Handle("PATCH", "/v1/compute/instances/{instanceId}", s.patch)
	r.Handle("PUT", "/v1/compute/instances/{instanceId}", s.reinstall)
	r.Handle("POST", "/v1/compute/instances/{instanceId}/cancel", s.cancel)
	r.Handle("POST", "/v1/compute/instances/{instanceId}/upgrade", s.upgrade)
	r.Handle("GET", "/v1/compute/instances/{instanceId}/products/available", s.availableProducts)
	r.Handle("GET", "/v1/compute/instances/{instanceId}/regionChange/check", s.regionChangeCheck)
	r.Handle("POST", "/v1/compute/instances/{instanceId}/regionChange", s.regionChange)
	for _, a := range []string{"start", "stop", "restart", "shutdown", "rescue", "resetPassword"} {
		r.Handle("POST", "/v1/compute/instances/{instanceId}/actions/"+a, s.action(a))
	}
}

// ---- requests ----

type createBody struct {
	ImageID       *string        `json:"imageId"`
	ProductID     *string        `json:"productId"`
	Region        *string        `json:"region"`
	SSHKeys       []int64        `json:"sshKeys"`
	RootPassword  *int64         `json:"rootPassword"`
	UserData      string         `json:"userData"`
	Period        *int           `json:"period"`
	DisplayName   *string        `json:"displayName"`
	DefaultUser   *string        `json:"defaultUser"`
	ApplicationID string         `json:"applicationId"`
	AddOns        map[string]any `json:"addOns"`
	// GuestRuntime is an emulator extension: "container" (lightweight) or
	// "systemd" (full init). Empty keeps the server default.
	GuestRuntime *string `json:"guestRuntime"`
}

// guestRuntime validates a per-instance runtime override.
func guestRuntime(v string) (string, bool) {
	switch v {
	case "", "container", "systemd":
		return v, true
	}
	return "", false
}

func validUser(u string) bool { return u == "root" || u == "admin" || u == "administrator" }

func (s *Service) create(w http.ResponseWriter, r *http.Request) {
	var b createBody
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	if b.Period == nil {
		httpx.Error(w, 400, "period should not be empty")
		return
	}
	switch *b.Period {
	case 1, 3, 6, 12, 24:
	default:
		httpx.Error(w, 400, "period must be one of: 1, 12, 24")
		return
	}
	imageID, productID, region, user := catalog.DefaultImageID, catalog.DefaultProductID, "EU", "admin"
	if b.ImageID != nil {
		imageID = *b.ImageID
	}
	if b.ProductID != nil {
		productID = *b.ProductID
	}
	if b.Region != nil {
		region = *b.Region
	}
	if b.DefaultUser != nil {
		user = *b.DefaultUser
	}
	if !validUser(user) {
		httpx.Error(w, 400, "defaultUser must be one of: root, admin, administrator")
		return
	}
	reg, ok := regions[region]
	if !ok {
		httpx.Error(w, 400, "unknown region "+region)
		return
	}
	img, ok := images.Lookup(s.d.Store, imageID)
	if !ok {
		httpx.Error(w, 400, "imageId "+imageID+" does not exist")
		return
	}
	prod, ok := catalog.FindProduct(productID)
	if !ok {
		httpx.Error(w, 400, "productId "+productID+" is not available")
		return
	}
	if _, _, err := s.resolveSecrets(b.SSHKeys, b.RootPassword); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	gr := ""
	if b.GuestRuntime != nil {
		var ok bool
		if gr, ok = guestRuntime(*b.GuestRuntime); !ok {
			httpx.Error(w, 400, "guestRuntime must be one of: container, systemd")
			return
		}
	}

	n, err := s.d.Store.NextID(Coll)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	id := idOffset + n
	name := instanceName(id)
	display := ""
	if b.DisplayName != nil {
		display = *b.DisplayName
	}
	keys := b.SSHKeys
	if keys == nil {
		keys = []int64{}
	}
	addOns := []any{}
	for _, k := range sortedKeys(b.AddOns) {
		if k == "addonsIds" {
			if ids, ok := b.AddOns[k].([]any); ok {
				for _, v := range ids {
					if f, ok := v.(float64); ok {
						addOns = withAddOn(addOns, int64(f))
					}
				}
			}
			continue
		}
		if id, known := catalog.AddOnIDs[k]; known {
			addOns = withAddOn(addOns, id)
		}
	}
	now := s.d.Now().UTC().Truncate(time.Second).Format(timeFmt)
	var appID any
	if b.ApplicationID != "" {
		appID = b.ApplicationID
	}
	doc := store.Doc{
		"tenantId": s.d.Cfg.TenantID, "customerId": s.d.Cfg.CustomerID,
		"additionalIps": []any{}, "name": name, "displayName": display,
		"instanceId": id, "dataCenter": reg[1], "region": region, "regionName": reg[0],
		"productId": prod.ID, "imageId": img["imageId"],
		"ipConfig": ipConfig(id), "macAddress": mac(id),
		"ramMb": prod.RAMMb, "cpuCores": prod.CPUCores, "osType": img["osType"], "diskMb": prod.DiskMb,
		"sshKeys": keys, "createdDate": now, "cancelDate": nil,
		"status": "provisioning", "vHostId": 1000 + n%1000, "vHostNumber": 1000 + n%1000,
		"vHostName": fmt.Sprintf("m%d", 1000+n%1000),
		"addOns":    addOns, "productType": prod.Type, "productName": prod.Name,
		"defaultUser": user, "applicationId": appID,
		"gpuVendor": nil, "gpuModel": nil,
		"_userData": b.UserData, "_rootPassword": b.RootPassword,
	}
	if gr != "" {
		doc["_guestRuntime"] = gr
	}
	g, err := s.m.begin(id, doc)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	// The real API provisions reverse DNS for the primary IPv4 and IPv6 as
	// <name>.contalocal.internal as soon as the instance exists.
	if err := dns.EnsureInstance(s.d.Store, s.d.Cfg, doc); err != nil {
		log.Printf("instances: could not create PTR records for %d: %v", id, err)
	}
	resp := map[string]any{
		"tenantId": doc["tenantId"], "customerId": doc["customerId"], "instanceId": id,
		"createdDate": now, "imageId": doc["imageId"], "productId": prod.ID, "region": region,
		"addOns": addOns, "osType": doc["osType"], "status": "provisioning", "sshKeys": keys,
	}
	s.m.run(id, g, []step{
		{"installing", nil},
		{"running", func(ctx context.Context) error { return s.drvCreate(ctx, id) }},
	})
	httpx.Single(w, 201, resp, "/v1/compute/instances/"+key(id))
}

func (s *Service) list(w http.ResponseWriter, r *http.Request) {
	docs, err := s.d.Store.List(Coll)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	q := r.URL.Query()
	set := func(k string) map[string]bool {
		out := map[string]bool{}
		for _, p := range strings.Split(q.Get(k), ",") {
			if p = strings.TrimSpace(p); p != "" {
				out[p] = true
			}
		}
		return out
	}
	statuses, products, ids := set("status"), set("productIds"), set("instanceIds")
	if v := q.Get("instanceId"); v != "" {
		ids[v] = true
	}
	kept := docs[:0]
	for _, d := range docs {
		if len(statuses) > 0 && !statuses[str(d["status"])] {
			continue
		}
		if len(products) > 0 && !products[str(d["productId"])] {
			continue
		}
		if len(ids) > 0 && !ids[fmt.Sprint(int64(d["instanceId"].(float64)))] {
			continue
		}
		if v := q.Get("region"); v != "" && d["region"] != v {
			continue
		}
		if v := q.Get("name"); v != "" && !has(d["name"], v) {
			continue
		}
		if v := q.Get("displayName"); v != "" && !has(d["displayName"], v) {
			continue
		}
		if v := q.Get("search"); v != "" && !has(d["name"], v) && !has(d["displayName"], v) {
			continue
		}
		kept = append(kept, public(d))
	}
	httpx.List(w, r, kept)
}

func (s *Service) get(w http.ResponseWriter, r *http.Request) {
	id, d, ok := s.find(w, r)
	if !ok {
		return
	}
	httpx.Single(w, 200, public(d), "/v1/compute/instances/"+key(id))
}

// availableProducts returns the upgrade options for an instance. The real API
// returns an empty list for the products this emulator supports.
func (s *Service) availableProducts(w http.ResponseWriter, r *http.Request) {
	id, _, ok := s.find(w, r)
	if !ok {
		return
	}
	httpx.JSON(w, 200, map[string]any{
		"data":   []any{},
		"_links": map[string]string{"self": "/v1/compute/instances/" + key(id) + "/products/available"},
	})
}

// regionChangeCheck returns 204 when the instance could be moved; the emulator
// never blocks a region change.
func (s *Service) regionChangeCheck(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.find(w, r); !ok {
		return
	}
	httpx.NoContent(w)
}

// regionChange accepts a region change request and applies it immediately. The
// real API hands the request to a CMS and returns a support ticket number; the
// emulator stores the new region on the instance so clients observe the move.
func (s *Service) regionChange(w http.ResponseWriter, r *http.Request) {
	id, _, ok := s.find(w, r)
	if !ok {
		return
	}
	var b struct {
		Region string `json:"region"`
		Method string `json:"method"`
	}
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	region, method := strings.TrimSpace(b.Region), strings.TrimSpace(b.Method)
	if region == "" {
		httpx.ErrorMessages(w, 400, []string{"region should not be empty"})
		return
	}
	if method == "" {
		httpx.ErrorMessages(w, 400, []string{"method should not be empty"})
		return
	}
	code := ""
	for k := range regions {
		if strings.EqualFold(k, region) {
			code = k
			break
		}
	}
	if code == "" {
		httpx.ErrorMessages(w, 400, []string{"unknown region " + region})
		return
	}
	target := regions[code]
	if _, _, err := s.m.mutate(id, false, func(d store.Doc) (bool, error) {
		if err := allow(d, "running", "stopped", "rescue", "error"); err != nil {
			return false, err
		}
		d["region"], d["regionName"], d["dataCenter"] = code, target[0], target[1]
		return true, nil
	}); err != nil {
		s.fail(w, err)
		return
	}
	n, err := s.d.Store.NextID("region-change-tickets")
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.Single(w, 200, map[string]any{
		"tenantId": s.d.Cfg.TenantID, "customerId": s.d.Cfg.CustomerID,
		"ticketNumber": 100000 + n,
	}, "/v1/compute/instances/"+key(id)+"/regionChange")
}

func (s *Service) patch(w http.ResponseWriter, r *http.Request) {
	id, _, ok := s.find(w, r)
	if !ok {
		return
	}
	var b struct {
		DisplayName *string `json:"displayName"`
	}
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	d, _, err := s.m.mutate(id, false, func(d store.Doc) (bool, error) {
		if b.DisplayName == nil {
			return false, nil
		}
		d["displayName"] = *b.DisplayName
		return true, nil
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	httpx.Single(w, 200, s.idDate(d), "/v1/compute/instances/"+key(id))
}

type reinstallBody struct {
	ImageID       *string `json:"imageId"`
	SSHKeys       []int64 `json:"sshKeys"`
	RootPassword  *int64  `json:"rootPassword"`
	UserData      string  `json:"userData"`
	DefaultUser   *string `json:"defaultUser"`
	ApplicationID string  `json:"applicationId"`
	// GuestRuntime is an emulator extension: "container" or "systemd".
	// Omitted keeps the instance's current runtime; "" resets it to the default.
	GuestRuntime *string `json:"guestRuntime"`
}

func (s *Service) reinstall(w http.ResponseWriter, r *http.Request) {
	id, _, ok := s.find(w, r)
	if !ok {
		return
	}
	var b reinstallBody
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	if b.ImageID == nil {
		httpx.Error(w, 400, "imageId should not be empty")
		return
	}
	img, ok := images.Lookup(s.d.Store, *b.ImageID)
	if !ok {
		httpx.Error(w, 400, "imageId "+*b.ImageID+" does not exist")
		return
	}
	if b.DefaultUser != nil && !validUser(*b.DefaultUser) {
		httpx.Error(w, 400, "defaultUser must be one of: root, admin, administrator")
		return
	}
	if _, _, err := s.resolveSecrets(b.SSHKeys, b.RootPassword); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	gr, grSet := "", false
	if b.GuestRuntime != nil {
		var ok bool
		if gr, ok = guestRuntime(*b.GuestRuntime); !ok {
			httpx.Error(w, 400, "guestRuntime must be one of: container, systemd")
			return
		}
		grSet = true
	}
	d, g, err := s.m.mutate(id, true, func(d store.Doc) (bool, error) {
		if err := allow(d, "running", "stopped", "rescue", "error"); err != nil {
			return false, err
		}
		d["imageId"], d["osType"] = img["imageId"], img["osType"]
		d["status"] = "installing"
		delete(d, "errorMessage")
		keys := b.SSHKeys
		if keys == nil {
			keys = []int64{}
		}
		d["sshKeys"], d["_userData"], d["_rootPassword"] = keys, b.UserData, b.RootPassword
		if b.DefaultUser != nil {
			d["defaultUser"] = *b.DefaultUser
		}
		if grSet {
			if gr == "" {
				delete(d, "_guestRuntime")
			} else {
				d["_guestRuntime"] = gr
			}
		}
		d["applicationId"] = b.ApplicationID
		return true, nil
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	s.m.run(id, g, []step{
		{"running", func(ctx context.Context) error {
			sp, err := s.spec(id)
			if err != nil {
				return err
			}
			return s.drv.Reinstall(ctx, sp)
		}},
		{"running", func(ctx context.Context) error {
			return networks.ApplyPending(ctx, s.d.Store, s.drv, id, "reinstall")
		}},
	})
	httpx.Single(w, 200, s.idDate(d), "/v1/compute/instances/"+key(id))
}

// action builds the handler for POST .../actions/<name>.
func (s *Service) action(name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, doc, ok := s.find(w, r)
		if !ok {
			return
		}
		var body struct {
			SSHKeys      []int64 `json:"sshKeys"`
			RootPassword *int64  `json:"rootPassword"`
			UserData     string  `json:"userData"`
		}
		if name == "rescue" || name == "resetPassword" {
			if r.ContentLength != 0 {
				if err := httpx.Decode(r, &body); err != nil {
					httpx.Error(w, 400, err.Error())
					return
				}
			}
			if _, _, err := s.resolveSecrets(body.SSHKeys, body.RootPassword); err != nil {
				httpx.Error(w, 400, err.Error())
				return
			}
		}
		var steps []step
		var from []string
		initial := ""
		switch name {
		case "start":
			from = []string{"stopped"}
			steps = []step{{"running", func(c context.Context) error { return s.drv.Start(c, id) }}}
		case "stop", "shutdown":
			from = []string{"running", "rescue"}
			steps = []step{{"stopped", func(c context.Context) error { return s.drv.Stop(c, id) }}}
		case "restart":
			from = []string{"running", "stopped"}
			steps = []step{
				{"running", func(c context.Context) error { return s.drv.Restart(c, id) }},
				{"running", func(c context.Context) error {
					return networks.ApplyPending(c, s.d.Store, s.drv, id, "restart")
				}},
			}
		case "rescue":
			from = []string{"running", "stopped"}
			steps = []step{{"rescue", func(c context.Context) error {
				sp, err := s.spec(id)
				if err != nil {
					return err
				}
				return s.drv.Rescue(c, sp)
			}}}
		case "resetPassword":
			from, initial = []string{"running", "stopped", "rescue"}, "reset_password"
			steps = []step{{"running", func(c context.Context) error {
				sp, err := s.spec(id)
				if err != nil {
					return err
				}
				return s.drv.ResetPassword(c, sp)
			}}}
		}
		_, g, err := s.m.mutate(id, true, func(d store.Doc) (bool, error) {
			if err := allow(d, from...); err != nil {
				return false, err
			}
			if body.SSHKeys != nil {
				d["sshKeys"] = body.SSHKeys
			}
			if body.RootPassword != nil {
				d["_rootPassword"] = body.RootPassword
			}
			if body.UserData != "" {
				d["_userData"] = body.UserData
			}
			if initial != "" {
				d["status"] = initial
			}
			return true, nil
		})
		if err != nil {
			var c conflict
			if errors.As(err, &c) {
				switch {
				case name == "start" && str(doc["status"]) == "running":
					httpx.Error(w, 400, "Bad Request Instance is already running!")
					return
				case (name == "stop" || name == "shutdown") && str(doc["status"]) == "stopped":
					httpx.Error(w, 400, "Bad Request Instance is already stopped!")
					return
				}
			}
			s.fail(w, err)
			return
		}
		s.m.run(id, g, steps)
		httpx.Single(w, 201, map[string]any{
			"tenantId": s.d.Cfg.TenantID, "customerId": s.d.Cfg.CustomerID,
			"instanceId": id, "action": name,
		}, fmt.Sprintf("/v1/compute/instances/%d/actions/%s", id, name))
	}
}

// cancel sets the cancellation date. Unlike the real API (which keeps the
// instance until the end of the billing period), a date of today or earlier,
// which is also the default, removes the instance right away so local
// Terraform destroys free their resources.
func (s *Service) cancel(w http.ResponseWriter, r *http.Request) {
	id, doc, ok := s.find(w, r)
	if !ok {
		return
	}
	var b struct {
		CancelDate string `json:"cancelDate"`
	}
	if r.ContentLength != 0 {
		if err := httpx.Decode(r, &b); err != nil {
			httpx.Error(w, 400, err.Error())
			return
		}
	}
	today := s.d.Now().UTC().Truncate(24 * time.Hour)
	date := today
	if b.CancelDate != "" {
		t, err := parseDate(b.CancelDate)
		if err != nil {
			httpx.Error(w, 400, "cancelDate must be YYYY-MM-DD")
			return
		}
		date = t
	}
	if _, _, err := s.m.mutate(id, false, func(d store.Doc) (bool, error) {
		d["cancelDate"] = date.Format("2006-01-02")
		return true, nil
	}); err != nil {
		s.fail(w, err)
		return
	}
	if !date.After(today) {
		if err := s.drv.Destroy(context.Background(), id); err != nil {
			httpx.Error(w, 500, "runtime destroy failed: "+err.Error())
			return
		}
		s.m.remove(id)
		s.cleanupDependents(id, doc)
	}
	httpx.Single(w, 201, map[string]any{
		"tenantId": s.d.Cfg.TenantID, "customerId": s.d.Cfg.CustomerID,
		"instanceId": id, "cancelDate": date.Format("2006-01-02"),
	}, "/v1/compute/instances/"+key(id))
}

// ---- helpers ----

func parseDate(v string) (time.Time, error) {
	for _, l := range []string{"2006-01-02", "2-1-2006"} {
		if t, err := time.Parse(l, v); err == nil {
			return t, nil
		}
	}
	return time.Time{}, errors.New("bad date")
}

type conflict string

func (c conflict) Error() string { return string(c) }

func allow(d store.Doc, from ...string) error {
	cur := str(d["status"])
	for _, f := range from {
		if cur == f {
			return nil
		}
	}
	return conflict(fmt.Sprintf("instance is %q; operation requires one of: %s", cur, strings.Join(from, ", ")))
}

func (s *Service) fail(w http.ResponseWriter, err error) {
	var c conflict
	switch {
	case errors.Is(err, errNotFound):
		httpx.Error(w, 404, "Instance not found")
	case errors.As(err, &c):
		httpx.Error(w, 409, c.Error())
	default:
		httpx.Error(w, 500, err.Error())
	}
}

func (s *Service) find(w http.ResponseWriter, r *http.Request) (int64, store.Doc, bool) {
	raw := r.PathValue("instanceId")
	notFound := "Entry Instances not found by instanceId = " + raw
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		httpx.Error(w, 404, notFound)
		return 0, nil, false
	}
	d, ok, err := s.d.Store.Get(Coll, key(id))
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return 0, nil, false
	}
	if !ok {
		httpx.Error(w, 404, notFound)
		return 0, nil, false
	}
	return id, d, true
}

// resolveSecrets validates referenced secret ids and returns their values.
func (s *Service) resolveSecrets(sshKeys []int64, rootPw *int64) ([]string, string, error) {
	var keys []string
	for _, id := range sshKeys {
		if id == 0 { // clients (e.g. the Terraform provider) send 0 for "not set"
			continue
		}
		d, ok, _ := s.d.Store.Get(secrets.Coll, key(id))
		if !ok || d["type"] != "ssh" {
			return nil, "", fmt.Errorf("sshKeys: secret %d does not exist or is not of type ssh", id)
		}
		keys = append(keys, str(d["value"]))
	}
	pw := ""
	if rootPw != nil && *rootPw != 0 { // 0 means "not set", as sent by the Terraform provider
		d, ok, _ := s.d.Store.Get(secrets.Coll, key(*rootPw))
		if !ok || d["type"] != "password" {
			return nil, "", fmt.Errorf("rootPassword: secret %d does not exist or is not of type password", *rootPw)
		}
		pw = str(d["value"])
	}
	return keys, pw, nil
}

// spec builds the driver Spec from the stored instance.
func (s *Service) spec(id int64) (runtime.Spec, error) {
	d, ok, err := s.d.Store.Get(Coll, key(id))
	if err != nil || !ok {
		return runtime.Spec{}, errNotFound
	}
	var keyIDs []int64
	if arr, ok := d["sshKeys"].([]any); ok {
		for _, v := range arr {
			if f, ok := v.(float64); ok {
				keyIDs = append(keyIDs, int64(f))
			}
		}
	}
	var pwID *int64
	if f, ok := d["_rootPassword"].(float64); ok {
		v := int64(f)
		pwID = &v
	}
	keys, pw, _ := s.resolveSecrets(keyIDs, pwID) // secrets deleted since: best effort
	imgID := str(d["imageId"])
	nets, _ := s.d.Store.List(catalog.CollNetworks)
	var refs []runtime.NetworkRef
	for _, n := range nets {
		if members, ok := n["_members"].([]any); ok {
			for _, m := range members {
				if f, ok := m.(float64); ok && int64(f) == id {
					refs = append(refs, runtime.NetworkRef{ID: int64(n["privateNetworkId"].(float64)), CIDR: str(n["cidr"]), IP: memberIP(n, id)})
				}
			}
		}
	}
	ports := make([]runtime.PortMapping, 0, len(s.d.Cfg.PublishPorts)+1)
	seenPort := map[int]bool{}
	for _, p := range s.d.Cfg.PublishPorts {
		ports = append(ports, runtime.PortMapping{Container: p.Container, Host: p.Host})
		seenPort[p.Container] = true
	}
	// The edge proxy needs to reach the workload even on engines where the
	// emulator process cannot dial a container IP directly.
	if s.d.Cfg.EdgeAddr != "" && s.d.Cfg.EdgePort > 0 && !seenPort[s.d.Cfg.EdgePort] {
		ports = append(ports, runtime.PortMapping{Container: s.d.Cfg.EdgePort})
	}
	public, _ := publicAddr(id)
	sp := runtime.Spec{PrivateNetworks: refs, PublicIP: public, PublicIPv6: addressing.PublicIPv6(id),
		Firewall:   firewalls.RulesFor(s.d.Store, id),
		InstanceID: id, Name: str(d["name"]), ImageID: imgID,
		CPUCores: int(d["cpuCores"].(float64)), RAMMb: int(d["ramMb"].(float64)), DiskMb: int(d["diskMb"].(float64)),
		SSHKeys: keys, RootPassword: pw, UserData: str(d["_userData"]), DefaultUser: str(d["defaultUser"]),
		Region: str(d["region"]), DataCenter: str(d["dataCenter"]),
		ProductID: str(d["productId"]), ProductName: str(d["productName"]),
		FQDN:           dns.InstanceFQDN(s.d.Cfg, str(d["name"])),
		GuestRuntime:   runtimeFor(d, s.d.Cfg.GuestRuntime),
		PublishPorts:   ports,
		APIURL:         apiURL(s.d.Cfg.Addr),
		S3URL:          s.d.Cfg.S3InternalURL,
		S3AccessKey:    s.d.Cfg.S3AccessKey,
		S3SecretKey:    s.d.Cfg.S3SecretKey,
		ResourceLimits: s.d.Cfg.ResourceLimits,
	}
	if s.d.Cfg.S3CACert != "" {
		if pem, err := os.ReadFile(s.d.Cfg.S3CACert); err == nil {
			sp.S3CACert = string(pem)
		}
	}
	if i, ok := catalog.FindImage(imgID); ok {
		sp.ImageName, sp.DockerImage = i.Name, i.DockerImage
	} else if c, ok := images.Lookup(s.d.Store, imgID); ok {
		sp.ImageName = str(c["name"])
	}
	return sp, nil
}

func (s *Service) drvCreate(ctx context.Context, id int64) error {
	sp, err := s.spec(id)
	if err != nil {
		return err
	}
	return s.drv.Create(ctx, sp)
}

func (s *Service) idDate(d store.Doc) map[string]any {
	return map[string]any{
		"tenantId": d["tenantId"], "customerId": d["customerId"],
		"instanceId": d["instanceId"], "createdDate": d["createdDate"],
	}
}

// apiURL is the emulator endpoint reachable from inside a container. Docker
// Desktop, OrbStack and host-gateway-aware Linux engines all resolve
// host.docker.internal.
func apiURL(addr string) string {
	port := "4580"
	if _, p, err := net.SplitHostPort(addr); err == nil && p != "" && p != "0" {
		port = p
	}
	return "http://host.docker.internal:" + port
}

// instanceName mirrors the real naming: instanceId 123456789 is vmd456789.
func instanceName(id int64) string {
	return fmt.Sprintf("vmd%d", id-idOffset)
}

// public strips internal (underscore-prefixed) fields from a stored instance.
func public(d store.Doc) map[string]any {
	out := make(map[string]any, len(d))
	for k, v := range d {
		if !strings.HasPrefix(k, "_") {
			out[k] = v
		}
	}
	// The live API omits sshKeys entirely until at least one key is configured.
	switch v := out["sshKeys"].(type) {
	case []any:
		if len(v) == 0 {
			delete(out, "sshKeys")
		}
	case []int64:
		if len(v) == 0 {
			delete(out, "sshKeys")
		}
	case nil:
		delete(out, "sshKeys")
	}
	return out
}

// runtimeFor returns the instance's guest runtime override or the default.
func runtimeFor(d store.Doc, def string) string {
	if v := str(d["_guestRuntime"]); v != "" {
		return v
	}
	return def
}

func publicAddr(id int64) (ip, gateway string) {
	return addressing.PublicIPv4(id)
}

// memberIP returns the private address stored for an instance in a network
// document, if one was assigned.
func memberIP(d store.Doc, id int64) string {
	m, _ := d["_memberIps"].(map[string]any)
	v, _ := m[strconv.FormatInt(id, 10)].(string)
	return v
}

func ipConfig(id int64) map[string]any {
	ip, gw := publicAddr(id)
	return map[string]any{
		"v4": map[string]any{
			"ip": ip, "netmaskCidr": 24,
			"gateway": gw,
		},
		"v6": map[string]any{
			"ip":          addressing.PublicIPv6(id),
			"netmaskCidr": 64, "gateway": "fe80::1",
		},
	}
}

func mac(id int64) string {
	n := id - idOffset
	return fmt.Sprintf("02:00:00:%02X:%02X:%02X", byte(n>>16), byte(n>>8), byte(n))
}

func str(v any) string { s, _ := v.(string); return s }

func has(v any, sub string) bool {
	return strings.Contains(strings.ToLower(str(v)), strings.ToLower(sub))
}

// connection reports how to SSH into the instance (docker runtime only).
func (s *Service) connection(w http.ResponseWriter, r *http.Request) {
	id, d, ok := s.find(w, r)
	if !ok {
		return
	}
	cn, ok := s.drv.(runtime.Connector)
	if !ok {
		httpx.Error(w, 501, "runtime "+s.drv.Name()+" has no network access; use CONTA_LOCAL_RUNTIME=docker")
		return
	}
	c, err := cn.Connection(r.Context(), id)
	if err != nil {
		httpx.Error(w, 404, "no running workload for this instance: "+err.Error())
		return
	}
	if c.User == "" {
		c.User = str(d["defaultUser"])
	}
	fqdn := dns.InstanceFQDN(s.d.Cfg, str(d["name"]))
	edgeURL := ""
	if s.d.Cfg.EdgeAddr != "" {
		port := "8080"
		if _, p, err := net.SplitHostPort(s.d.Cfg.EdgeAddr); err == nil && p != "" {
			port = p
		}
		edgeURL = fmt.Sprintf("http://%s.%s:%s/", str(d["name"]), strings.Trim(s.d.Cfg.EdgeHost, "."), port)
	}
	httpx.JSON(w, 200, map[string]any{
		"host": c.Host, "port": c.Port, "user": c.User, "running": c.Running,
		"fqdn": fqdn, "edge": edgeURL, "ports": c.Ports,
		"ssh": fmt.Sprintf("ssh -p %d %s@%s", c.Port, c.User, c.Host),
	})
}

// cleanupDependents removes an instance's snapshots, private network
// memberships and reverse DNS records.
func (s *Service) cleanupDependents(id int64, doc store.Doc) {
	if err := dns.RemoveInstance(s.d.Store, doc); err != nil {
		log.Printf("instances: could not remove PTR records for %d: %v", id, err)
	}
	snaps, _ := s.d.Store.List(catalog.CollSnapshots)
	for _, sn := range snaps {
		if f, ok := sn["instanceId"].(float64); ok && int64(f) == id {
			sid := str(sn["snapshotId"])
			_, _ = s.d.Store.Delete(catalog.CollSnapshots, snapKey(id, sid))
			_ = s.drv.DeleteSnapshot(context.Background(), id, sid)
		}
	}
	nets, _ := s.d.Store.List(catalog.CollNetworks)
	for _, n := range nets {
		members, _ := n["_members"].([]any)
		kept := make([]any, 0, len(members))
		for _, m := range members {
			if f, ok := m.(float64); !ok || int64(f) != id {
				kept = append(kept, m)
			}
		}
		if len(kept) != len(members) {
			n["_members"] = kept
			if ips, ok := n["_memberIps"].(map[string]any); ok {
				delete(ips, key(id))
			}
			_ = s.d.Store.Put(catalog.CollNetworks, key(int64(n["privateNetworkId"].(float64))), n)
		}
	}
}

func snapKey(instanceID int64, snapshotID string) string { return key(instanceID) + "/" + snapshotID }

// knownResources reports which runtime-visible resources the store still holds.
func (s *Service) knownResources() runtime.Known {
	ids := func(coll, field string) map[int64]bool {
		out := map[int64]bool{}
		docs, _ := s.d.Store.List(coll)
		for _, d := range docs {
			if f, ok := d[field].(float64); ok {
				out[int64(f)] = true
			}
		}
		return out
	}
	inst, nets := ids(catalog.CollInstances, "instanceId"), ids(catalog.CollNetworks, "privateNetworkId")
	snaps := map[string]bool{}
	docs, _ := s.d.Store.List(catalog.CollSnapshots)
	for _, d := range docs {
		if f, ok := d["instanceId"].(float64); ok {
			snaps[snapKey(int64(f), str(d["snapshotId"]))] = true
		}
	}
	return runtime.Known{
		Instance: func(id int64) bool { return inst[id] },
		Network:  func(id int64) bool { return nets[id] },
		Snapshot: func(i int64, sid string) bool { return snaps[snapKey(i, sid)] },
	}
}

// reconcile drops runtime resources (containers, networks, snapshot images)
// that no longer exist in the API.
func (s *Service) reconcile() {
	rc, ok := s.drv.(runtime.Reconciler)
	if !ok {
		return
	}
	if err := rc.Reconcile(context.Background(), s.knownResources()); err != nil {
		log.Printf("instances: runtime reconcile failed: %v", err)
	}
}

// Reset implements server.Resetter: remove every runtime resource.
func (s *Service) Reset() error {
	if rc, ok := s.drv.(runtime.Reconciler); ok {
		none := runtime.Known{
			Instance: func(int64) bool { return false }, Network: func(int64) bool { return false },
			Snapshot: func(int64, string) bool { return false },
		}
		return rc.Reconcile(context.Background(), none)
	}
	return nil
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// withAddOn appends add-on id (quantity 1) unless it is already present.
func withAddOn(addOns []any, id int64) []any {
	for _, a := range addOns {
		if m, ok := a.(map[string]any); ok && m["id"] == id {
			return addOns
		}
	}
	return append(addOns, map[string]any{"id": id, "quantity": 1})
}

// upgrade adds the private-networking and/or backup add-on. Product upgrades
// (offerId) are not implemented. Re-requesting an add-on the instance already
// has returns 409, like the live API.
func (s *Service) upgrade(w http.ResponseWriter, r *http.Request) {
	id, _, ok := s.find(w, r)
	if !ok {
		return
	}
	var b map[string]json.RawMessage
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	if _, product := b["offerId"]; product {
		httpx.Error(w, 501, "product upgrades (offerId) are not implemented by contalocal; only the privateNetworking and backup add-ons")
		return
	}
	var want []int64
	for _, name := range []string{"privateNetworking", "backup"} {
		if _, has := b[name]; has {
			want = append(want, catalog.AddOnIDs[name])
		}
	}
	if len(want) == 0 {
		httpx.Error(w, 400, "Bad Request Please do not provide an empty request body.")
		return
	}
	d, _, err := s.m.mutate(id, false, func(d store.Doc) (bool, error) {
		if err := allow(d, "running", "stopped", "rescue", "error"); err != nil {
			return false, err
		}
		cur, _ := d["addOns"].([]any)
		for _, w := range want {
			for _, a := range cur {
				m, ok := a.(map[string]any)
				if !ok {
					continue
				}
				f, ok := m["id"].(float64)
				if !ok || int64(f) != w {
					continue
				}
				label := "Private Networking"
				if w == catalog.AddOnIDs["backup"] {
					label = "Backup"
				}
				return false, conflict(fmt.Sprintf("This instance with instanceId %d alredy has the addon for %s.", id, label))
			}
		}
		// stored numbers come back as float64; normalise before comparing
		norm := make([]any, 0, len(cur)+len(want))
		for _, a := range cur {
			if m, ok := a.(map[string]any); ok {
				if f, ok := m["id"].(float64); ok {
					norm = withAddOn(norm, int64(f))
				}
			}
		}
		for _, w := range want {
			norm = withAddOn(norm, w)
		}
		d["addOns"] = norm
		return true, nil
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	httpx.Single(w, 200, s.idDate(d), "/v1/compute/instances/"+key(id))
}

// adminDelete removes an instance immediately (emulator-only; not part of the
// emulated API). It exists because the official Terraform provider and cntb
// cannot currently send "cancel instance" (see README, Compatibility).
func (s *Service) adminDelete(w http.ResponseWriter, r *http.Request) {
	id, doc, ok := s.find(w, r)
	if !ok {
		return
	}
	if err := s.drv.Destroy(r.Context(), id); err != nil {
		httpx.Error(w, 500, "runtime destroy failed: "+err.Error())
		return
	}
	s.m.remove(id)
	s.cleanupDependents(id, doc)
	httpx.NoContent(w)
}
