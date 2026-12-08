package dns

import (
	"context"
	"net"
	"strconv"
	"testing"
	"time"

	mdns "github.com/miekg/dns"

	"github.com/stefansaftic/contalocal/internal/config"
	"github.com/stefansaftic/contalocal/internal/store"
)

func startTestServer(t *testing.T) (*Server, store.Store, config.Config) {
	t.Helper()
	return startTestServerWithDomain(t, "")
}

func startTestServerWithDomain(t *testing.T, domain string) (*Server, store.Store, config.Config) {
	t.Helper()
	cfg := config.Config{TenantID: "DE", CustomerID: "1", DNSAddr: "127.0.0.1:0", InstanceDomain: domain}
	st := store.NewMemory()
	doc := store.Doc{
		"instanceId": int64(100000001),
		"name":       "vmd1",
		"ipConfig": map[string]any{
			"v4": map[string]any{"ip": "198.18.0.2"},
			"v6": map[string]any{"ip": "2001:0db8:0000:0000:0000:0000:0000:0001"},
		},
	}
	if err := st.Put("instances", "100000001", doc); err != nil {
		t.Fatal(err)
	}
	if err := EnsureInstance(st, cfg, doc); err != nil {
		t.Fatal(err)
	}
	srv := NewServer(cfg, st)
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	return srv, st, cfg
}

func ask(t *testing.T, srv *Server, name string, typ uint16, network string) *mdns.Msg {
	t.Helper()
	m := new(mdns.Msg)
	m.SetQuestion(mdns.Fqdn(name), typ)
	c := &mdns.Client{Net: network, Timeout: 3 * time.Second}
	resp, _, err := c.Exchange(m, srv.Addr())
	if err != nil {
		t.Fatalf("%s %s over %s: %v", name, mdns.TypeToString[typ], network, err)
	}
	return resp
}

func TestServerAnswersForwardAndReverse(t *testing.T) {
	srv, _, _ := startTestServer(t)

	a := ask(t, srv, "vmd1.contalocal.internal", mdns.TypeA, "udp")
	if a.Rcode != mdns.RcodeSuccess || len(a.Answer) != 1 {
		t.Fatalf("A response: %v", a)
	}
	arec, ok := a.Answer[0].(*mdns.A)
	if !ok || !arec.A.Equal(net.ParseIP("198.18.0.2")) {
		t.Fatalf("A record: %v", a.Answer)
	}

	aaaa := ask(t, srv, "vmd1.contalocal.internal", mdns.TypeAAAA, "tcp")
	if aaaa.Rcode != mdns.RcodeSuccess || len(aaaa.Answer) != 1 {
		t.Fatalf("AAAA response: %v", aaaa)
	}
	aaaaRec, ok := aaaa.Answer[0].(*mdns.AAAA)
	if !ok || !aaaaRec.AAAA.Equal(net.ParseIP("2001:db8::1")) {
		t.Fatalf("AAAA record: %v", aaaa.Answer)
	}

	rev4, _ := mdns.ReverseAddr("198.18.0.2")
	p4 := ask(t, srv, rev4, mdns.TypePTR, "udp")
	if p4.Rcode != mdns.RcodeSuccess || len(p4.Answer) != 1 {
		t.Fatalf("PTR v4 response: %v", p4)
	}
	ptr4, ok := p4.Answer[0].(*mdns.PTR)
	if !ok || ptr4.Ptr != "vmd1.contalocal.internal." {
		t.Fatalf("PTR v4 record: %v", p4.Answer)
	}

	rev6, _ := mdns.ReverseAddr("2001:db8::1")
	p6 := ask(t, srv, rev6, mdns.TypePTR, "udp")
	if p6.Rcode != mdns.RcodeSuccess || len(p6.Answer) != 1 {
		t.Fatalf("PTR v6 response: %v", p6)
	}
	if ptr6, ok := p6.Answer[0].(*mdns.PTR); !ok || ptr6.Ptr != "vmd1.contalocal.internal." {
		t.Fatalf("PTR v6 record: %v", p6.Answer)
	}

	soa := ask(t, srv, "contalocal.internal", mdns.TypeSOA, "udp")
	if soa.Rcode != mdns.RcodeSuccess || len(soa.Answer) != 1 {
		t.Fatalf("SOA response: %v", soa)
	}
	if _, ok := soa.Answer[0].(*mdns.SOA); !ok {
		t.Fatalf("SOA record: %v", soa.Answer)
	}

	missing := ask(t, srv, "vmd999.contalocal.internal", mdns.TypeA, "udp")
	if missing.Rcode != mdns.RcodeNameError {
		t.Fatalf("unknown name should be NXDOMAIN: %v", missing)
	}
}

func TestServerUsesConfiguredInstanceDomain(t *testing.T) {
	srv, _, _ := startTestServerWithDomain(t, "example.test")

	a := ask(t, srv, "vmd1.example.test", mdns.TypeA, "udp")
	if a.Rcode != mdns.RcodeSuccess || len(a.Answer) != 1 ||
		!a.Answer[0].(*mdns.A).A.Equal(net.ParseIP("198.18.0.2")) {
		t.Fatalf("alias A response: %v", a)
	}
	soa := ask(t, srv, "example.test", mdns.TypeSOA, "udp")
	if soa.Rcode != mdns.RcodeSuccess || len(soa.Answer) != 1 {
		t.Fatalf("alias SOA: %v", soa)
	}

	rev, _ := mdns.ReverseAddr("198.18.0.2")
	resp := ask(t, srv, rev, mdns.TypePTR, "udp")
	if len(resp.Answer) != 1 || resp.Answer[0].(*mdns.PTR).Ptr != "vmd1.example.test." {
		t.Fatalf("alias PTR: %v", resp.Answer)
	}
	// The canonical ContaLocal zone still works.
	if a := ask(t, srv, "vmd1.contalocal.internal", mdns.TypeA, "udp"); len(a.Answer) != 1 {
		t.Fatalf("canonical zone: %v", a)
	}
}

func TestServerReflectsPTRUpdatesAndDeletes(t *testing.T) {
	srv, st, _ := startTestServer(t)
	rev, _ := mdns.ReverseAddr("198.18.0.2")

	d, ok, err := st.Get(Coll, "198.18.0.2")
	if err != nil || !ok {
		t.Fatalf("stored PTR: %v %v", ok, err)
	}
	d["ptr"] = "custom.example.com"
	if err := st.Put(Coll, "198.18.0.2", d); err != nil {
		t.Fatal(err)
	}
	resp := ask(t, srv, rev, mdns.TypePTR, "udp")
	if len(resp.Answer) != 1 || resp.Answer[0].(*mdns.PTR).Ptr != "custom.example.com." {
		t.Fatalf("updated PTR: %v", resp.Answer)
	}

	if _, err := st.Delete(Coll, "198.18.0.2"); err != nil {
		t.Fatal(err)
	}
	if resp := ask(t, srv, rev, mdns.TypePTR, "udp"); resp.Rcode != mdns.RcodeNameError {
		t.Fatalf("deleted PTR should be NXDOMAIN: %v", resp)
	}
}

// TestServerAnswersZoneRecords serves the same records the DNS API manages,
// including the NS seeds and the type-specific fields.
func TestServerAnswersZoneRecords(t *testing.T) {
	srv, st, _ := startTestServer(t)

	records := []store.Doc{
		{"recordId": int64(1), "name": "", "type": "NS", "ttl": int64(86400), "prio": int64(0), "data": "ns1.contalocal.internal."},
		{"recordId": int64(2), "name": "", "type": "NS", "ttl": int64(86400), "prio": int64(0), "data": "ns2.contalocal.internal."},
		{"recordId": int64(3), "name": "", "type": "NS", "ttl": int64(86400), "prio": int64(0), "data": "ns3.contalocal.internal."},
		{"recordId": int64(4), "name": "www", "type": "A", "ttl": int64(3600), "prio": int64(0), "data": "203.0.113.10"},
		{"recordId": int64(5), "name": "www", "type": "AAAA", "ttl": int64(3600), "prio": int64(0), "data": "2001:db8::10"},
		{"recordId": int64(6), "name": "blog", "type": "CNAME", "ttl": int64(3600), "prio": int64(0), "data": "www.example.com"},
		{"recordId": int64(7), "name": "", "type": "MX", "ttl": int64(3600), "prio": int64(10), "data": "mail.example.com"},
		{"recordId": int64(8), "name": "", "type": "TXT", "ttl": int64(3600), "prio": int64(0), "data": "v=spf1 mx -all"},
		{"recordId": int64(9), "name": "_sip._tcp", "type": "SRV", "ttl": int64(3600), "prio": int64(10),
			"weight": int64(5), "port": int64(5060), "data": "sip.example.com"},
		{"recordId": int64(10), "name": "", "type": "CAA", "ttl": int64(3600), "prio": int64(0),
			"flag": int64(0), "tag": "issue", "data": "letsencrypt.org"},
	}
	for _, d := range records {
		d["_zone"] = "example.com"
		if err := st.Put(RecordsColl, strconv.FormatInt(d["recordId"].(int64), 10), d); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Put(ZonesColl, "example.com", store.Doc{"zoneName": "example.com"}); err != nil {
		t.Fatal(err)
	}

	a := ask(t, srv, "www.example.com", mdns.TypeA, "udp")
	if a.Rcode != mdns.RcodeSuccess || len(a.Answer) != 1 {
		t.Fatalf("A response: %v", a)
	}
	if rec, ok := a.Answer[0].(*mdns.A); !ok || !rec.A.Equal(net.ParseIP("203.0.113.10")) {
		t.Fatalf("A record: %v", a.Answer)
	}

	aaaa := ask(t, srv, "www.example.com", mdns.TypeAAAA, "tcp")
	if aaaa.Rcode != mdns.RcodeSuccess || len(aaaa.Answer) != 1 {
		t.Fatalf("AAAA response: %v", aaaa)
	}
	if rec, ok := aaaa.Answer[0].(*mdns.AAAA); !ok || !rec.AAAA.Equal(net.ParseIP("2001:db8::10")) {
		t.Fatalf("AAAA record: %v", aaaa.Answer)
	}

	cname := ask(t, srv, "blog.example.com", mdns.TypeCNAME, "udp")
	if cname.Rcode != mdns.RcodeSuccess || len(cname.Answer) != 1 {
		t.Fatalf("CNAME response: %v", cname)
	}
	if rec, ok := cname.Answer[0].(*mdns.CNAME); !ok || rec.Target != "www.example.com." {
		t.Fatalf("CNAME record: %v", cname.Answer)
	}
	// A CNAME owner answers every query type.
	cnameA := ask(t, srv, "blog.example.com", mdns.TypeA, "udp")
	if cnameA.Rcode != mdns.RcodeSuccess || len(cnameA.Answer) != 1 {
		t.Fatalf("CNAME for A response: %v", cnameA)
	}
	if _, ok := cnameA.Answer[0].(*mdns.CNAME); !ok {
		t.Fatalf("CNAME for A record: %v", cnameA.Answer)
	}

	mx := ask(t, srv, "example.com", mdns.TypeMX, "udp")
	if mx.Rcode != mdns.RcodeSuccess || len(mx.Answer) != 1 {
		t.Fatalf("MX response: %v", mx)
	}
	if rec, ok := mx.Answer[0].(*mdns.MX); !ok || rec.Preference != 10 || rec.Mx != "mail.example.com." {
		t.Fatalf("MX record: %v", mx.Answer)
	}

	txt := ask(t, srv, "example.com", mdns.TypeTXT, "udp")
	if txt.Rcode != mdns.RcodeSuccess || len(txt.Answer) != 1 {
		t.Fatalf("TXT response: %v", txt)
	}
	if rec, ok := txt.Answer[0].(*mdns.TXT); !ok || len(rec.Txt) != 1 || rec.Txt[0] != "v=spf1 mx -all" {
		t.Fatalf("TXT record: %v", txt.Answer)
	}

	srvRec := ask(t, srv, "_sip._tcp.example.com", mdns.TypeSRV, "udp")
	if srvRec.Rcode != mdns.RcodeSuccess || len(srvRec.Answer) != 1 {
		t.Fatalf("SRV response: %v", srvRec)
	}
	if rec, ok := srvRec.Answer[0].(*mdns.SRV); !ok || rec.Priority != 10 || rec.Weight != 5 ||
		rec.Port != 5060 || rec.Target != "sip.example.com." {
		t.Fatalf("SRV record: %v", srvRec.Answer)
	}

	caa := ask(t, srv, "example.com", mdns.TypeCAA, "udp")
	if caa.Rcode != mdns.RcodeSuccess || len(caa.Answer) != 1 {
		t.Fatalf("CAA response: %v", caa)
	}
	if rec, ok := caa.Answer[0].(*mdns.CAA); !ok || rec.Tag != "issue" || rec.Value != "letsencrypt.org" {
		t.Fatalf("CAA record: %v", caa.Answer)
	}

	ns := ask(t, srv, "example.com", mdns.TypeNS, "udp")
	if ns.Rcode != mdns.RcodeSuccess || len(ns.Answer) != 3 {
		t.Fatalf("NS response: %v", ns)
	}
	names := map[string]bool{}
	for _, rr := range ns.Answer {
		names[rr.(*mdns.NS).Ns] = true
	}
	for _, want := range defaultNameServers {
		if !names[want] {
			t.Fatalf("missing NS %s: %v", want, names)
		}
	}

	soa := ask(t, srv, "example.com", mdns.TypeSOA, "udp")
	if soa.Rcode != mdns.RcodeSuccess || len(soa.Answer) != 1 {
		t.Fatalf("SOA response: %v", soa)
	}

	// An existing name with no record of the requested type is NODATA.
	nodata := ask(t, srv, "www.example.com", mdns.TypeTXT, "udp")
	if nodata.Rcode != mdns.RcodeSuccess || len(nodata.Answer) != 0 {
		t.Fatalf("NODATA response: %v", nodata)
	}

	missing := ask(t, srv, "missing.example.com", mdns.TypeA, "udp")
	if missing.Rcode != mdns.RcodeNameError {
		t.Fatalf("unknown name should be NXDOMAIN: %v", missing)
	}
}
