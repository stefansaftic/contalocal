package troubleshooting

import (
	"net/http"
	"time"

	"github.com/stefansaftic/contalocal/internal/httpx"
	"github.com/stefansaftic/contalocal/internal/store"
)

// instanceNode is the in-memory form of one started check inside a collection.
type instanceNode struct {
	checkID       int64
	templateID    int64
	runConcurrent bool
	ignoreErrors  bool
	status        string
	children      []*instanceNode
}

func (s *Service) instantiate(nodes []templateNode, objectType, objectID string, collectionID int64, now time.Time) ([]*instanceNode, []any, error) {
	out := make([]*instanceNode, 0, len(nodes))
	checks := []any{}
	for _, tn := range nodes {
		tmpl, ok := checkTemplateByID(tn.checkTemplateID)
		if !ok {
			tmpl = checkTemplate{id: tn.checkTemplateID, name: "Unknown check", objectType: objectType}
		}
		doc, err := s.newCheck(tmpl, objectType, objectID, collectionID, now)
		if err != nil {
			return nil, nil, err
		}
		node := &instanceNode{
			checkID:       asInt(doc["checkId"]),
			templateID:    tn.checkTemplateID,
			runConcurrent: tn.runConcurrent,
			ignoreErrors:  tn.ignoreErrors,
			status:        str(doc["status"]),
		}
		checks = append(checks, httpx.Public(doc))
		if len(tn.children) > 0 {
			children, nested, err := s.instantiate(tn.children, objectType, objectID, collectionID, now)
			if err != nil {
				return nil, nil, err
			}
			node.children = children
			checks = append(checks, nested...)
		}
		out = append(out, node)
	}
	return out, checks, nil
}

func renderNodes(nodes []*instanceNode) []any {
	out := make([]any, 0, len(nodes))
	for _, n := range nodes {
		m := map[string]any{
			"checkId": n.checkID, "checkTemplateId": n.templateID,
			"runConcurrent": n.runConcurrent, "ignoreErrors": n.ignoreErrors,
		}
		if len(n.children) > 0 {
			m["checkTemplates"] = renderNodes(n.children)
		}
		out = append(out, m)
	}
	return out
}

func statusRank(s string) int {
	switch s {
	case "failed":
		return 3
	case "warn":
		return 2
	case "skipped":
		return 1
	}
	return 0
}

func statusFor(rank int) string {
	switch rank {
	case 3:
		return "failed"
	case 2:
		return "warn"
	case 1:
		return "skipped"
	}
	return "successful"
}

// aggregate takes the worst non-ignored check status, so a collection with any
// failed check is failed and one with only warnings is warn.
func aggregate(nodes []*instanceNode) string {
	worst, seen := 0, false
	var walk func([]*instanceNode, bool)
	walk = func(ns []*instanceNode, ignored bool) {
		for _, n := range ns {
			ign := ignored || n.ignoreErrors
			if !ign {
				seen = true
				if r := statusRank(n.status); r > worst {
					worst = r
				}
			}
			walk(n.children, ign)
		}
	}
	walk(nodes, false)
	if !seen {
		return "successful"
	}
	return statusFor(worst)
}

func filterChecks(list any, excluded map[string]bool) []any {
	arr, _ := list.([]any)
	out := make([]any, 0, len(arr))
	for _, v := range arr {
		m, _ := v.(map[string]any)
		if m != nil && excluded[str(m["status"])] {
			continue
		}
		out = append(out, v)
	}
	return out
}

func (s *Service) createCollection(w http.ResponseWriter, r *http.Request) {
	var b struct {
		ObjectType *string `json:"objectType"`
		ObjectID   *string `json:"objectId"`
		TemplateID *int64  `json:"checkCollectionTemplateId"`
	}
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	if b.TemplateID == nil {
		httpx.ErrorMessages(w, 400, []string{"checkCollectionTemplateId should not be empty"})
		return
	}
	var objectType, objectID string
	if b.ObjectType != nil {
		objectType = *b.ObjectType
	}
	if b.ObjectID != nil {
		objectID = *b.ObjectID
	}
	if msgs := validateObject(objectType, objectID); len(msgs) > 0 {
		httpx.ErrorMessages(w, 400, msgs)
		return
	}
	tmpl, ok := collectionTemplateByID(*b.TemplateID)
	if !ok {
		httpx.ErrorMessages(w, 400, []string{"checkCollectionTemplateId must be an existing check collection template"})
		return
	}
	id, err := s.d.Store.NextID(collCollections)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	now := s.now()
	doc := store.Doc{
		"tenantId": s.d.Cfg.TenantID, "customerId": s.d.Cfg.CustomerID,
		"checkCollectionId": id, "checkCollectionTemplateId": tmpl.id,
		"internal": false, "objectType": objectType, "objectId": objectID,
		"status": "queued", "checks": []any{}, "checkTemplates": []any{},
		"createdDate": now.Format(timeFmt), "modifiedDate": now.Format(timeFmt),
	}
	nodes, checks, err := s.instantiate(tmpl.checks, objectType, objectID, id, now)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	doc["checkTemplates"] = renderNodes(nodes)
	doc["checks"] = checks
	doc["status"] = aggregate(nodes)
	doc["modifiedDate"] = s.now().Format(timeFmt)
	if err := s.d.Store.Put(collCollections, key(id), doc); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.Single(w, 201, httpx.Public(doc), s.link("check-collections", id))
}

func (s *Service) listCollections(w http.ResponseWriter, r *http.Request) {
	docs, err := s.d.Store.List(collCollections)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	q := r.URL.Query()
	excluded := excludedStatuses(q)
	out := make([]map[string]any, 0, len(docs))
	for _, d := range docs {
		if v := q.Get("objectType"); v != "" && str(d["objectType"]) != v {
			continue
		}
		if v := q.Get("objectId"); v != "" && str(d["objectId"]) != v {
			continue
		}
		if v := q.Get("checkCollectionTemplateId"); v != "" && str(d["checkCollectionTemplateId"]) != v {
			continue
		}
		if !inWindow(str(d["createdDate"]), q, "creation") || !inWindow(str(d["modifiedDate"]), q, "modification") {
			continue
		}
		view := httpx.Public(d)
		if len(excluded) > 0 {
			view["checks"] = filterChecks(d["checks"], excluded)
		}
		out = append(out, view)
	}
	newestFirst(out, "checkCollectionId")
	httpx.List(w, r, out)
}

func (s *Service) getCollection(w http.ResponseWriter, r *http.Request) {
	d, ok := s.find(w, collCollections, r.PathValue("checkCollectionId"), "Check Collection", "checkCollectionId")
	if !ok {
		return
	}
	view := httpx.Public(d)
	if excluded := excludedStatuses(r.URL.Query()); len(excluded) > 0 {
		view["checks"] = filterChecks(d["checks"], excluded)
	}
	httpx.Single(w, 200, view, s.link("check-collections", d["checkCollectionId"]))
}

func (s *Service) cancelCollection(w http.ResponseWriter, r *http.Request) {
	if !decodeCancel(w, r) {
		return
	}
	d, ok := s.find(w, collCollections, r.PathValue("checkCollectionId"), "Check Collection", "checkCollectionId")
	if !ok {
		return
	}
	id := asInt(d["checkCollectionId"])
	now := s.now()
	docs, err := s.d.Store.List(collChecks)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	checks := []any{}
	for _, cd := range docs {
		if asInt(cd["checkCollectionId"]) != id {
			continue
		}
		cd["status"] = "cancelled"
		cd["modifiedDate"] = now.Format(timeFmt)
		if err := s.d.Store.Put(collChecks, key(asInt(cd["checkId"])), cd); err != nil {
			httpx.Error(w, 500, err.Error())
			return
		}
		checks = append(checks, httpx.Public(cd))
	}
	d["status"] = "cancelled"
	d["modifiedDate"] = now.Format(timeFmt)
	d["checks"] = checks
	if err := s.d.Store.Put(collCollections, key(id), d); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.Single(w, 200, httpx.Public(d), s.link("check-collections", id))
}
