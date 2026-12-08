package dns

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/stefansaftic/contalocal/internal/httpx"
	"github.com/stefansaftic/contalocal/internal/server"
	"github.com/stefansaftic/contalocal/internal/store"
)

// DNS zones and records. The real API exposes a small CRUD surface for zones
// (create/list/get/delete) and their records (list/create/update/delete/bulk
// delete). ContaLocal also manages the zone's NS and SOA records itself: a new
// zone is seeded with the three ContaLocal name servers, which is what the
// Terraform provider reads to populate name_servers.
const (
	// ZonesColl is the store collection holding DNS zones, keyed by zone name.
	ZonesColl = "dns-zones"
	// RecordsColl is the store collection holding DNS zone records, keyed by
	// record id.
	RecordsColl = "dns-records"
)

// defaultNameServers are the authoritative name servers ContaLocal assigns to a
// new zone. They are stored as NS records at the zone apex.
var defaultNameServers = []string{"ns1.contalocal.internal.", "ns2.contalocal.internal.", "ns3.contalocal.internal."}

// supportedRecordTypes are the types the zone record API accepts. NS and SOA
// are managed by the emulator itself.
var supportedRecordTypes = map[string]bool{
	"A": true, "AAAA": true, "CAA": true, "CNAME": true, "MX": true, "SRV": true, "TXT": true,
}

// zoneRecordBody is the create/update payload. The real API is loose about
// numeric fields: the Terraform provider sends numbers, while the published
// examples show empty strings for port/weight/flag/tag. flexNum/flexStr accept
// both, plus null.
type zoneRecordBody struct {
	Name   *string `json:"name"`
	Type   *string `json:"type"`
	TTL    flexNum `json:"ttl"`
	Prio   flexNum `json:"prio"`
	Data   *string `json:"data"`
	Port   flexNum `json:"port"`
	Weight flexNum `json:"weight"`
	Flag   flexNum `json:"flag"`
	Tag    flexStr `json:"tag"`
}

// flexNum accepts a JSON number, a numeric string, an empty string or null.
type flexNum struct {
	Set   bool
	Value float64
}

func (f *flexNum) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "" || s == "null" || s == `""` {
		return nil
	}
	if strings.HasPrefix(s, `"`) {
		var str string
		if err := json.Unmarshal(b, &str); err != nil {
			return err
		}
		str = strings.TrimSpace(str)
		if str == "" {
			return nil
		}
		n, err := strconv.ParseFloat(str, 64)
		if err != nil {
			return fmt.Errorf("expected a number, got %q", str)
		}
		f.Set, f.Value = true, n
		return nil
	}
	n, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return fmt.Errorf("expected a number, got %q", s)
	}
	f.Set, f.Value = true, n
	return nil
}

// flexStr accepts a JSON string, a number or null.
type flexStr struct {
	Set   bool
	Value string
}

func (f *flexStr) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "" || s == "null" {
		return nil
	}
	if strings.HasPrefix(s, `"`) {
		var str string
		if err := json.Unmarshal(b, &str); err != nil {
			return err
		}
		f.Set, f.Value = true, str
		return nil
	}
	f.Set, f.Value = true, s
	return nil
}

// normalizeZone lower-cases a zone name and removes a trailing dot.
func normalizeZone(name string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), "."))
}

// normalizeRecordName converts a record name to its form relative to the zone.
// The apex is the empty string; "@", the zone name and fully qualified names
// are all accepted.
func normalizeRecordName(name, zone string) string {
	n := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), "."))
	z := normalizeZone(zone)
	switch n {
	case "", "@", z:
		return ""
	}
	if strings.HasSuffix(n, "."+z) {
		return strings.TrimSuffix(n, "."+z)
	}
	return n
}

// recordFQDN is the absolute owner name used by the DNS server.
func recordFQDN(name, zone string) string {
	z := normalizeZone(zone)
	rel := normalizeRecordName(name, z)
	if rel == "" {
		return z + "."
	}
	return rel + "." + z + "."
}

// targetFQDN expands a record value that names a host. Values already ending
// in a dot are absolute; dotted values are treated as absolute; a single
// label is relative to the zone.
func targetFQDN(data, zone string) string {
	d := strings.TrimSpace(data)
	if d == "" {
		return ""
	}
	if strings.HasSuffix(d, ".") {
		return d
	}
	if strings.Contains(d, ".") {
		return d + "."
	}
	return d + "." + normalizeZone(zone) + "."
}

func (s *Service) registerZones(r *server.Router) {
	r.Handle("GET", "/v1/dns/zones", s.listZones)
	r.Handle("POST", "/v1/dns/zones", s.createZone)
	r.Handle("GET", "/v1/dns/zones/{zoneName}", s.getZone)
	r.Handle("DELETE", "/v1/dns/zones/{zoneName}", s.deleteZone)
	r.Handle("GET", "/v1/dns/zones/{zoneName}/records", s.listZoneRecords)
	r.Handle("POST", "/v1/dns/zones/{zoneName}/records", s.createZoneRecord)
	r.Handle("PATCH", "/v1/dns/zones/{zoneName}/records/{recordId}", s.updateZoneRecord)
	r.Handle("DELETE", "/v1/dns/zones/{zoneName}/records/{recordId}", s.deleteZoneRecord)
	r.Handle("DELETE", "/v1/dns/zones/{zoneName}/records/bulk", s.bulkDeleteZoneRecords)
}

func (s *Service) listZones(w http.ResponseWriter, r *http.Request) {
	docs, err := s.d.Store.List(ZonesColl)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	q := r.URL.Query()
	var kept []map[string]any
	for _, d := range docs {
		if v := q.Get("customerId"); v != "" && str(d["customerId"]) != v {
			continue
		}
		if v := q.Get("tenantId"); v != "" && str(d["tenantId"]) != v {
			continue
		}
		if v := q.Get("zoneName"); v != "" && !strings.EqualFold(str(d["zoneName"]), v) {
			continue
		}
		kept = append(kept, httpx.Public(d))
	}
	httpx.List(w, r, kept)
}

func (s *Service) createZone(w http.ResponseWriter, r *http.Request) {
	var b struct {
		ZoneName *string `json:"zoneName"`
	}
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	if b.ZoneName == nil || strings.TrimSpace(*b.ZoneName) == "" {
		httpx.ErrorMessages(w, 400, []string{"zoneName should not be empty"})
		return
	}
	zone := normalizeZone(*b.ZoneName)
	if !validDomain(zone) {
		httpx.ErrorMessages(w, 400, []string{"zoneName must be a valid domain"})
		return
	}
	if _, exists, err := s.d.Store.Get(ZonesColl, zone); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	} else if exists {
		httpx.Error(w, 409, "DNS zone "+zone+" already exists")
		return
	}
	doc := store.Doc{
		"tenantId": s.d.Cfg.TenantID, "customerId": s.d.Cfg.CustomerID,
		"zoneName": zone,
	}
	if err := s.d.Store.Put(ZonesColl, zone, doc); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	if err := s.seedNameServers(zone); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.Single(w, 201, httpx.Public(doc), "/v1/dns/zones/"+zone)
}

func (s *Service) getZone(w http.ResponseWriter, r *http.Request) {
	zone, doc, ok := s.findZone(w, r)
	if !ok {
		return
	}
	httpx.Single(w, 200, httpx.Public(doc), "/v1/dns/zones/"+zone)
}

func (s *Service) deleteZone(w http.ResponseWriter, r *http.Request) {
	zone, _, ok := s.findZone(w, r)
	if !ok {
		return
	}
	docs, err := s.d.Store.List(RecordsColl)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	for _, d := range docs {
		if str(d["_zone"]) != zone {
			continue
		}
		if _, err := s.d.Store.Delete(RecordsColl, recordKey(d["recordId"])); err != nil {
			httpx.Error(w, 500, err.Error())
			return
		}
	}
	if _, err := s.d.Store.Delete(ZonesColl, zone); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.NoContent(w)
}

func (s *Service) listZoneRecords(w http.ResponseWriter, r *http.Request) {
	zone, ok := s.requireZone(w, r)
	if !ok {
		return
	}
	docs, err := s.d.Store.List(RecordsColl)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	search := strings.ToLower(r.URL.Query().Get("search"))
	var kept []map[string]any
	for _, d := range docs {
		if str(d["_zone"]) != zone {
			continue
		}
		if search != "" && !contains(d["name"], search) && !contains(d["type"], search) && !contains(d["data"], search) {
			continue
		}
		kept = append(kept, httpx.Public(d))
	}
	httpx.List(w, r, kept)
}

func (s *Service) createZoneRecord(w http.ResponseWriter, r *http.Request) {
	zone, ok := s.requireZone(w, r)
	if !ok {
		return
	}
	var b zoneRecordBody
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	typ := ""
	if b.Type != nil {
		typ = strings.ToUpper(strings.TrimSpace(*b.Type))
	}
	if !supportedRecordTypes[typ] {
		httpx.ErrorMessages(w, 400, []string{"type must be one of: A, AAAA, CAA, CNAME, MX, SRV, TXT"})
		return
	}
	if b.Data == nil || strings.TrimSpace(*b.Data) == "" {
		httpx.ErrorMessages(w, 400, []string{"data should not be empty"})
		return
	}
	name := ""
	if b.Name != nil {
		name = normalizeRecordName(*b.Name, zone)
	}
	if !validRecordName(name) {
		httpx.ErrorMessages(w, 400, []string{"name is not a valid DNS record name"})
		return
	}
	ttl, prio := int64(86400), int64(0)
	if b.TTL.Set {
		ttl = int64(b.TTL.Value)
	}
	if b.Prio.Set {
		prio = int64(b.Prio.Value)
	}
	if ttl < 0 || prio < 0 {
		httpx.ErrorMessages(w, 400, []string{"ttl and prio must not be less than 0"})
		return
	}
	rec := record{
		Name: name, Type: typ, TTL: ttl, Prio: prio, Data: strings.TrimSpace(*b.Data),
	}
	switch typ {
	case "SRV":
		port, weight := int64(0), int64(0)
		if b.Port.Set {
			port = int64(b.Port.Value)
		}
		if b.Weight.Set {
			weight = int64(b.Weight.Value)
		}
		if port < 0 || port > 65535 || weight < 0 || weight > 65535 {
			httpx.ErrorMessages(w, 400, []string{"port and weight must be between 0 and 65535"})
			return
		}
		rec.Port, rec.Weight = &port, &weight
	case "CAA":
		flag := int64(0)
		if b.Flag.Set {
			flag = int64(b.Flag.Value)
		}
		if flag < 0 || flag > 255 {
			httpx.ErrorMessages(w, 400, []string{"flag must be between 0 and 255"})
			return
		}
		tag := ""
		if b.Tag.Set {
			tag = strings.TrimSpace(b.Tag.Value)
		}
		rec.Flag, rec.Tag = &flag, &tag
	}
	doc, err := s.insertRecord(zone, rec)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.Single(w, 201, httpx.Public(doc), "/v1/dns/zones/"+zone+"/records")
}

func (s *Service) updateZoneRecord(w http.ResponseWriter, r *http.Request) {
	zone, ok := s.requireZone(w, r)
	if !ok {
		return
	}
	doc, ok := s.findRecord(w, zone, r.PathValue("recordId"))
	if !ok {
		return
	}
	var b zoneRecordBody
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	typ := strings.ToUpper(str(doc["type"]))
	if b.Type != nil {
		typ = strings.ToUpper(strings.TrimSpace(*b.Type))
	}
	if !supportedRecordTypes[typ] {
		httpx.ErrorMessages(w, 400, []string{"type must be one of: A, AAAA, CAA, CNAME, MX, SRV, TXT"})
		return
	}
	data := str(doc["data"])
	if b.Data != nil {
		data = strings.TrimSpace(*b.Data)
	}
	if data == "" {
		httpx.ErrorMessages(w, 400, []string{"data should not be empty"})
		return
	}
	ttl, prio := asInt(doc["ttl"]), asInt(doc["prio"])
	if b.TTL.Set {
		ttl = int64(b.TTL.Value)
	}
	if b.Prio.Set {
		prio = int64(b.Prio.Value)
	}
	if ttl < 0 || prio < 0 {
		httpx.ErrorMessages(w, 400, []string{"ttl and prio must not be less than 0"})
		return
	}
	doc["type"], doc["ttl"], doc["prio"], doc["data"] = typ, ttl, prio, data
	oldPort, oldWeight := asInt(doc["port"]), asInt(doc["weight"])
	oldFlag, oldTag := asInt(doc["flag"]), str(doc["tag"])
	doc["port"], doc["weight"], doc["flag"], doc["tag"] = nil, nil, nil, nil
	switch typ {
	case "SRV":
		port, weight := oldPort, oldWeight
		if b.Port.Set {
			port = int64(b.Port.Value)
		}
		if b.Weight.Set {
			weight = int64(b.Weight.Value)
		}
		if port < 0 || port > 65535 || weight < 0 || weight > 65535 {
			httpx.ErrorMessages(w, 400, []string{"port and weight must be between 0 and 65535"})
			return
		}
		doc["port"], doc["weight"] = port, weight
	case "CAA":
		flag := oldFlag
		if b.Flag.Set {
			flag = int64(b.Flag.Value)
		}
		if flag < 0 || flag > 255 {
			httpx.ErrorMessages(w, 400, []string{"flag must be between 0 and 255"})
			return
		}
		tag := oldTag
		if b.Tag.Set {
			tag = strings.TrimSpace(b.Tag.Value)
		}
		doc["flag"], doc["tag"] = flag, tag
	}
	if err := s.d.Store.Put(RecordsColl, recordKey(doc["recordId"]), doc); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.Single(w, 200, httpx.Public(doc), "/v1/dns/zones/"+zone+"/records")
}

func (s *Service) deleteZoneRecord(w http.ResponseWriter, r *http.Request) {
	zone, ok := s.requireZone(w, r)
	if !ok {
		return
	}
	doc, ok := s.findRecord(w, zone, r.PathValue("recordId"))
	if !ok {
		return
	}
	if _, err := s.d.Store.Delete(RecordsColl, recordKey(doc["recordId"])); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.NoContent(w)
}

func (s *Service) bulkDeleteZoneRecords(w http.ResponseWriter, r *http.Request) {
	zone, ok := s.requireZone(w, r)
	if !ok {
		return
	}
	var b struct {
		RecordIDs []int64 `json:"recordIds"`
	}
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	if b.RecordIDs == nil {
		httpx.ErrorMessages(w, 400, []string{"recordIds should not be empty"})
		return
	}
	failed := []int64{}
	for _, id := range b.RecordIDs {
		doc, found, err := s.d.Store.Get(RecordsColl, strconv.FormatInt(id, 10))
		if err != nil {
			httpx.Error(w, 500, err.Error())
			return
		}
		if !found || str(doc["_zone"]) != zone {
			failed = append(failed, id)
			continue
		}
		if _, err := s.d.Store.Delete(RecordsColl, strconv.FormatInt(id, 10)); err != nil {
			httpx.Error(w, 500, err.Error())
			return
		}
	}
	httpx.JSON(w, 200, map[string]any{
		"data": []any{map[string]any{
			"tenantId": s.d.Cfg.TenantID, "customerId": s.d.Cfg.CustomerID, "failedIds": failed,
		}},
		"_links": map[string]string{"self": "/v1/dns/zones/" + zone + "/records/bulk"},
	})
}

// record is the internal representation used while inserting a record.
type record struct {
	Name   string
	Type   string
	TTL    int64
	Prio   int64
	Data   string
	Port   *int64
	Weight *int64
	Flag   *int64
	Tag    *string
}

// insertRecord allocates a record id and stores the record in the zone.
func (s *Service) insertRecord(zone string, rec record) (store.Doc, error) {
	id, err := s.d.Store.NextID(RecordsColl)
	if err != nil {
		return nil, err
	}
	doc := store.Doc{
		"tenantId": s.d.Cfg.TenantID, "customerId": s.d.Cfg.CustomerID,
		"recordId": id, "name": rec.Name, "type": rec.Type,
		"ttl": rec.TTL, "prio": rec.Prio, "data": rec.Data,
		"port": rec.Port, "weight": rec.Weight, "flag": rec.Flag, "tag": rec.Tag,
		"_zone": zone,
	}
	if err := s.d.Store.Put(RecordsColl, strconv.FormatInt(id, 10), doc); err != nil {
		return nil, err
	}
	return doc, nil
}

// seedNameServers creates the NS records ContaLocal manages for a new zone.
func (s *Service) seedNameServers(zone string) error {
	for _, ns := range defaultNameServers {
		if _, err := s.insertRecord(zone, record{
			Name: "", Type: "NS", TTL: 86400, Data: ns,
		}); err != nil {
			return err
		}
	}
	return nil
}

// findZone resolves the path's zone name and stored zone document.
func (s *Service) findZone(w http.ResponseWriter, r *http.Request) (string, store.Doc, bool) {
	raw := r.PathValue("zoneName")
	zone := normalizeZone(raw)
	if zone == "" {
		httpx.Error(w, 404, "Entry DNS Zone not found by zoneName = "+raw)
		return "", nil, false
	}
	doc, ok, err := s.d.Store.Get(ZonesColl, zone)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return "", nil, false
	}
	if !ok {
		httpx.Error(w, 404, "Entry DNS Zone not found by zoneName = "+raw)
		return "", nil, false
	}
	return zone, doc, true
}

// requireZone resolves the zone without returning its document.
func (s *Service) requireZone(w http.ResponseWriter, r *http.Request) (string, bool) {
	zone, _, ok := s.findZone(w, r)
	return zone, ok
}

// findRecord resolves a record id inside the given zone.
func (s *Service) findRecord(w http.ResponseWriter, zone, rawID string) (store.Doc, bool) {
	notFound := "Entry DNS Record not found by recordId = " + rawID
	id, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil {
		httpx.Error(w, 404, notFound)
		return nil, false
	}
	doc, ok, err := s.d.Store.Get(RecordsColl, strconv.FormatInt(id, 10))
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return nil, false
	}
	if !ok || str(doc["_zone"]) != zone {
		httpx.Error(w, 404, notFound)
		return nil, false
	}
	return doc, true
}

// validRecordName accepts an empty (apex) name, labels with dots for SRV/TXT,
// and wildcards, but rejects spaces and empty labels.
func validRecordName(name string) bool {
	if name == "" {
		return true
	}
	if len(name) > 253 || strings.ContainsAny(name, " \t\r\n") {
		return false
	}
	if strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".") || strings.Contains(name, "..") {
		return false
	}
	return true
}

// asInt reads a numeric value that may have come from JSON or the store.
func asInt(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case float64:
		return int64(n)
	case json.Number:
		i, _ := n.Int64()
		return i
	}
	return 0
}

// recordKey renders a record id as a store key, whatever numeric type the
// document came back with (memory keeps int64; SQLite decodes float64).
func recordKey(v any) string { return strconv.FormatInt(asInt(v), 10) }
