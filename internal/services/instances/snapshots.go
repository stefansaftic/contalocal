package instances

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/stefansaftic/contalocal/internal/catalog"
	"github.com/stefansaftic/contalocal/internal/httpx"
	"github.com/stefansaftic/contalocal/internal/server"
	"github.com/stefansaftic/contalocal/internal/services/images"
	"github.com/stefansaftic/contalocal/internal/store"
)

// Snapshots implements /v1/compute/instances/{instanceId}/snapshots. It shares
// the instance state machine, because rollback changes instance state.
type Snapshots struct{ inst *Service }

func NewSnapshots(inst *Service) *Snapshots { return &Snapshots{inst: inst} }

func (*Snapshots) Name() string { return "snapshots" }

func (x *Snapshots) Register(r *server.Router, d server.Deps) {
	x.inst.ensure(d)
	const base = "/v1/compute/instances/{instanceId}/snapshots"
	r.Handle("GET", base, x.list)
	r.Handle("POST", base, x.create)
	r.Handle("GET", base+"/{snapshotId}", x.get)
	r.Handle("PATCH", base+"/{snapshotId}", x.update)
	r.Handle("DELETE", base+"/{snapshotId}", x.delete)
	r.Handle("POST", base+"/{snapshotId}/rollback", x.rollback)
}

type snapBody struct {
	Name        *string `json:"name"`
	Description *string `json:"description"`
}

func (b snapBody) validate(requireName bool) []string {
	var out []string
	if b.Name == nil {
		if requireName {
			// The live validator reports every name rule for a missing name.
			out = append(out,
				"Snapshot name must contain only letters, numbers, spaces, dashes.",
				"name must be shorter than or equal to 30 characters",
				"name must be longer than or equal to 1 characters",
				"name must be a string",
			)
		}
	} else {
		name := *b.Name
		if name == "" || !validSnapshotName(name) {
			out = append(out, "Snapshot name must contain only letters, numbers, spaces, dashes.")
		}
		if len(name) > 30 {
			out = append(out, "name must be shorter than or equal to 30 characters")
		}
		if name == "" {
			out = append(out, "name must be longer than or equal to 1 characters")
		}
	}
	if b.Description != nil && len(*b.Description) > 255 {
		out = append(out, "description must be shorter than or equal to 255 characters")
	}
	return out
}

// validSnapshotName reports whether name uses only the characters the live API
// accepts: letters, numbers, spaces and dashes.
func validSnapshotName(name string) bool {
	for _, c := range name {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == ' ', c == '-':
		default:
			return false
		}
	}
	return true
}

func (x *Snapshots) instance(w http.ResponseWriter, r *http.Request) (int64, store.Doc, bool) {
	return x.inst.find(w, r)
}

func (x *Snapshots) forInstance(id int64) []store.Doc {
	all, _ := x.inst.d.Store.List(catalog.CollSnapshots)
	out := all[:0]
	for _, sn := range all {
		if f, ok := sn["instanceId"].(float64); ok && int64(f) == id {
			out = append(out, sn)
		}
	}
	return out
}

func (x *Snapshots) find(w http.ResponseWriter, r *http.Request) (int64, store.Doc, store.Doc, bool) {
	id, inst, ok := x.instance(w, r)
	if !ok {
		return 0, nil, nil, false
	}
	sn, found, err := x.inst.d.Store.Get(catalog.CollSnapshots, snapKey(id, r.PathValue("snapshotId")))
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return 0, nil, nil, false
	}
	if !found {
		httpx.Error(w, 404, "Entry Snapshot not found by snapshotId = "+r.PathValue("snapshotId"))
		return 0, nil, nil, false
	}
	return id, inst, sn, true
}

func link(id int64, sid string) string {
	return fmt.Sprintf("/v1/compute/instances/%d/snapshots/%s", id, sid)
}

func (x *Snapshots) list(w http.ResponseWriter, r *http.Request) {
	id, _, ok := x.instance(w, r)
	if !ok {
		return
	}
	var out []map[string]any
	for _, sn := range x.forInstance(id) {
		if n := r.URL.Query().Get("name"); n != "" && !has(sn["name"], n) {
			continue
		}
		out = append(out, httpx.Public(sn))
	}
	httpx.List(w, r, out)
}

func (x *Snapshots) create(w http.ResponseWriter, r *http.Request) {
	id, inst, ok := x.instance(w, r)
	if !ok {
		return
	}
	var b snapBody
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	if msgs := b.validate(true); len(msgs) > 0 {
		httpx.ErrorMessages(w, 400, msgs)
		return
	}
	if err := allow(inst, "running", "stopped"); err != nil {
		httpx.Error(w, 409, err.Error())
		return
	}
	// The live API enforces the plan's snapshot slots and returns 402 when they
	// are full: Cloud VPS 4 has one, 6 has two, 8-18 have three, Plus plans
	// have five, and Storage VPS/VDS have none.
	if prod, ok := catalog.FindProduct(str(inst["productId"])); ok && len(x.forInstance(id)) >= prod.Snapshots {
		httpx.Error(w, 402, fmt.Sprintf("Total snapshots exceed the total max limit of %d snapshots", prod.Snapshots))
		return
	}
	// ids look like "snap<unix seconds>"; bump on collision within one instance
	taken := map[string]bool{}
	for _, sn := range x.forInstance(id) {
		taken[str(sn["snapshotId"])] = true
	}
	now := x.inst.d.Now().UTC()
	ts := now.Unix()
	sid := fmt.Sprintf("snap%d", ts)
	for taken[sid] {
		ts++
		sid = fmt.Sprintf("snap%d", ts)
	}
	seq, _ := x.inst.d.Store.NextID(catalog.CollSnapshots)
	sp, err := x.inst.spec(id)
	if err != nil {
		httpx.Error(w, 404, "Instance not found")
		return
	}
	if err := x.inst.drv.Snapshot(r.Context(), sp, sid); err != nil {
		httpx.Error(w, 500, "runtime snapshot failed: "+err.Error())
		return
	}
	imgName := ""
	if im, ok := images.Lookup(x.inst.d.Store, str(inst["imageId"])); ok {
		imgName = str(im["name"])
	}
	desc := ""
	if b.Description != nil {
		desc = *b.Description
	}
	doc := store.Doc{
		"tenantId": x.inst.d.Cfg.TenantID, "customerId": x.inst.d.Cfg.CustomerID,
		"snapshotId": sid, "name": *b.Name, "description": desc, "instanceId": id,
		"createdDate":    now.Format(timeFmt),
		"autoDeleteDate": now.Add(30 * 24 * time.Hour).Format(timeFmt),
		"imageId":        inst["imageId"], "imageName": imgName,
		"_seq": seq,
	}
	if err := x.inst.d.Store.Put(catalog.CollSnapshots, snapKey(id, sid), doc); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.Single(w, 201, httpx.Public(doc), link(id, sid))
}

func (x *Snapshots) get(w http.ResponseWriter, r *http.Request) {
	id, _, sn, ok := x.find(w, r)
	if !ok {
		return
	}
	httpx.Single(w, 200, httpx.Public(sn), link(id, str(sn["snapshotId"])))
}

func (x *Snapshots) update(w http.ResponseWriter, r *http.Request) {
	id, _, sn, ok := x.find(w, r)
	if !ok {
		return
	}
	var b snapBody
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	if msgs := b.validate(false); len(msgs) > 0 {
		httpx.ErrorMessages(w, 400, msgs)
		return
	}
	if b.Name != nil {
		sn["name"] = *b.Name
	}
	if b.Description != nil {
		sn["description"] = *b.Description
	}
	if err := x.inst.d.Store.Put(catalog.CollSnapshots, snapKey(id, str(sn["snapshotId"])), sn); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.Single(w, 200, httpx.Public(sn), link(id, str(sn["snapshotId"])))
}

func (x *Snapshots) delete(w http.ResponseWriter, r *http.Request) {
	id, _, sn, ok := x.find(w, r)
	if !ok {
		return
	}
	sid := str(sn["snapshotId"])
	if _, err := x.inst.d.Store.Delete(catalog.CollSnapshots, snapKey(id, sid)); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	_ = x.inst.drv.DeleteSnapshot(r.Context(), id, sid)
	httpx.NoContent(w)
}

// rollback restores the instance from a snapshot. Like the real API it also
// deletes every snapshot that is newer than the one rolled back to.
func (x *Snapshots) rollback(w http.ResponseWriter, r *http.Request) {
	id, _, sn, ok := x.find(w, r)
	if !ok {
		return
	}
	sid := str(sn["snapshotId"])
	_, g, err := x.inst.m.mutate(id, true, func(d store.Doc) (bool, error) {
		if err := allow(d, "running", "stopped", "rescue", "error"); err != nil {
			return false, err
		}
		// The live API keeps reporting "running" during a rollback; only the
		// final step flips the status if it fails or finishes from another state.
		delete(d, "errorMessage")
		return true, nil
	})
	if err != nil {
		x.inst.fail(w, err)
		return
	}
	seq, _ := sn["_seq"].(float64)
	for _, other := range x.forInstance(id) {
		if o, _ := other["_seq"].(float64); o > seq {
			osid := str(other["snapshotId"])
			_, _ = x.inst.d.Store.Delete(catalog.CollSnapshots, snapKey(id, osid))
			_ = x.inst.drv.DeleteSnapshot(context.Background(), id, osid)
		}
	}
	x.inst.m.run(id, g, []step{{"running", func(ctx context.Context) error {
		sp, err := x.inst.spec(id)
		if err != nil {
			return err
		}
		return x.inst.drv.Rollback(ctx, sp, sid)
	}}})
	httpx.JSON(w, 200, map[string]any{"_links": map[string]string{"self": link(id, sid) + "/rollback"}})
}
