package docker

import (
	"archive/tar"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stefansaftic/contalocal/internal/addressing"
	"github.com/stefansaftic/contalocal/internal/runtime"
)

// fakeDaemon is a tiny in-memory Docker Engine API.
type fakeDaemon struct {
	mu           sync.Mutex
	calls        []string
	images       map[string]bool
	containers   map[string]*fakeContainer // by name
	readyAfter   int                       // exec "test -f /run/cl-ready" fails this many times
	execs        map[string]execRec
	nextExec     int
	buildErr     string
	ncpu         int
	memTotal     int64
	snapshots    map[string]map[string]string // ref -> labels
	networks     map[string]*fakeNetwork
	archives     map[string]map[string]string // container id -> path -> body
	rejectDriver string
}

type fakeNetwork struct {
	subnet     string
	subnet6    string
	enableIPv6 bool
	driver     string
	parent     string
	internal   bool
	labels     map[string]string
	members    map[string]bool
	aliases    map[string][]string
	ips        map[string]string
	ips6       map[string]string
}

type fakeContainer struct {
	id      string
	name    string
	running bool
	body    map[string]any
	ports   map[string]string
}

type execRec struct {
	env []string
	cmd []string
}

func newFake(t *testing.T) (*fakeDaemon, *Driver) {
	t.Helper()
	f := &fakeDaemon{snapshots: map[string]map[string]string{}, networks: map[string]*fakeNetwork{}, archives: map[string]map[string]string{}, ncpu: 16, memTotal: 64 << 30, images: map[string]bool{}, containers: map[string]*fakeContainer{}, execs: map[string]execRec{}}
	mux := http.NewServeMux()
	rec := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			f.mu.Lock()
			f.calls = append(f.calls, r.Method+" "+r.URL.Path)
			f.mu.Unlock()
			h(w, r)
		}
	}
	j := func(w http.ResponseWriter, code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	find := func(ref string) *fakeContainer {
		for _, c := range f.containers {
			if c.name == ref || c.id == ref {
				return c
			}
		}
		return nil
	}
	mux.HandleFunc("GET /_ping", rec(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("OK")) }))
	mux.HandleFunc("GET /info", rec(func(w http.ResponseWriter, _ *http.Request) {
		j(w, 200, map[string]any{"NCPU": f.ncpu, "MemTotal": f.memTotal})
	}))
	mux.HandleFunc("POST /commit", rec(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		f.mu.Lock()
		defer f.mu.Unlock()
		if find(q.Get("container")) == nil {
			j(w, 404, map[string]string{"message": "no such container"})
			return
		}
		labels := map[string]string{}
		for _, ch := range q["changes"] { // LABEL k="v"
			kv := strings.TrimPrefix(ch, "LABEL ")
			k, v, _ := strings.Cut(kv, "=")
			labels[k] = strings.Trim(v, `"`)
		}
		f.snapshots[q.Get("repo")+":"+q.Get("tag")] = labels
		j(w, 201, map[string]string{"Id": "sha256:abc"})
	}))
	mux.HandleFunc("GET /images/json", rec(func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		out := []map[string]any{}
		for ref, l := range f.snapshots {
			out = append(out, map[string]any{"RepoTags": []string{ref}, "Labels": l})
		}
		j(w, 200, out)
	}))
	mux.HandleFunc("DELETE /images/{ref...}", rec(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		ref := r.PathValue("ref")
		if _, ok := f.snapshots[ref]; !ok {
			j(w, 404, map[string]string{"message": "no such image"})
			return
		}
		delete(f.snapshots, ref)
		j(w, 200, []any{})
	}))
	mux.HandleFunc("GET /networks/{name}", rec(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		n, ok := f.networks[r.PathValue("name")]
		if !ok {
			j(w, 404, map[string]string{"message": "network not found"})
			return
		}
		conts := map[string]any{}
		for m := range n.members {
			conts[m] = map[string]string{"Name": m}
		}
		ipam := []map[string]string{{"Subnet": n.subnet}}
		if n.subnet6 != "" {
			ipam = append(ipam, map[string]string{"Subnet": n.subnet6})
		}
		j(w, 200, map[string]any{"EnableIPv6": n.enableIPv6, "IPAM": map[string]any{"Config": ipam}, "Containers": conts})
	}))
	mux.HandleFunc("GET /networks", rec(func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		out := []map[string]any{}
		for n, v := range f.networks {
			out = append(out, map[string]any{"Name": n, "Labels": v.labels})
		}
		j(w, 200, out)
	}))
	mux.HandleFunc("POST /networks/create", rec(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name       string
			Driver     string
			Internal   bool
			EnableIPv6 bool
			Labels     map[string]string
			Options    map[string]string
			IPAM       struct{ Config []struct{ Subnet string } }
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.rejectDriver != "" && body.Driver == f.rejectDriver {
			j(w, 500, map[string]string{"message": "driver " + body.Driver + " not supported"})
			return
		}
		if _, ok := f.networks[body.Name]; ok {
			j(w, 409, map[string]string{"message": "exists"})
			return
		}
		subnet, subnet6 := "", ""
		for _, cfg := range body.IPAM.Config {
			if strings.Contains(cfg.Subnet, ":") {
				subnet6 = cfg.Subnet
			} else if cfg.Subnet != "" {
				subnet = cfg.Subnet
			}
		}
		f.networks[body.Name] = &fakeNetwork{subnet: subnet, subnet6: subnet6, enableIPv6: body.EnableIPv6, driver: body.Driver, parent: body.Options["parent"], internal: body.Internal, labels: body.Labels, members: map[string]bool{}, aliases: map[string][]string{}, ips: map[string]string{}, ips6: map[string]string{}}
		j(w, 201, map[string]string{"Id": "net-" + body.Name})
	}))
	mux.HandleFunc("DELETE /networks/{name}", rec(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if _, ok := f.networks[r.PathValue("name")]; !ok {
			j(w, 404, map[string]string{"message": "network not found"})
			return
		}
		delete(f.networks, r.PathValue("name"))
		w.WriteHeader(204)
	}))
	mux.HandleFunc("POST /networks/{name}/connect", rec(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Container      string
			EndpointConfig struct {
				Aliases    []string
				IPAMConfig struct {
					IPv4Address string
					IPv6Address string
				}
			}
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		defer f.mu.Unlock()
		n := f.networks[r.PathValue("name")]
		if n == nil {
			j(w, 404, map[string]string{"message": "network not found"})
			return
		}
		if n.members[body.Container] {
			j(w, 403, map[string]string{"message": "endpoint with name x already exists in network y"})
			return
		}
		n.members[body.Container] = true
		if n.aliases == nil {
			n.aliases = map[string][]string{}
		}
		n.aliases[body.Container] = body.EndpointConfig.Aliases
		if body.EndpointConfig.IPAMConfig.IPv4Address != "" {
			if n.ips == nil {
				n.ips = map[string]string{}
			}
			n.ips[body.Container] = body.EndpointConfig.IPAMConfig.IPv4Address
		}
		if body.EndpointConfig.IPAMConfig.IPv6Address != "" {
			if n.ips6 == nil {
				n.ips6 = map[string]string{}
			}
			n.ips6[body.Container] = body.EndpointConfig.IPAMConfig.IPv6Address
		}
		w.WriteHeader(200)
	}))
	mux.HandleFunc("POST /networks/{name}/disconnect", rec(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Container string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		defer f.mu.Unlock()
		n := f.networks[r.PathValue("name")]
		if n == nil || !n.members[body.Container] {
			j(w, 403, map[string]string{"message": "container is not connected to network"})
			return
		}
		delete(n.members, body.Container)
		w.WriteHeader(200)
	}))
	mux.HandleFunc("GET /images/{ref...}", rec(func(w http.ResponseWriter, r *http.Request) {
		ref := strings.TrimSuffix(r.PathValue("ref"), "/json")
		if f.images[ref] {
			j(w, 200, map[string]any{})
			return
		}
		j(w, 404, map[string]string{"message": "no such image"})
	}))
	mux.HandleFunc("POST /build", rec(func(w http.ResponseWriter, r *http.Request) {
		if f.buildErr != "" {
			fmt.Fprintf(w, `{"stream":"Step 1\n"}`+"\n"+`{"error":%q}`+"\n", f.buildErr)
			return
		}
		f.images[r.URL.Query().Get("t")] = true
		fmt.Fprint(w, `{"stream":"done"}`+"\n")
	}))
	mux.HandleFunc("POST /containers/create", rec(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		name := r.URL.Query().Get("name")
		f.mu.Lock()
		defer f.mu.Unlock()
		if find(name) != nil {
			j(w, 409, map[string]string{"message": "name in use"})
			return
		}
		c := &fakeContainer{id: "cid-" + name, name: name, body: body, ports: map[string]string{}}
		if hc, ok := body["HostConfig"].(map[string]any); ok {
			if pb, ok := hc["PortBindings"].(map[string]any); ok {
				n := 40000 + len(f.containers)
				for key, raw := range pb {
					port := ""
					if list, ok := raw.([]any); ok && len(list) > 0 {
						if m, ok := list[0].(map[string]any); ok {
							port, _ = m["HostPort"].(string)
						}
					}
					if port == "" {
						port = fmt.Sprint(n)
						n++
					}
					c.ports[key] = port
				}
			}
		}
		f.containers[c.id] = c
		// Record endpoints attached at creation (NetworkingConfig), mirroring
		// the engine.
		if nc, ok := body["NetworkingConfig"].(map[string]any); ok {
			if ec, ok := nc["EndpointsConfig"].(map[string]any); ok {
				for netName, raw := range ec {
					n := f.networks[netName]
					if n == nil {
						continue
					}
					n.members[c.id] = true
					ep, _ := raw.(map[string]any)
					if a, ok := ep["Aliases"].([]any); ok {
						for _, v := range a {
							if s, ok := v.(string); ok {
								n.aliases[c.id] = append(n.aliases[c.id], s)
							}
						}
					}
					if ipc, ok := ep["IPAMConfig"].(map[string]any); ok {
						if ip, ok := ipc["IPv4Address"].(string); ok {
							n.ips[c.id] = ip
						}
					}
				}
			}
		}
		j(w, 201, map[string]string{"Id": c.id})
	}))
	mux.HandleFunc("PUT /containers/{id}/archive", rec(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		c := find(r.PathValue("id"))
		if c == nil {
			j(w, 404, map[string]string{"message": "no such container"})
			return
		}
		files := map[string]string{}
		tr := tar.NewReader(r.Body)
		for {
			hdr, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				j(w, 400, map[string]string{"message": err.Error()})
				return
			}
			if hdr.Typeflag == tar.TypeReg {
				body, _ := io.ReadAll(tr)
				files[hdr.Name] = string(body)
			}
		}
		f.archives[c.id] = files
		w.WriteHeader(200)
	}))
	mux.HandleFunc("GET /containers/json", rec(func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		out := []map[string]any{}
		for _, c := range f.containers {
			out = append(out, map[string]any{"Id": c.id, "Labels": c.body["Labels"]})
		}
		j(w, 200, out)
	}))
	mux.HandleFunc("GET /containers/{id}/json", rec(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		c := find(r.PathValue("id"))
		if c == nil {
			j(w, 404, map[string]string{"message": "no such container"})
			return
		}
		ps := map[string]any{}
		for key, port := range c.ports {
			ps[key] = []map[string]string{{"HostIp": "127.0.0.1", "HostPort": port}}
		}
		nets := map[string]any{}
		for name, n := range f.networks {
			if n.members[c.id] {
				ip := n.ips[c.id]
				if ip == "" {
					ip = "172.18.0.2"
				}
				nets[name] = map[string]string{"IPAddress": ip, "GlobalIPv6Address": n.ips6[c.id]}
			}
		}
		j(w, 200, map[string]any{"Id": c.id, "State": map[string]any{"Running": c.running},
			"Config":          map[string]any{"Labels": c.body["Labels"]},
			"NetworkSettings": map[string]any{"Ports": ps, "Networks": nets}})
	}))
	for _, op := range []string{"start", "stop", "restart"} {
		op := op
		mux.HandleFunc("POST /containers/{id}/"+op, rec(func(w http.ResponseWriter, r *http.Request) {
			f.mu.Lock()
			defer f.mu.Unlock()
			c := find(r.PathValue("id"))
			if c == nil {
				j(w, 404, map[string]string{"message": "no such container"})
				return
			}
			if op == "start" && c.running || op == "stop" && !c.running {
				w.WriteHeader(304)
				return
			}
			c.running = op != "stop"
			w.WriteHeader(204)
		}))
	}
	mux.HandleFunc("DELETE /containers/{id}", rec(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		c := find(r.PathValue("id"))
		if c == nil {
			j(w, 404, map[string]string{"message": "no such container"})
			return
		}
		delete(f.containers, c.id)
		// The engine detaches a removed container from every network.
		for _, n := range f.networks {
			delete(n.members, c.id)
			delete(n.aliases, c.id)
			delete(n.ips, c.id)
			delete(n.ips6, c.id)
		}
		w.WriteHeader(204)
	}))
	mux.HandleFunc("POST /containers/{id}/exec", rec(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Env []string
			Cmd []string
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.nextExec++
		id := fmt.Sprintf("exec-%d", f.nextExec)
		f.execs[id] = execRec{body.Env, body.Cmd}
		j(w, 201, map[string]string{"Id": id})
	}))
	mux.HandleFunc("POST /exec/{id}/start", rec(func(w http.ResponseWriter, _ *http.Request) {
		// one stdout frame carrying "hi"
		w.Write([]byte{1, 0, 0, 0, 0, 0, 0, 2, 'h', 'i'})
	}))
	mux.HandleFunc("GET /exec/{id}/json", rec(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		e := f.execs[r.PathValue("id")]
		code := 0
		if len(e.cmd) > 1 && e.cmd[0] == "test" && f.readyAfter > 0 {
			f.readyAfter--
			code = 1
		}
		j(w, 200, map[string]int{"ExitCode": code})
	}))
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	c, err := NewClient(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	d := New(c, "127.0.0.1", "eth0")
	d.readyWait = 5 * time.Second
	return f, d
}

func (f *fakeDaemon) called(substr string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.Contains(c, substr) {
			n++
		}
	}
	return n
}

func spec() runtime.Spec {
	return runtime.Spec{
		InstanceID: 202000001, Name: "vmi202000001", ImageName: "ubuntu-24.04", DockerImage: "ubuntu:24.04",
		CPUCores: 4, RAMMb: 8192, DefaultUser: "admin", ResourceLimits: true,
		SSHKeys: []string{"ssh-ed25519 AAAA a", "ssh-ed25519 BBBB b"}, RootPassword: "Abcdef1!@x",
		UserData: "#cloud-config\nruncmd:\n  - echo hello\n",
		Region:   "EU", DataCenter: "European Union 1", ProductID: "V153",
		FQDN: "vmd202000001.contalocal.internal", APIURL: "http://host.docker.internal:4580",
		S3URL: "https://host.docker.internal:7481", S3AccessKey: "test", S3SecretKey: "test",
		S3CACert: "-----BEGIN CERTIFICATE-----\ntest-ca\n-----END CERTIFICATE-----\n",
	}
}

func TestCreateBuildsImageOnceAndConfiguresContainer(t *testing.T) {
	f, d := newFake(t)
	f.readyAfter = 2 // not ready for the first two polls
	ctx := context.Background()
	if err := d.Create(ctx, spec()); err != nil {
		t.Fatal(err)
	}
	if f.called("POST /build") != 1 {
		t.Fatalf("builds = %d", f.called("POST /build"))
	}
	c := f.containers["cid-contalocal-202000001"]
	if c == nil || !c.running {
		t.Fatalf("container not running: %+v", c)
	}
	seed := f.archives[c.id]
	if !strings.Contains(seed["var/lib/cloud/seed/nocloud/meta-data"], "instance-id: contalocal-202000001") ||
		!strings.Contains(seed["var/lib/cloud/seed/nocloud/meta-data"], "availability-zone: European Union 1") ||
		!strings.Contains(seed["var/lib/cloud/seed/nocloud/meta-data"], "fqdn: vmd202000001.contalocal.internal") {
		t.Fatalf("seed metadata: %v", seed)
	}
	if seed["var/lib/cloud/seed/nocloud/user-data"] != spec().UserData {
		t.Fatalf("seed user-data: %q", seed["var/lib/cloud/seed/nocloud/user-data"])
	}
	if got := seed["etc/cloud/cloud.cfg.d/99-contalocal-host.cfg"]; !strings.Contains(got, "fqdn: vmd202000001.contalocal.internal") {
		t.Fatalf("cloud.cfg.d fqdn: %q", got)
	}
	body := c.body
	hc := body["HostConfig"].(map[string]any)
	if hc["Memory"].(float64) != 8192*1024*1024 || hc["NanoCpus"].(float64) != 4e9 {
		t.Fatalf("limits: %v", hc)
	}
	if !strings.Contains(fmt.Sprint(hc["ExtraHosts"]), "host.docker.internal:host-gateway") {
		t.Fatalf("host gateway: %v", hc["ExtraHosts"])
	}
	pb := hc["PortBindings"].(map[string]any)["22/tcp"].([]any)[0].(map[string]any)
	if pb["HostIp"] != "127.0.0.1" || pb["HostPort"] == "" {
		t.Fatalf("port binding: %v", pb)
	}
	labels := body["Labels"].(map[string]any)
	if labels[labelInstance] != "202000001" || labels[labelUser] != "admin" || labels[labelPort] != pb["HostPort"] {
		t.Fatalf("labels: %v", labels)
	}
	env := fmt.Sprint(body["Env"])
	for _, want := range []string{"CL_USER=admin", "CL_PASSWORD=Abcdef1!@x", "CL_FQDN=vmd202000001.contalocal.internal",
		"CONTA_LOCAL_API_URL=http://host.docker.internal:4580",
		"CONTA_LOCAL_S3_URL=https://host.docker.internal:7481",
		"AWS_ENDPOINT_URL=https://host.docker.internal:7481",
		"AWS_ACCESS_KEY_ID=test", "AWS_SECRET_ACCESS_KEY=test",
		"CONTA_LOCAL_S3_CA=-----BEGIN CERTIFICATE-----",
		"SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt",
		"ssh-ed25519 AAAA a\nssh-ed25519 BBBB b"} {
		if !strings.Contains(env, want) {
			t.Fatalf("env lacks %q: %s", want, env)
		}
	}
	if f.readyAfter != 0 {
		t.Fatal("did not wait for readiness")
	}

	// second instance with same base: image already built, no rebuild
	s2 := spec()
	s2.InstanceID = 202000002
	if err := d.Create(ctx, s2); err != nil {
		t.Fatal(err)
	}
	if f.called("POST /build") != 1 {
		t.Fatalf("rebuilt: %d", f.called("POST /build"))
	}
}

func TestSystemdGuestUsesPrivilegedInit(t *testing.T) {
	f, d := newFake(t)
	ctx := context.Background()
	s := spec()
	s.GuestRuntime = "systemd"
	if err := d.Create(ctx, s); err != nil {
		t.Fatal(err)
	}
	if f.called("POST /build") != 1 {
		t.Fatalf("builds = %d", f.called("POST /build"))
	}
	c := f.containers["cid-contalocal-202000001"]
	if c == nil || !c.running {
		t.Fatalf("container not running: %+v", c)
	}
	hc := c.body["HostConfig"].(map[string]any)
	if hc["Privileged"] != true || hc["CgroupnsMode"] != "private" {
		t.Fatalf("systemd host config: %v", hc)
	}
	if !strings.Contains(fmt.Sprint(hc["Tmpfs"]), "/run/lock") {
		t.Fatalf("systemd tmpfs: %v", hc["Tmpfs"])
	}
	if c.body["StopSignal"] != "SIGRTMIN+3" {
		t.Fatalf("stop signal: %v", c.body["StopSignal"])
	}
	if !strings.Contains(fmt.Sprint(c.body["Env"]), "container=docker") {
		t.Fatalf("systemd env: %v", c.body["Env"])
	}
	df := dockerfileSystemd("ubuntu:24.04")
	if !strings.Contains(df, "systemd-sysv") || !strings.Contains(df, "cloud-init") || !strings.Contains(df, "STOPSIGNAL SIGRTMIN+3") {
		t.Fatalf("systemd Dockerfile: %s", df)
	}
	if !strings.Contains(df, "multi-user.target.wants/cl-ready.service") {
		t.Fatal("systemd Dockerfile does not link cl-ready.service explicitly")
	}
	if !strings.Contains(scriptSystemdEntry, "exec /sbin/init") {
		t.Fatal("systemd entrypoint does not exec init")
	}
}

func TestPublishPortsReturnsHostMappings(t *testing.T) {
	f, d := newFake(t)
	ctx := context.Background()
	s := spec()
	s.PublishPorts = []runtime.PortMapping{{Container: 80}, {Container: 443, Host: 18443}}
	if err := d.Create(ctx, s); err != nil {
		t.Fatal(err)
	}
	hc := f.containers["cid-contalocal-202000001"].body["HostConfig"].(map[string]any)
	pb := hc["PortBindings"].(map[string]any)
	if _, ok := pb["80/tcp"]; !ok {
		t.Fatalf("80 not published: %v", pb)
	}
	if _, ok := pb["443/tcp"]; !ok {
		t.Fatalf("443 not published: %v", pb)
	}
	conn, err := d.Connection(ctx, s.InstanceID)
	if err != nil {
		t.Fatal(err)
	}
	if conn.Ports["80/tcp"] == 0 || conn.Ports["443/tcp"] != 18443 {
		t.Fatalf("published ports: %v", conn.Ports)
	}
	edge := f.networks[edgeNetwork]
	if edge == nil || !edge.members["cid-contalocal-202000001"] {
		t.Fatalf("edge network membership: %+v", edge)
	}
	aliases := edge.aliases["cid-contalocal-202000001"]
	if !strings.Contains(fmt.Sprint(aliases), "vmd202000001") || !strings.Contains(fmt.Sprint(aliases), "vmd202000001.contalocal.internal") {
		t.Fatalf("edge aliases: %v", aliases)
	}
	target, err := d.HTTPTarget(ctx, s.InstanceID, 80)
	if err != nil || target != "http://127.0.0.1:"+fmt.Sprint(conn.Ports["80/tcp"]) {
		t.Fatalf("HTTP target: %q %v", target, err)
	}
	// A port that is not published falls back to the edge-network address.
	if target, err := d.HTTPTarget(ctx, s.InstanceID, 81); err != nil || target != "http://172.18.0.2:81" {
		t.Fatalf("direct edge target: %q %v", target, err)
	}
}

func TestSystemdGuestRejectsNonAptBase(t *testing.T) {
	_, d := newFake(t)
	s := spec()
	s.GuestRuntime = "systemd"
	s.DockerImage = "almalinux:9"
	if err := d.Create(context.Background(), s); err == nil || !strings.Contains(err.Error(), "apt-based") {
		t.Fatalf("expected apt-base error, got %v", err)
	}
}

func TestCreateRejectsImageWithoutDockerMapping(t *testing.T) {
	_, d := newFake(t)
	s := spec()
	s.DockerImage, s.ImageName = "", "my-custom-iso"
	err := d.Create(context.Background(), s)
	if err == nil || !strings.Contains(err.Error(), "my-custom-iso") {
		t.Fatalf("err = %v", err)
	}
}

func TestBuildFailureSurfaces(t *testing.T) {
	f, d := newFake(t)
	f.buildErr = "apt-get failed"
	err := d.Create(context.Background(), spec())
	if err == nil || !strings.Contains(err.Error(), "apt-get failed") {
		t.Fatalf("err = %v", err)
	}
}

func TestLifecycleAndReinstall(t *testing.T) {
	f, d := newFake(t)
	ctx := context.Background()
	s := spec()
	if err := d.Create(ctx, s); err != nil {
		t.Fatal(err)
	}
	c := f.containers["cid-contalocal-202000001"]
	if err := d.Stop(ctx, s.InstanceID); err != nil || c.running {
		t.Fatalf("stop: %v running=%v", err, c.running)
	}
	if err := d.Stop(ctx, s.InstanceID); err != nil { // 304 not an error
		t.Fatalf("double stop: %v", err)
	}
	if err := d.Start(ctx, s.InstanceID); err != nil || !c.running {
		t.Fatalf("start: %v", err)
	}
	if err := d.Restart(ctx, s.InstanceID); err != nil {
		t.Fatal(err)
	}
	// reinstall replaces the container
	s.DockerImage = "debian:12"
	if err := d.Reinstall(ctx, s); err != nil {
		t.Fatal(err)
	}
	if len(f.containers) != 1 {
		t.Fatalf("containers = %d", len(f.containers))
	}
	if got := f.containers["cid-contalocal-202000001"].body["Image"].(string); !strings.Contains(got, "debian-12") {
		t.Fatalf("image after reinstall: %s", got)
	}
	if err := d.Destroy(ctx, s.InstanceID); err != nil || len(f.containers) != 0 {
		t.Fatalf("destroy: %v", err)
	}
	if err := d.Destroy(ctx, s.InstanceID); err != nil { // already gone is fine
		t.Fatalf("destroy twice: %v", err)
	}
}

func TestResetPasswordRestoresStoppedState(t *testing.T) {
	f, d := newFake(t)
	ctx := context.Background()
	s := spec()
	_ = d.Create(ctx, s)
	_ = d.Stop(ctx, s.InstanceID)
	s.RootPassword = "NewPass1!@x"
	if err := d.ResetPassword(ctx, s); err != nil {
		t.Fatal(err)
	}
	if f.containers["cid-contalocal-202000001"].running {
		t.Fatal("container should be stopped again after reset on a stopped instance")
	}
	var found bool
	for _, e := range f.execs {
		if len(e.cmd) == 1 && e.cmd[0] == "/usr/local/bin/cl-set" && strings.Contains(fmt.Sprint(e.env), "CL_PASSWORD=NewPass1!@x") {
			found = true
		}
	}
	if !found {
		t.Fatalf("cl-set exec not issued: %v", f.execs)
	}
}

func TestConnectionAndReconcile(t *testing.T) {
	f, d := newFake(t)
	ctx := context.Background()
	for _, id := range []int64{1, 2} {
		s := spec()
		s.InstanceID = id
		if err := d.Create(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	cn, err := d.Connection(ctx, 1)
	if err != nil || cn.Host != "127.0.0.1" || cn.Port == 0 || cn.User != "admin" || !cn.Running {
		t.Fatalf("conn: %+v %v", cn, err)
	}
	if _, err := d.Connection(ctx, 99); err == nil {
		t.Fatal("expected error for unknown instance")
	}
	if err := d.Reconcile(ctx, runtime.Known{
		Instance: func(id int64) bool { return id == 1 },
		Network:  func(int64) bool { return true },
		Snapshot: func(int64, string) bool { return true },
	}); err != nil {
		t.Fatal(err)
	}
	if len(f.containers) != 1 || f.containers["cid-contalocal-1"] == nil {
		t.Fatalf("reconcile kept wrong containers: %v", f.containers)
	}
}

func TestDemux(t *testing.T) {
	raw := []byte{1, 0, 0, 0, 0, 0, 0, 3, 'a', 'b', 'c', 2, 0, 0, 0, 0, 0, 0, 2, '!', '\n'}
	if got := demux(raw); got != "abc!" {
		t.Fatalf("demux = %q", got)
	}
}

func TestImageTagTracksScripts(t *testing.T) {
	a, b := imageTag("ubuntu:24.04"), imageTag("debian:12")
	if a == b || !strings.HasPrefix(a, "contalocal/ubuntu-24.04:") {
		t.Fatalf("tags: %s %s", a, b)
	}
	if !strings.Contains(dockerfile("almalinux:9"), "dnf install") || !strings.Contains(dockerfile("debian:12"), "apt-get") {
		t.Fatal("package manager selection")
	}
	if !strings.Contains(dockerfile("debian:12"), "cloud-init") || !strings.Contains(dockerfile("almalinux:9"), "cloud-init") {
		t.Fatal("cloud-init should be installed")
	}
	if !strings.Contains(dockerfile("opensuse/leap:15.6"), "zypper") || !strings.Contains(dockerfile("archlinux:latest"), "pacman") {
		t.Fatal("zypper/pacman selection")
	}
}

func TestCandidatesOrder(t *testing.T) {
	env := map[string]string{"CONTA_LOCAL_DOCKER_HOST": "unix:///a.sock", "DOCKER_HOST": "tcp://h:2375", "XDG_RUNTIME_DIR": "/run/user/1"}
	got := candidates(func(k string) string { return env[k] }, "", "unix:///ctx.sock")
	want := []string{"unix:///a.sock", "tcp://h:2375", "unix:///ctx.sock", "unix:///run/user/1/podman/podman.sock", "unix:///var/run/docker.sock"}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i, w := range want {
		if got[i].host != w {
			t.Fatalf("[%d] %s != %s", i, got[i].host, w)
		}
	}
	if !got[0].explicit || !got[1].explicit || got[2].explicit {
		t.Fatal("explicit flags wrong")
	}
}

func TestNewClientRejectsBadScheme(t *testing.T) {
	if _, err := NewClient("ssh://host"); err == nil {
		t.Fatal("ssh should be unsupported")
	}
}

func TestResourceLimitsClampedToEngine(t *testing.T) {
	f, d := newFake(t)
	f.ncpu, f.memTotal = 2, 4<<30 // small VM, plan wants 4 CPUs / 8 GB
	if err := d.Create(context.Background(), spec()); err != nil {
		t.Fatal(err)
	}
	hc := f.containers["cid-contalocal-202000001"].body["HostConfig"].(map[string]any)
	if hc["NanoCpus"].(float64) != 2e9 || hc["Memory"].(float64) != float64(4<<30) {
		t.Fatalf("limits not clamped: %v", hc)
	}
}

func TestPrivateNetworkFallsBackToInternalBridge(t *testing.T) {
	f, d := newFake(t)
	f.rejectDriver = "macvlan"
	if err := d.CreateNetwork(context.Background(), runtime.NetworkRef{ID: 10001, CIDR: "10.0.0.0/22"}); err != nil {
		t.Fatal(err)
	}
	n := f.networks["contalocal-pn-10001"]
	if n == nil || n.driver != "bridge" || !n.internal {
		t.Fatalf("fallback network: %+v", n)
	}
}

func TestPublicNetworkUsesEmulatedAddress(t *testing.T) {
	f, d := newFake(t)
	s := spec()
	s.PublicIP = "198.18.0.2"
	if err := d.Create(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	n := f.networks[edgeNetwork]
	if n == nil || n.subnet != publicSubnet {
		t.Fatalf("edge network: %+v", n)
	}
	cid := "cid-contalocal-202000001"
	if n.ips[cid] != "198.18.0.2" {
		t.Fatalf("public ip = %q", n.ips[cid])
	}
	hc := f.containers[cid].body["HostConfig"].(map[string]any)
	if hc["NetworkMode"] != edgeNetwork {
		t.Fatalf("network mode: %v", hc["NetworkMode"])
	}
}

func TestEdgeNetworkMigratesToPublicSubnet(t *testing.T) {
	f, d := newFake(t)
	// An old edge network with a Docker-chosen subnet and two guests: one
	// created with the public-ip labels, one from before they existed.
	f.networks[edgeNetwork] = &fakeNetwork{
		subnet: "192.168.97.0/24", labels: map[string]string{labelEdge: "1"},
		members: map[string]bool{"cid-a": true, "cid-b": true},
		aliases: map[string][]string{"cid-a": {"vmd1"}, "cid-b": {"vmd2"}},
		ips:     map[string]string{"cid-a": "192.168.97.2", "cid-b": "192.168.97.7"},
	}
	f.containers["cid-a"] = &fakeContainer{id: "cid-a", name: "contalocal-100000001",
		body: map[string]any{"Labels": map[string]any{labelPublicIP: "198.18.0.2", labelAliases: "vmd1,vmd1.example", labelInstance: "100000001"}}, ports: map[string]string{}}
	f.containers["cid-b"] = &fakeContainer{id: "cid-b", name: "contalocal-100000002",
		body: map[string]any{"Labels": map[string]any{}}, ports: map[string]string{}}
	if err := d.Create(context.Background(), spec()); err != nil {
		t.Fatal(err)
	}
	n := f.networks[edgeNetwork]
	if n.subnet != publicSubnet || n.subnet6 != publicIPv6Subnet || !n.enableIPv6 {
		t.Fatalf("subnets = %q %q ipv6=%v", n.subnet, n.subnet6, n.enableIPv6)
	}
	if !n.members["cid-a"] || n.ips["cid-a"] != "198.18.0.2" {
		t.Fatalf("labeled guest not reconnected: %+v", n)
	}
	if got := n.ips6["cid-a"]; got != addressing.PublicIPv6(100000001) {
		t.Fatalf("labeled guest ipv6 = %q", got)
	}
	if got := n.aliases["cid-a"]; len(got) != 2 || got[0] != "vmd1" || got[1] != "vmd1.example" {
		t.Fatalf("aliases = %v", got)
	}
	if n.ips["cid-b"] != "198.18.0.7" {
		t.Fatalf("unlabeled guest ip = %q (want host number kept)", n.ips["cid-b"])
	}
}

func TestSnapshotRollbackKeepsPortAndReattachesNetworks(t *testing.T) {
	f, d := newFake(t)
	ctx := context.Background()
	s := spec()
	s.PrivateNetworks = []runtime.NetworkRef{{ID: 10001, CIDR: "10.0.0.0/22"}}
	if err := d.Create(ctx, s); err != nil {
		t.Fatal(err)
	}
	cname1 := "contalocal-202000001"
	if n := f.networks["contalocal-pn-10001"]; n == nil || n.subnet != "10.0.0.0/22" || !n.members["cid-"+cname1] {
		t.Fatalf("network not created/attached: %+v", n)
	} else if n.driver != "macvlan" || n.parent != "eth0" {
		t.Fatalf("private network should be macvlan on the parent interface: %+v", n)
	}
	before, _ := d.Connection(ctx, s.InstanceID)

	if err := d.Snapshot(ctx, s, "snap1"); err != nil {
		t.Fatal(err)
	}
	lbl := f.snapshots["contalocal/snapshot-202000001:snap1"]
	if lbl[labelSnapshot] != "snap1" || lbl[labelSnapInst] != "202000001" {
		t.Fatalf("snapshot labels: %v", lbl)
	}

	if err := d.Rollback(ctx, s, "snap1"); err != nil {
		t.Fatal(err)
	}
	c := f.containers["cid-"+cname1]
	if c == nil || !c.running || c.body["Image"] != "contalocal/snapshot-202000001:snap1" {
		t.Fatalf("rollback container: %+v", c)
	}
	after, _ := d.Connection(ctx, s.InstanceID)
	if after.Port != before.Port {
		t.Fatalf("port changed on rollback: %d -> %d", before.Port, after.Port)
	}
	if !f.networks["contalocal-pn-10001"].members["cid-"+cname1] {
		t.Fatal("network not re-attached after rollback")
	}
	if err := d.DeleteSnapshot(ctx, s.InstanceID, "snap1"); err != nil || len(f.snapshots) != 0 {
		t.Fatalf("delete snapshot: %v %v", err, f.snapshots)
	}
	if err := d.DeleteSnapshot(ctx, s.InstanceID, "snap1"); err != nil {
		t.Fatalf("delete twice: %v", err)
	}
}

func TestNetworkAttachDetachIdempotent(t *testing.T) {
	f, d := newFake(t)
	ctx := context.Background()
	s := spec()
	_ = d.Create(ctx, s)
	n := runtime.NetworkRef{ID: 7, CIDR: "10.0.4.0/22"}
	if err := d.CreateNetwork(ctx, n); err != nil {
		t.Fatal(err)
	}
	if err := d.CreateNetwork(ctx, n); err != nil { // exists: fine
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ { // second attach hits "already exists"
		if err := d.AttachNetwork(ctx, s.InstanceID, n); err != nil {
			t.Fatalf("attach %d: %v", i, err)
		}
	}
	for i := 0; i < 2; i++ { // second detach hits "not connected"
		if err := d.DetachNetwork(ctx, s.InstanceID, n); err != nil {
			t.Fatalf("detach %d: %v", i, err)
		}
	}
	if err := d.DeleteNetwork(ctx, 7); err != nil || len(f.networks) != 1 || f.networks[edgeNetwork] == nil {
		t.Fatalf("delete network: %v %v", err, f.networks)
	}
	if err := d.DeleteNetwork(ctx, 7); err != nil {
		t.Fatalf("delete twice: %v", err)
	}
}

func TestReconcileRemovesOrphanSnapshotsAndNetworks(t *testing.T) {
	f, d := newFake(t)
	ctx := context.Background()
	s := spec()
	_ = d.Create(ctx, s)
	_ = d.Snapshot(ctx, s, "keep")
	_ = d.Snapshot(ctx, s, "orphan")
	_ = d.CreateNetwork(ctx, runtime.NetworkRef{ID: 1, CIDR: "10.0.0.0/22"})
	_ = d.CreateNetwork(ctx, runtime.NetworkRef{ID: 2, CIDR: "10.0.4.0/22"})
	err := d.Reconcile(ctx, runtime.Known{
		Instance: func(int64) bool { return true },
		Network:  func(id int64) bool { return id == 1 },
		Snapshot: func(_ int64, sid string) bool { return sid == "keep" },
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.snapshots) != 1 || f.snapshots["contalocal/snapshot-202000001:keep"] == nil {
		t.Fatalf("snapshots: %v", f.snapshots)
	}
	if len(f.networks) != 2 || f.networks["contalocal-pn-1"] == nil || f.networks[edgeNetwork] == nil {
		t.Fatalf("networks: %v", f.networks)
	}
}

func TestResourceLimitsCanBeDisabled(t *testing.T) {
	f, d := newFake(t)
	s := spec()
	s.ResourceLimits = false
	if err := d.Create(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	hc := f.containers["cid-contalocal-202000001"].body["HostConfig"].(map[string]any)
	if _, ok := hc["Memory"]; ok {
		t.Fatalf("Memory limit should be omitted: %v", hc)
	}
	if _, ok := hc["NanoCpus"]; ok {
		t.Fatalf("NanoCpus limit should be omitted: %v", hc)
	}
}
