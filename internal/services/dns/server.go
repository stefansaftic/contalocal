package dns

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"

	mdns "github.com/miekg/dns"

	"github.com/stefansaftic/contalocal/internal/config"
	"github.com/stefansaftic/contalocal/internal/store"
)

// Zone is the ContaLocal-managed forward zone. Reverse records live under
// in-addr.arpa/ip6.arpa and are answered from the same PTR store.
const Zone = "contalocal.internal."

const (
	forwardTTL = 300
	soaSerial  = 2026010101
)

// Server is a small authoritative DNS server for the emulated
// contalocal.internal zone. It answers A/AAAA for vmd<id>.contalocal.internal and
// PTR records for the instance IPs, so the DNS product behaves like the real
// one instead of only exposing records through the REST API.
type Server struct {
	addr   string
	cfg    config.Config
	st     store.Store
	udp    *mdns.Server
	tcp    *mdns.Server
	actual string
}

func NewServer(cfg config.Config, st store.Store) *Server {
	return &Server{addr: cfg.DNSAddr, cfg: cfg, st: st}
}

// Start binds UDP and TCP on the same port. Port 0 picks a free port (used by
// tests); the selected address is available through Addr.
func (s *Server) Start() error {
	if strings.TrimSpace(s.addr) == "" {
		return nil
	}
	pc, err := net.ListenPacket("udp", s.addr)
	if err != nil {
		return fmt.Errorf("udp %s: %w", s.addr, err)
	}
	host, _, err := net.SplitHostPort(s.addr)
	if err != nil {
		_ = pc.Close()
		return err
	}
	port := pc.LocalAddr().(*net.UDPAddr).Port
	ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		_ = pc.Close()
		return fmt.Errorf("tcp %s:%d: %w", host, port, err)
	}
	mux := mdns.NewServeMux()
	mux.HandleFunc(".", s.serveDNS)
	s.udp = &mdns.Server{PacketConn: pc, Handler: mux}
	s.tcp = &mdns.Server{Listener: ln, Handler: mux}
	s.actual = pc.LocalAddr().String()
	go func() { _ = s.udp.ActivateAndServe() }()
	go func() { _ = s.tcp.ActivateAndServe() }()
	return nil
}

func (s *Server) Addr() string { return s.actual }

func (s *Server) Shutdown(ctx context.Context) error {
	var err error
	if s.udp != nil {
		if e := s.udp.ShutdownContext(ctx); e != nil {
			err = e
		}
	}
	if s.tcp != nil {
		if e := s.tcp.ShutdownContext(ctx); e != nil && err == nil {
			err = e
		}
	}
	return err
}

func (s *Server) serveDNS(w mdns.ResponseWriter, r *mdns.Msg) {
	m := new(mdns.Msg)
	m.SetReply(r)
	m.Authoritative = true
	m.RecursionAvailable = false
	if len(r.Question) == 0 {
		_ = w.WriteMsg(m)
		return
	}

	answered := false
	exists := false
	authority := Zone
	for _, q := range r.Question {
		name := strings.ToLower(mdns.Fqdn(q.Name))
		var rrs []mdns.RR
		var ok bool
		if zone, match := s.zoneFor(name); match {
			authority = zone
			rrs, ok = s.forward(name, zone, q)
		} else if strings.HasSuffix(name, ".in-addr.arpa.") || strings.HasSuffix(name, ".ip6.arpa.") {
			rrs, ok = s.reverse(name, q)
		}
		if len(rrs) > 0 {
			m.Answer = append(m.Answer, rrs...)
			answered = true
		}
		if ok {
			exists = true
		}
	}
	if !answered {
		if exists {
			m.Rcode = mdns.RcodeSuccess
		} else {
			m.Rcode = mdns.RcodeNameError
			m.Ns = append(m.Ns, s.soa(authority))
		}
	}
	_ = w.WriteMsg(m)
}

// zones returns the canonical ContaLocal zone, the configured instance domain and
// every user-created DNS zone, so both the instance names and the records
// managed through the DNS API resolve from the emulator's own DNS server.
func (s *Server) zones() []string {
	zones := []string{Zone}
	seen := map[string]bool{Zone: true}
	if d := InstanceDomain(s.cfg) + "."; !seen[d] {
		zones = append(zones, d)
		seen[d] = true
	}
	docs, err := s.st.List(ZonesColl)
	if err == nil {
		for _, doc := range docs {
			z := normalizeZone(str(doc["zoneName"])) + "."
			if z != "." && !seen[z] {
				zones = append(zones, z)
				seen[z] = true
			}
		}
	}
	return zones
}

func (s *Server) zoneFor(name string) (string, bool) {
	best := ""
	for _, zone := range s.zones() {
		if (name == zone || strings.HasSuffix(name, "."+zone)) && len(zone) > len(best) {
			best = zone
		}
	}
	return best, best != ""
}

func (s *Server) forward(name, zone string, q mdns.Question) ([]mdns.RR, bool) {
	if name == zone {
		var out []mdns.RR
		if q.Qtype == mdns.TypeSOA || q.Qtype == mdns.TypeANY {
			out = append(out, s.soa(zone))
		}
		if q.Qtype == mdns.TypeNS || q.Qtype == mdns.TypeANY {
			for _, ns := range s.zoneNS(zone) {
				out = append(out, &mdns.NS{Hdr: s.header(name, mdns.TypeNS, forwardTTL), Ns: ns})
			}
		}
		if q.Qtype == mdns.TypeANY {
			// Include other apex records (A, MX, TXT, ...), skipping the NS
			// records already added above.
			if rrs, _ := s.zoneRecords(name, zone, q); len(rrs) > 0 {
				for _, rr := range rrs {
					if rr.Header().Rrtype != mdns.TypeNS {
						out = append(out, rr)
					}
				}
			}
		} else if q.Qtype != mdns.TypeSOA && q.Qtype != mdns.TypeNS {
			rrs, _ := s.zoneRecords(name, zone, q)
			out = append(out, rrs...)
		}
		return out, true
	}

	if rrs, found := s.zoneRecords(name, zone, q); found {
		return rrs, true
	}

	label := strings.TrimSuffix(name, "."+zone)
	if label == "" || strings.Contains(label, ".") {
		return nil, false
	}
	var doc store.Doc
	docs, err := s.st.List("instances")
	if err != nil {
		return nil, false
	}
	for _, d := range docs {
		if strings.EqualFold(str(d["name"]), label) {
			doc = d
			break
		}
	}
	if doc == nil {
		return nil, false
	}
	v4, v6 := instanceAddresses(doc)
	var out []mdns.RR
	if (q.Qtype == mdns.TypeA || q.Qtype == mdns.TypeANY) && v4 != nil {
		out = append(out, &mdns.A{Hdr: s.header(name, mdns.TypeA, forwardTTL), A: v4})
	}
	if (q.Qtype == mdns.TypeAAAA || q.Qtype == mdns.TypeANY) && v6 != nil {
		out = append(out, &mdns.AAAA{Hdr: s.header(name, mdns.TypeAAAA, forwardTTL), AAAA: v6})
	}
	return out, true
}

// zoneRecords answers a query from the API-managed records of a zone. It
// reports whether the owner name exists at all, so an existing name with no
// record of the requested type is a NODATA answer rather than NXDOMAIN.
func (s *Server) zoneRecords(name, zone string, q mdns.Question) ([]mdns.RR, bool) {
	docs, err := s.st.List(RecordsColl)
	if err != nil {
		return nil, false
	}
	matched := false
	var out []mdns.RR
	var cnames []mdns.RR
	for _, d := range docs {
		if normalizeZone(str(d["_zone"]))+"." != zone {
			continue
		}
		if !strings.EqualFold(recordFQDN(str(d["name"]), zone), name) {
			continue
		}
		typ := strings.ToUpper(str(d["type"]))
		if typ == "SOA" {
			continue
		}
		matched = true
		rr := s.recordRR(name, zone, d, typ)
		if rr == nil {
			continue
		}
		if typ == "CNAME" {
			cnames = append(cnames, rr)
			continue
		}
		if q.Qtype == mdns.TypeANY || mdns.TypeToString[q.Qtype] == typ {
			out = append(out, rr)
		}
	}
	if !matched {
		return nil, false
	}
	// A CNAME owns its name: answer it for every query type.
	if len(cnames) > 0 {
		return cnames, true
	}
	return out, true
}

// zoneNS returns the NS targets at the zone apex, falling back to the ContaLocal
// primary for zones without explicit records.
func (s *Server) zoneNS(zone string) []string {
	docs, err := s.st.List(RecordsColl)
	if err == nil {
		var out []string
		for _, d := range docs {
			if normalizeZone(str(d["_zone"]))+"." != zone || strings.ToUpper(str(d["type"])) != "NS" {
				continue
			}
			if !strings.EqualFold(recordFQDN(str(d["name"]), zone), zone) {
				continue
			}
			out = append(out, targetFQDN(str(d["data"]), zone))
		}
		if len(out) > 0 {
			return out
		}
	}
	return []string{"ns1.contalocal.internal."}
}

func (s *Server) recordRR(name, zone string, d store.Doc, typ string) mdns.RR {
	ttl := uint32(forwardTTL)
	if n := asInt(d["ttl"]); n > 0 {
		ttl = uint32(n)
	}
	hdr := s.header(name, mdns.StringToType[typ], ttl)
	switch typ {
	case "A":
		ip := net.ParseIP(str(d["data"])).To4()
		if ip == nil {
			return nil
		}
		return &mdns.A{Hdr: hdr, A: ip}
	case "AAAA":
		ip := net.ParseIP(str(d["data"]))
		if ip == nil || ip.To4() != nil {
			return nil
		}
		return &mdns.AAAA{Hdr: hdr, AAAA: ip.To16()}
	case "CNAME":
		return &mdns.CNAME{Hdr: hdr, Target: targetFQDN(str(d["data"]), zone)}
	case "MX":
		return &mdns.MX{Hdr: hdr, Preference: uint16(asInt(d["prio"])), Mx: targetFQDN(str(d["data"]), zone)}
	case "TXT":
		return &mdns.TXT{Hdr: hdr, Txt: []string{trimQuotes(str(d["data"]))}}
	case "SRV":
		return &mdns.SRV{
			Hdr: hdr, Priority: uint16(asInt(d["prio"])), Weight: uint16(asInt(d["weight"])),
			Port: uint16(asInt(d["port"])), Target: targetFQDN(str(d["data"]), zone),
		}
	case "CAA":
		return &mdns.CAA{Hdr: hdr, Flag: uint8(asInt(d["flag"])), Tag: str(d["tag"]), Value: str(d["data"])}
	case "NS":
		return &mdns.NS{Hdr: hdr, Ns: targetFQDN(str(d["data"]), zone)}
	}
	return nil
}

func trimQuotes(s string) string {
	if len(s) >= 2 && strings.HasPrefix(s, `"`) && strings.HasSuffix(s, `"`) {
		return s[1 : len(s)-1]
	}
	return s
}

func (s *Server) reverse(name string, q mdns.Question) ([]mdns.RR, bool) {
	if q.Qtype != mdns.TypePTR && q.Qtype != mdns.TypeANY {
		return nil, false
	}
	docs, err := s.st.List(Coll)
	if err != nil {
		return nil, false
	}
	for _, d := range docs {
		ip := str(d["ip"])
		rev, err := mdns.ReverseAddr(ip)
		if err != nil || !strings.EqualFold(rev, name) {
			continue
		}
		ttl := uint32(defaultTTL)
		if f, ok := d["ttl"].(float64); ok && f > 0 {
			ttl = uint32(f)
		}
		return []mdns.RR{&mdns.PTR{
			Hdr: s.header(name, mdns.TypePTR, ttl),
			Ptr: mdns.Fqdn(str(d["ptr"])),
		}}, true
	}
	return nil, false
}

func (s *Server) soa(zone string) *mdns.SOA {
	return &mdns.SOA{
		Hdr:     s.header(zone, mdns.TypeSOA, forwardTTL),
		Ns:      "ns1.contalocal.internal.",
		Mbox:    "hostmaster.contalocal.internal.",
		Serial:  soaSerial,
		Refresh: 3600,
		Retry:   600,
		Expire:  86400,
		Minttl:  60,
	}
}

func (s *Server) header(name string, typ uint16, ttl uint32) mdns.RR_Header {
	return mdns.RR_Header{Name: mdns.Fqdn(name), Rrtype: typ, Class: mdns.ClassINET, Ttl: ttl}
}

func instanceAddresses(doc store.Doc) (net.IP, net.IP) {
	cfg, _ := doc["ipConfig"].(map[string]any)
	var v4, v6 net.IP
	if m, ok := cfg["v4"].(map[string]any); ok {
		if ip := net.ParseIP(str(m["ip"])); ip != nil {
			v4 = ip.To4()
		}
	}
	if m, ok := cfg["v6"].(map[string]any); ok {
		if ip := net.ParseIP(str(m["ip"])); ip != nil {
			v6 = ip.To16()
			if v6 != nil && v6.To4() != nil {
				v6 = nil
			}
		}
	}
	return v4, v6
}
