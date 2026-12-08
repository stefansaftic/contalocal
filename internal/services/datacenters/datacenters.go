// Package datacenters implements GET /v1/data-centers (used by `cntb get datacenters`).
package datacenters

import (
	"net/http"

	"github.com/stefansaftic/contalocal/internal/catalog"
	"github.com/stefansaftic/contalocal/internal/httpx"
	"github.com/stefansaftic/contalocal/internal/server"
)

type Service struct{ d server.Deps }

func New() *Service { return &Service{} }

func (*Service) Name() string { return "data-centers" }

func (s *Service) Register(r *server.Router, d server.Deps) {
	s.d = d
	r.Handle("GET", "/v1/data-centers", s.list)
}

func (s *Service) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	out := []map[string]any{}
	for _, dc := range catalog.DataCenters {
		if v := q.Get("regionSlug"); v != "" && v != dc.RegionSlug {
			continue
		}
		caps := make([]any, len(dc.Capabilities))
		for i, c := range dc.Capabilities {
			caps[i] = c
		}
		out = append(out, map[string]any{
			"tenantId": s.d.Cfg.TenantID, "customerId": s.d.Cfg.CustomerID,
			"name": dc.Name, "slug": dc.Slug, "regionName": dc.RegionName, "regionSlug": dc.RegionSlug,
			"capabilities": caps, "s3Url": dc.S3URL,
		})
	}
	httpx.List(w, r, out)
}
