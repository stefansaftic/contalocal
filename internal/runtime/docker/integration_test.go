package docker

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stefansaftic/contalocal/internal/addressing"
	"github.com/stefansaftic/contalocal/internal/config"
	"github.com/stefansaftic/contalocal/internal/edge"
	"github.com/stefansaftic/contalocal/internal/runtime"
	"github.com/stefansaftic/contalocal/internal/store"
)

// Runs against a real engine (Colima, Podman, Docker...). Needs network on the
// first run to build the sshd image:
//
//	CONTA_LOCAL_INTEGRATION=1 go test ./internal/runtime/docker -run Integration -v
func TestIntegrationRealEngine(t *testing.T) {
	if os.Getenv("CONTA_LOCAL_INTEGRATION") == "" {
		t.Skip("set CONTA_LOCAL_INTEGRATION=1 to run against a real container engine")
	}
	ctx := context.Background()
	c, err := Discover(ctx)
	if err != nil {
		t.Fatal(err)
	}
	d := New(c, "127.0.0.1", "eth0")
	const id = 909090909
	t.Cleanup(func() { _ = d.Destroy(ctx, id) })

	s := runtime.Spec{InstanceID: id, Name: "it", ImageName: "debian-12", DockerImage: "debian:12",
		CPUCores: 1, RAMMb: 256, DefaultUser: "admin", RootPassword: "Abcdef1!@x"}
	if err := d.Create(ctx, s); err != nil {
		t.Fatal(err)
	}
	banner := func() string {
		cn, err := d.Connection(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		conn, err := net.DialTimeout("tcp", fmt.Sprintf("%s:%d", cn.Host, cn.Port), 5*time.Second)
		if err != nil {
			return "dial error: " + err.Error()
		}
		defer conn.Close()
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		line, _ := bufio.NewReader(conn).ReadString('\n')
		return line
	}
	if b := banner(); !strings.HasPrefix(b, "SSH-2.0") {
		t.Fatalf("no SSH banner after create: %q", b)
	}
	if err := d.Stop(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := d.Start(ctx, id); err != nil {
		t.Fatal(err)
	}
	if b := banner(); !strings.HasPrefix(b, "SSH-2.0") {
		t.Fatalf("no SSH banner after stop/start: %q", b)
	}
	s.RootPassword = "Newpass9!@z"
	if err := d.ResetPassword(ctx, s); err != nil {
		t.Fatal(err)
	}
	if code, out, err := c.Exec(ctx, cname(id), nil, []string{"cat", "/etc/cl-password"}); err != nil || code != 0 || out != "Newpass9!@z" {
		t.Fatalf("password not persisted: code=%d out=%q err=%v", code, out, err)
	}
	if err := d.Destroy(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Connection(ctx, id); err == nil {
		t.Fatal("container still present after destroy")
	}
}

// The guest really gets its public IPv6 address, and firewall rules are
// enforced inside it and survive runtime updates and a stop/start.
func TestIntegrationIPv6AndFirewall(t *testing.T) {
	if os.Getenv("CONTA_LOCAL_INTEGRATION") == "" {
		t.Skip("set CONTA_LOCAL_INTEGRATION=1 to run against a real container engine")
	}
	ctx := context.Background()
	c, err := Discover(ctx)
	if err != nil {
		t.Fatal(err)
	}
	d := New(c, "127.0.0.1", "eth0")
	const id = 909090921
	t.Cleanup(func() { _ = d.Destroy(ctx, id) })

	v6 := addressing.PublicIPv6(id)
	s := runtime.Spec{InstanceID: id, Name: "it-fw", ImageName: "debian-12", DockerImage: "debian:12",
		PublicIP: "198.18.9.21", PublicIPv6: v6,
		Firewall: []runtime.FirewallRule{{
			Protocol: "tcp", DestPorts: []string{"2222"},
			SrcIPv4: []string{"AnyIPv4"}, SrcIPv6: []string{"AnyIPv6"}, Action: "accept",
		}}}
	if err := d.Create(ctx, s); err != nil {
		t.Fatal(err)
	}
	sh := func(cmd string) (int, string) {
		code, out, err := c.Exec(ctx, cname(id), nil, []string{"sh", "-c", cmd})
		if err != nil {
			t.Fatalf("%s: %v", cmd, err)
		}
		return code, out
	}
	if _, out := sh("cat /proc/net/if_inet6"); !strings.Contains(out, fmt.Sprintf("%x", []byte(net.ParseIP(v6).To16()))) {
		t.Fatalf("guest has no %s: %s", v6, out)
	}
	if code, out := sh("iptables -S CONTA_LOCAL_FW"); code != 0 || !strings.Contains(out, "--dports 2222") {
		t.Fatalf("firewall not applied: %d %s", code, out)
	}
	// Runtime update replaces the rule set.
	if err := d.ApplyFirewall(ctx, id, []runtime.FirewallRule{{
		Protocol: "udp", DestPorts: []string{"5353"}, SrcIPv4: []string{"AnyIPv4"}, Action: "drop",
	}}); err != nil {
		t.Fatal(err)
	}
	if _, out := sh("iptables -S CONTA_LOCAL_FW"); strings.Contains(out, "2222") || !strings.Contains(out, "5353") {
		t.Fatalf("rules not replaced: %s", out)
	}
	// The rules are stored in the guest, so a stop/start re-applies them.
	if err := d.Stop(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := d.Start(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, out := sh("iptables -S CONTA_LOCAL_FW"); !strings.Contains(out, "5353") {
		t.Fatalf("rules lost after restart: %s", out)
	}
	// An empty rule set removes the chain.
	if err := d.ApplyFirewall(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if code, _ := sh("iptables -S CONTA_LOCAL_FW"); code == 0 {
		t.Fatal("chain still present after removing the firewall")
	}
}

// The NoCloud seed is copied before start and cloud-init runs the user-data.
func TestIntegrationCloudInit(t *testing.T) {
	if os.Getenv("CONTA_LOCAL_INTEGRATION") == "" {
		t.Skip("set CONTA_LOCAL_INTEGRATION=1 to run against a real container engine")
	}
	ctx := context.Background()
	c, err := Discover(ctx)
	if err != nil {
		t.Fatal(err)
	}
	d := New(c, "127.0.0.1", "eth0")
	const id = 909090911
	t.Cleanup(func() { _ = d.Destroy(ctx, id) })

	s := runtime.Spec{InstanceID: id, Name: "it-ci", ImageName: "debian-12", DockerImage: "debian:12",
		DefaultUser: "root", Region: "EU", DataCenter: "European Union 1", ProductID: "V153",
		FQDN:     "it-ci.example.test",
		UserData: "#cloud-config\nruncmd:\n  - echo cloud-init-works > /tmp/cloud-init-works\n"}
	if err := d.Create(ctx, s); err != nil {
		t.Fatal(err)
	}
	sh := func(cmd string) string {
		_, out, _ := c.Exec(ctx, cname(id), nil, []string{"sh", "-c", cmd})
		return out
	}
	deadline := time.Now().Add(150 * time.Second)
	for {
		code, _, _ := c.Exec(ctx, cname(id), nil, []string{"test", "-f", "/tmp/cloud-init-works"})
		if code == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("cloud-init did not run user-data; status=%q log=%q seed=%q",
				sh("cloud-init status --long 2>&1 || true"), sh("cat /var/log/contalocal-init.log 2>&1 || true"), sh("cat /var/lib/cloud/seed/nocloud/meta-data 2>&1 || true"))
		}
		time.Sleep(2 * time.Second)
	}
	if got := strings.TrimSpace(sh("cat /tmp/cloud-init-works")); got != "cloud-init-works" {
		t.Fatalf("user-data output = %q", got)
	}
	if meta := sh("cat /var/lib/cloud/seed/nocloud/meta-data"); !strings.Contains(meta, "instance-id: contalocal-909090911") {
		t.Fatalf("seed meta-data = %q", meta)
	}
	if cloudID := strings.TrimSpace(sh("cloud-init query cloud_id 2>&1 || true")); cloudID != "nocloud" {
		t.Fatalf("cloud-init did not use NoCloud: cloud_id=%q status=%q", cloudID, sh("cloud-init status --long 2>&1 || true"))
	}
	if got := strings.TrimSpace(sh("cat /etc/cloud/cloud.cfg.d/99-contalocal-host.cfg 2>&1 || true")); !strings.Contains(got, "fqdn: it-ci.example.test") {
		t.Fatalf("instance FQDN config: %q", got)
	}
	if got := strings.TrimSpace(sh("hostname -f 2>&1 || true")); got != "it-ci.example.test" {
		t.Fatalf("hostname -f = %q", got)
	}
}

// The Floci-style systemd guest boots real systemd and cloud-init inside the
// privileged container.
func TestIntegrationSystemdGuest(t *testing.T) {
	if os.Getenv("CONTA_LOCAL_INTEGRATION") == "" {
		t.Skip("set CONTA_LOCAL_INTEGRATION=1 to run against a real container engine")
	}
	ctx := context.Background()
	c, err := Discover(ctx)
	if err != nil {
		t.Fatal(err)
	}
	d := New(c, "127.0.0.1", "eth0")
	const id = 909090912
	t.Cleanup(func() { _ = d.Destroy(ctx, id) })

	s := runtime.Spec{InstanceID: id, Name: "it-sd", ImageName: "ubuntu-24.04", DockerImage: "ubuntu:24.04",
		DefaultUser: "root", Region: "EU", DataCenter: "European Union 1", ProductID: "V153",
		GuestRuntime: "systemd", FQDN: "it-sd.example.test", PublishPorts: []runtime.PortMapping{{Container: 8080}},
		Firewall: []runtime.FirewallRule{{Protocol: "tcp", DestPorts: []string{"8080"}, SrcIPv4: []string{"AnyIPv4"}, Action: "accept"}},
		S3URL:    "https://host.docker.internal:7481", S3AccessKey: "test", S3SecretKey: "test",
		S3CACert: "-----BEGIN CERTIFICATE-----\ntest-ca\n-----END CERTIFICATE-----\n",
		UserData: "#cloud-config\nruncmd:\n  - echo systemd-guest > /tmp/systemd-guest\n"}
	if err := d.Create(ctx, s); err != nil {
		t.Fatal(err)
	}
	sh := func(cmd string) string {
		code, out, err := c.Exec(ctx, cname(id), nil, []string{"sh", "-c", cmd})
		if err != nil || code != 0 {
			t.Fatalf("exec %q: code=%d out=%q err=%v", cmd, code, out, err)
		}
		return strings.TrimSpace(out)
	}
	if got := sh("ps -p 1 -o comm="); got != "systemd" {
		t.Fatalf("PID 1 = %q", got)
	}
	// ssh and the firewall unit can still be activating when the guest is
	// reachable, so poll instead of asserting the first result.
	waitUnit := func(unit string) {
		t.Helper()
		deadline := time.Now().Add(60 * time.Second)
		var last string
		for {
			code, out, _ := c.Exec(ctx, cname(id), nil, []string{"sh", "-c", "systemctl is-active " + unit})
			last = strings.TrimSpace(out)
			if code == 0 && last == "active" {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s unit = %q", unit, last)
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
	waitUnit("ssh")
	waitUnit("cl-firewall")
	if got := sh("iptables -S CONTA_LOCAL_FW"); !strings.Contains(got, "--dports 8080") {
		t.Fatalf("systemd firewall rules: %q", got)
	}
	if got := sh("hostname -f"); got != s.FQDN {
		t.Fatalf("hostname -f = %q", got)
	}
	if got := sh("grep -F CONTA_LOCAL_S3_URL /etc/environment"); !strings.Contains(got, "https://host.docker.internal:7481") {
		t.Fatalf("systemd S3 env: %q", got)
	}
	if got := sh("cat /etc/profile.d/contalocal-s3.sh"); !strings.Contains(got, "AWS_ACCESS_KEY_ID=test") {
		t.Fatalf("systemd S3 profile: %q", got)
	}
	if got := sh("grep -F test-ca /usr/local/share/ca-certificates/contalocal-s3.crt"); !strings.Contains(got, "test-ca") {
		t.Fatalf("systemd S3 CA file: %q", got)
	}
	deadline := time.Now().Add(150 * time.Second)
	for {
		if code, _, _ := c.Exec(ctx, cname(id), nil, []string{"test", "-f", "/tmp/systemd-guest"}); code == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("cloud-init did not run user-data; status=%q log=%q", sh("cloud-init status --long 2>&1 || true"), sh("tail -50 /var/log/cloud-init-output.log 2>&1 || true"))
		}
		time.Sleep(2 * time.Second)
	}

	// Published application ports work like a VPS, not just SSH.
	sh("nohup python3 -m http.server 8080 >/tmp/http.log 2>&1 & echo started")
	conn, err := d.Connection(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	appPort := conn.Ports["8080/tcp"]
	if appPort == 0 {
		t.Fatalf("8080 not published: %v", conn.Ports)
	}
	var lastErr error
	ok := false
	for i := 0; i < 50; i++ {
		resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/", appPort))
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				ok = true
				break
			}
			lastErr = fmt.Errorf("status %d", resp.StatusCode)
		} else {
			lastErr = err
		}
		time.Sleep(200 * time.Millisecond)
	}
	if !ok {
		t.Fatalf("published port request: %v; http log=%q listen=%q", lastErr, sh("cat /tmp/http.log 2>&1 || true"), sh("ss -ltn 2>&1 || true"))
	}
}

// Instances join a shared edge network and receive short-name and FQDN
// aliases, plus the emulator endpoint in their environment.
func TestIntegrationEdgeDNSAndEndpoint(t *testing.T) {
	if os.Getenv("CONTA_LOCAL_INTEGRATION") == "" {
		t.Skip("set CONTA_LOCAL_INTEGRATION=1 to run against a real container engine")
	}
	ctx := context.Background()
	c, err := Discover(ctx)
	if err != nil {
		t.Fatal(err)
	}
	d := New(c, "127.0.0.1", "eth0")
	const idA, idB = 909090913, 909090914
	t.Cleanup(func() {
		_ = d.Destroy(ctx, idA)
		_ = d.Destroy(ctx, idB)
	})
	mk := func(id int64, name, fqdn string) runtime.Spec {
		return runtime.Spec{InstanceID: id, Name: name, ImageName: "debian-12", DockerImage: "debian:12",
			DefaultUser: "root", FQDN: fqdn, APIURL: "http://host.docker.internal:4580",
			S3URL: "https://host.docker.internal:7481", S3AccessKey: "test", S3SecretKey: "test",
			S3CACert: "-----BEGIN CERTIFICATE-----\ntest-ca\n-----END CERTIFICATE-----\n"}
	}
	a := mk(idA, "it-a", "it-a.example.test")
	b := mk(idB, "it-b", "it-b.example.test")
	if err := d.Create(ctx, a); err != nil {
		t.Fatal(err)
	}
	if err := d.Create(ctx, b); err != nil {
		t.Fatal(err)
	}
	sh := func(cmd string) string {
		code, out, err := c.Exec(ctx, cname(idA), nil, []string{"sh", "-c", cmd})
		if err != nil || code != 0 {
			t.Fatalf("exec %q: code=%d out=%q err=%v", cmd, code, out, err)
		}
		return strings.TrimSpace(out)
	}
	for _, name := range []string{"it-b", "it-b.example.test"} {
		if got := sh("getent hosts " + name); !strings.Contains(got, name) {
			t.Fatalf("edge DNS %s: %q", name, got)
		}
	}
	if got := sh("grep CONTA_LOCAL_API_URL /etc/environment"); !strings.Contains(got, "http://host.docker.internal:4580") {
		t.Fatalf("endpoint env: %q", got)
	}
	if got := sh("cat /etc/profile.d/contalocal.sh"); !strings.Contains(got, "CONTA_LOCAL_API_URL") {
		t.Fatalf("profile endpoint: %q", got)
	}
	for _, want := range []string{"CONTA_LOCAL_S3_URL=https://host.docker.internal:7481", "AWS_ENDPOINT_URL=https://host.docker.internal:7481"} {
		if got := sh("grep -F '" + want + "' /etc/environment"); got == "" {
			t.Fatalf("S3 env lacks %q: %q", want, got)
		}
	}
	if got := sh("cat /etc/profile.d/contalocal-s3.sh"); !strings.Contains(got, "AWS_ACCESS_KEY_ID=test") {
		t.Fatalf("S3 profile: %q", got)
	}
	if got := sh("grep -F test-ca /usr/local/share/ca-certificates/contalocal-s3.crt"); !strings.Contains(got, "test-ca") {
		t.Fatalf("S3 CA file: %q", got)
	}
}

// The HTTP edge proxy routes vmd1.server.localhost to the instance's port 80.
func TestIntegrationEdgeProxy(t *testing.T) {
	if os.Getenv("CONTA_LOCAL_INTEGRATION") == "" {
		t.Skip("set CONTA_LOCAL_INTEGRATION=1 to run against a real container engine")
	}
	ctx := context.Background()
	c, err := Discover(ctx)
	if err != nil {
		t.Fatal(err)
	}
	d := New(c, "127.0.0.1", "eth0")
	const id = 909090915
	t.Cleanup(func() { _ = d.Destroy(ctx, id) })
	s := runtime.Spec{InstanceID: id, Name: "it-edge", ImageName: "debian-12", DockerImage: "debian:12",
		DefaultUser: "root", FQDN: "it-edge.example.test", PublishPorts: []runtime.PortMapping{{Container: 80}}}
	if err := d.Create(ctx, s); err != nil {
		t.Fatal(err)
	}
	if _, out, err := c.Exec(ctx, cname(id), nil, []string{"sh", "-c", "nohup python3 -m http.server 80 >/tmp/http.log 2>&1 & echo ok"}); err != nil || !strings.Contains(out, "ok") {
		t.Fatalf("start http: %q %v", out, err)
	}
	st := store.NewMemory()
	if err := st.Put("instances", "it-edge", store.Doc{"instanceId": int64(id), "name": "it-edge"}); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{EdgeAddr: "127.0.0.1:0", EdgeHost: "server.localhost", EdgePort: 80, InstanceDomain: "example.test"}
	es := edge.New(cfg, st, d)
	if err := es.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		shutdown, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = es.Shutdown(shutdown)
	})
	var resp *http.Response
	for i := 0; i < 30; i++ {
		req, _ := http.NewRequest("GET", "http://"+es.Addr()+"/", nil)
		req.Host = "it-edge.server.localhost"
		resp, err = http.DefaultClient.Do(req)
		if err == nil && resp.StatusCode == 200 {
			break
		}
		if resp != nil {
			resp.Body.Close()
		}
		time.Sleep(200 * time.Millisecond)
	}
	if err != nil || resp == nil || resp.StatusCode != 200 {
		t.Fatalf("edge request: %v %v", resp, err)
	}
	resp.Body.Close()
}

// Snapshot/rollback restores files; private networks give the container a
// private address and survive re-creation.
func TestIntegrationSnapshotAndNetwork(t *testing.T) {
	if os.Getenv("CONTA_LOCAL_INTEGRATION") == "" {
		t.Skip("set CONTA_LOCAL_INTEGRATION=1 to run against a real container engine")
	}
	ctx := context.Background()
	c, err := Discover(ctx)
	if err != nil {
		t.Fatal(err)
	}
	d := New(c, "127.0.0.1", "eth0")
	const id, netID = 909090910, 909090
	net := runtime.NetworkRef{ID: netID, CIDR: "10.213.0.0/24"}
	t.Cleanup(func() {
		_ = d.Destroy(ctx, id)
		_ = d.DeleteSnapshot(ctx, id, "it-snap")
		_ = d.DeleteNetwork(ctx, netID)
	})
	sh := func(cmd string) string {
		code, out, err := c.Exec(ctx, cname(id), nil, []string{"sh", "-c", cmd})
		if err != nil || code != 0 {
			t.Fatalf("exec %q: code=%d out=%q err=%v", cmd, code, out, err)
		}
		return out
	}

	s := runtime.Spec{InstanceID: id, Name: "it2", ImageName: "debian-12", DockerImage: "debian:12",
		DefaultUser: "root", PrivateNetworks: []runtime.NetworkRef{net}}
	if err := d.Create(ctx, s); err != nil {
		t.Fatal(err)
	}
	if ips := sh("hostname -I"); !strings.Contains(ips, "10.213.0.") {
		t.Fatalf("no private address after create: %q", ips)
	}

	sh("echo v1 > /root/state")
	if err := d.Snapshot(ctx, s, "it-snap"); err != nil {
		t.Fatal(err)
	}
	sh("echo v2 > /root/state; touch /root/later")
	if err := d.Rollback(ctx, s, "it-snap"); err != nil {
		t.Fatal(err)
	}
	if got := sh("cat /root/state; test -e /root/later && echo later || echo gone"); got != "v1\ngone" {
		t.Fatalf("rollback state = %q", got)
	}
	if ips := sh("hostname -I"); !strings.Contains(ips, "10.213.0.") {
		t.Fatalf("network lost after rollback: %q", ips)
	}

	if err := d.DetachNetwork(ctx, id, net); err != nil {
		t.Fatal(err)
	}
	if ips := sh("hostname -I"); strings.Contains(ips, "10.213.0.") {
		t.Fatalf("still on network after detach: %q", ips)
	}
}

// Host mode installs the firewall in the host network namespace, not in the
// guest. It needs host networking and NET_ADMIN, so it is gated separately from
// the normal integration run.
func TestIntegrationHostFirewall(t *testing.T) {
	if os.Getenv("CONTA_LOCAL_INTEGRATION") == "" {
		t.Skip("set CONTA_LOCAL_INTEGRATION=1 to run against a real container engine")
	}
	if os.Getenv("CONTA_LOCAL_INTEGRATION_HOST_FW") == "" {
		t.Skip("set CONTA_LOCAL_INTEGRATION_HOST_FW=1 to test the host nftables helper")
	}
	ctx := context.Background()
	c, err := Discover(ctx)
	if err != nil {
		t.Fatal(err)
	}
	d := New(c, "127.0.0.1", "eth0")
	d.SetFirewallMode("host")
	if err := d.ensureFirewallHelper(ctx); err != nil {
		t.Skipf("host firewall helper unavailable on this engine: %v", err)
	}
	const id = 909090931
	t.Cleanup(func() { _ = d.Destroy(ctx, id) })

	s := runtime.Spec{InstanceID: id, Name: "it-hostfw", ImageName: "debian-12", DockerImage: "debian:12",
		PublicIP: "198.18.9.31",
		Firewall: []runtime.FirewallRule{{
			Protocol: "tcp", DestPorts: []string{"2222"},
			SrcIPv4: []string{"AnyIPv4"}, SrcIPv6: []string{"AnyIPv6"}, Action: "accept",
		}}}
	if err := d.Create(ctx, s); err != nil {
		t.Fatal(err)
	}
	if code, out, err := c.Exec(ctx, fwHelperName, nil, []string{"nft", "list", "table", "inet", fwTable(id)}); err != nil || code != 0 {
		t.Fatalf("host table missing: code=%d out=%q err=%v", code, out, err)
	}
	if code, _, err := c.Exec(ctx, cname(id), nil, []string{"iptables", "-S", "CONTA_LOCAL_FW"}); err == nil && code == 0 {
		t.Fatal("guest firewall chain present in host mode")
	}
	if err := d.ApplyFirewall(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if code, _, err := c.Exec(ctx, fwHelperName, nil, []string{"nft", "list", "table", "inet", fwTable(id)}); err == nil && code == 0 {
		t.Fatal("host table still present after removing the firewall")
	}
}
