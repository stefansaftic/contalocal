package docker

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"log"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/stefansaftic/contalocal/internal/addressing"
	"github.com/stefansaftic/contalocal/internal/runtime"
)

const (
	labelInstance = "contalocal.instance"
	labelPort     = "contalocal.port"
	labelUser     = "contalocal.user"
	labelNetwork  = "contalocal.internalwork"
	labelEdge     = "contalocal.edge"
	// labelNoIPv6 marks a public network created on an engine without IPv6,
	// so later boots don't retry (and rebuild the network) every time.
	labelNoIPv6   = "contalocal.no-ipv6"
	labelSnapshot = "contalocal.snapshot"
	labelSnapInst = "contalocal.snapshot-instance"
	// labelPublicIP and labelAliases record a guest's public address and DNS
	// names so the shared network can be migrated without losing them.
	labelPublicIP = "contalocal.public-ip"
	labelAliases  = "contalocal.dns-aliases"
	stopTimeout   = 10
	edgeNetwork   = "contalocal-edge"
	// publicSubnet is the RFC 2544 benchmarking range, used as the emulated
	// public address space: every instance gets the 198.18.x.y the API reports.
	publicSubnet = addressing.PublicSubnet
	// publicIPv6Subnet is the documentation prefix that carries each
	// instance's public IPv6 address on the same network.
	publicIPv6Subnet = addressing.PublicIPv6Subnet
)

// Driver backs each instance with one container running sshd.
type Driver struct {
	c         *Client
	bindAddr  string
	parent    string // macvlan parent for private networks
	readyWait time.Duration
	buildMu   sync.Mutex
	built     map[string]string // base image -> tag
	noIPv6    bool              // engine refused IPv6; don't retry every boot
	// firewallMode is "host", "guest" or "auto". The default in New is guest
	// so unit/integration tests stay self-contained; the server sets it from
	// CONTA_LOCAL_FIREWALL_MODE (default host).
	firewallMode string
	fwMu         sync.Mutex
	fwReady      bool
	fwErr        error
}

// New creates a driver. bindAddr is the host interface for SSH port mappings,
// parent the engine interface behind private networks (macvlan).
func New(c *Client, bindAddr, parent string) *Driver {
	if bindAddr == "" {
		bindAddr = "127.0.0.1"
	}
	if parent == "" {
		parent = "eth0"
	}
	return &Driver{c: c, bindAddr: bindAddr, parent: parent, readyWait: 90 * time.Second, built: map[string]string{}, firewallMode: "guest"}
}

// SetFirewallMode selects the firewall data plane. "host" enforces rules in a
// privileged nftables helper outside the guest (the Contabo-compatible cloud
// firewall), "guest" uses iptables inside the guest (OS hardening), and "auto"
// prefers host with a guest fallback.
func (d *Driver) SetFirewallMode(mode string) {
	switch mode {
	case "host", "guest", "auto":
		d.firewallMode = mode
	default:
		d.firewallMode = "host"
	}
}

func (*Driver) Name() string { return "docker" }

func cname(id int64) string { return fmt.Sprintf("contalocal-%d", id) }

// ensureImage builds the guest image for base once per process.
func (d *Driver) ensureImage(ctx context.Context, base string, systemd bool) (string, error) {
	key := base + "|" + fmt.Sprint(systemd)
	d.buildMu.Lock()
	defer d.buildMu.Unlock()
	if t, ok := d.built[key]; ok {
		return t, nil
	}
	tag := imageTagFor(base, systemd)
	exists, err := d.c.ImageExists(ctx, tag)
	if err != nil {
		return "", err
	}
	if !exists {
		log.Printf("docker runtime: building %s from %s (first use, needs network)", tag, base)
		tarCtx, err := buildContext(base, systemd)
		if err != nil {
			return "", err
		}
		if err := d.c.Build(ctx, tag, tarCtx); err != nil {
			return "", err
		}
	}
	d.built[key] = tag
	return tag, nil
}

func (d *Driver) Create(ctx context.Context, s runtime.Spec) error {
	if s.DockerImage == "" {
		return fmt.Errorf("image %q cannot run on the docker runtime (only standard Linux images are supported)", s.ImageName)
	}
	switch s.GuestRuntime {
	case "", "container":
	case "systemd":
		if !aptBase(s.DockerImage) {
			return fmt.Errorf("systemd guest runtime requires an apt-based image (ubuntu/debian), got %q", s.DockerImage)
		}
	default:
		return fmt.Errorf("unknown guest runtime %q (use container or systemd)", s.GuestRuntime)
	}
	tag, err := d.ensureImage(ctx, s.DockerImage, s.GuestRuntime == "systemd")
	if err != nil {
		return err
	}
	if err := d.c.Remove(ctx, cname(s.InstanceID)); err != nil { // clean slate (reinstall / retry)
		return err
	}
	port, err := freePort(d.bindAddr)
	if err != nil {
		return err
	}
	return d.run(ctx, s, tag, port)
}

// seedTar builds the NoCloud seed: meta-data plus the user's user-data.
func seedTar(s runtime.Spec, includeFirewall bool) (*bytes.Buffer, error) {
	meta := "instance-id: contalocal-" + strconv.FormatInt(s.InstanceID, 10) + "\n"
	if s.Name != "" {
		meta += "local-hostname: " + s.Name + "\n"
	}
	if s.Region != "" {
		meta += "region: " + s.Region + "\n"
	}
	if s.DataCenter != "" {
		meta += "availability-zone: " + s.DataCenter + "\n"
	}
	if s.ProductID != "" {
		meta += "instance-type: " + s.ProductID + "\n"
	}
	if s.FQDN != "" {
		meta += "fqdn: " + s.FQDN + "\n"
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	dirs := []string{"var/", "var/lib/", "var/lib/cloud/", "var/lib/cloud/seed/", "var/lib/cloud/seed/nocloud/"}
	if s.FQDN != "" {
		dirs = append(dirs, "etc/", "etc/cloud/", "etc/cloud/cloud.cfg.d/")
	}
	if includeFirewall && len(s.Firewall) > 0 {
		dirs = append(dirs, "usr/", "usr/local/", "usr/local/bin/")
	}
	for _, dir := range dirs {
		if err := tw.WriteHeader(&tar.Header{Name: dir, Typeflag: tar.TypeDir, Mode: 0o755}); err != nil {
			return nil, err
		}
	}
	files := []struct {
		name, body string
		mode       int64
	}{
		{"var/lib/cloud/seed/nocloud/meta-data", meta, 0o644},
		{"var/lib/cloud/seed/nocloud/user-data", s.UserData, 0o644},
	}
	if s.FQDN != "" {
		// cloud-init reads this before datasource handling, so the instance
		// gets the configured FQDN while keeping its short hostname.
		files = append(files, struct {
			name, body string
			mode       int64
		}{"etc/cloud/cloud.cfg.d/99-contalocal-host.cfg",
			"# Generated by contalocal\nfqdn: " + s.FQDN + "\n", 0o644})
	}
	if includeFirewall && len(s.Firewall) > 0 {
		// The entrypoint (or the systemd unit) applies this at every boot, so
		// the rules survive stop/start and reboot.
		files = append(files, struct {
			name, body string
			mode       int64
		}{"usr/local/bin/cl-firewall-apply", firewallScript(s.Firewall), 0o755})
	}
	for _, f := range files {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: f.mode, Size: int64(len(f.body))}); err != nil {
			return nil, err
		}
		if _, err := tw.Write([]byte(f.body)); err != nil {
			return nil, err
		}
	}
	return &buf, tw.Close()
}

// run creates, networks and starts the container from image tag on host port.
func (d *Driver) run(ctx context.Context, s runtime.Spec, tag string, port int) error {
	if err := d.ensureEdgeNetwork(ctx); err != nil {
		return err
	}
	user := s.DefaultUser
	if user == "" {
		user = "root"
	}
	env := []string{"CL_USER=" + user, "CL_SSH_KEYS=" + strings.Join(s.SSHKeys, "\n")}
	if s.RootPassword != "" {
		env = append(env, "CL_PASSWORD="+s.RootPassword)
	}
	if s.FQDN != "" {
		env = append(env, "CL_FQDN="+s.FQDN)
	}
	if s.APIURL != "" {
		env = append(env, "CONTA_LOCAL_API_URL="+s.APIURL, "CONTA_LOCAL_API_URL="+s.APIURL)
	}
	if s.S3URL != "" {
		env = append(env,
			"CONTA_LOCAL_S3_URL="+s.S3URL,
			"CONTA_LOCAL_S3_ACCESS_KEY="+s.S3AccessKey,
			"CONTA_LOCAL_S3_SECRET_KEY="+s.S3SecretKey,
			"AWS_ENDPOINT_URL="+s.S3URL,
			"AWS_ACCESS_KEY_ID="+s.S3AccessKey,
			"AWS_SECRET_ACCESS_KEY="+s.S3SecretKey,
			"AWS_DEFAULT_REGION=us-east-1",
			"AWS_S3_ADDRESSING_STYLE=path",
		)
	}
	if s.S3CACert != "" {
		env = append(env,
			"CONTA_LOCAL_S3_CA="+s.S3CACert,
			"SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt",
			"AWS_CA_BUNDLE=/etc/ssl/certs/ca-certificates.crt",
			"REQUESTS_CA_BUNDLE=/etc/ssl/certs/ca-certificates.crt",
			"NODE_EXTRA_CA_CERTS=/usr/local/share/ca-certificates/contalocal-s3.crt",
		)
	}
	systemd := s.GuestRuntime == "systemd"
	exposed := map[string]any{"22/tcp": map[string]any{}}
	bindings := map[string]any{"22/tcp": []map[string]string{{"HostIp": d.bindAddr, "HostPort": strconv.Itoa(port)}}}
	for _, pm := range s.PublishPorts {
		if pm.Container == 22 {
			continue // SSH already has a dedicated binding above
		}
		key := strconv.Itoa(pm.Container) + "/tcp"
		hostPort := ""
		if pm.Host > 0 {
			hostPort = strconv.Itoa(pm.Host)
		}
		exposed[key] = map[string]any{}
		bindings[key] = []map[string]string{{"HostIp": d.bindAddr, "HostPort": hostPort}}
	}
	host := map[string]any{
		"PortBindings":  bindings,
		"RestartPolicy": map[string]any{"Name": "no"},
		// Attach only the emulated public network at creation: the default
		// Docker bridge would be a second flat network between all guests.
		"NetworkMode": edgeNetwork,
		// A fresh /run on every start prevents the readiness marker (and other
		// boot state) from surviving stop/start.
		"Tmpfs": map[string]string{"/run": ""},
	}
	if systemd {
		// Floci-style systemd guest: privileged, with its own cgroup namespace
		// so systemd owns a private subtree and can run container workloads.
		host["Privileged"] = true
		host["CgroupnsMode"] = "private"
		host["Tmpfs"] = map[string]string{"/run": "", "/run/lock": ""}
		env = append(env, "container=docker")
	} else {
		// The guest's iptables manages its own netns; that needs NET_ADMIN.
		host["CapAdd"] = []string{"NET_ADMIN"}
	}
	if s.APIURL != "" {
		host["ExtraHosts"] = []string{"host.docker.internal:host-gateway"}
	}
	// Emulated plans can be larger than the engine (e.g. a small Colima VM), so
	// limits are clamped to the engine's capacity instead of failing creation.
	// CONTA_LOCAL_RESOURCE_LIMITS=false skips them entirely, which is useful
	// for labs that run several large guests on a smaller engine.
	if s.ResourceLimits {
		cpus, memMb := s.CPUCores, int64(s.RAMMb)
		if info, err := d.c.Info(ctx); err == nil {
			if info.NCPU > 0 && cpus > info.NCPU {
				cpus = info.NCPU
			}
			if mb := info.MemTotal / (1024 * 1024); mb > 0 && memMb > mb {
				memMb = mb
			}
		}
		if memMb > 0 {
			host["Memory"] = memMb * 1024 * 1024
		}
		if cpus > 0 {
			host["NanoCpus"] = int64(cpus) * 1_000_000_000
		}
	}
	aliases := []string{s.Name}
	if s.FQDN != "" {
		aliases = append(aliases, s.FQDN)
	}
	labels := map[string]string{
		labelInstance: strconv.FormatInt(s.InstanceID, 10),
		labelPort:     strconv.Itoa(port),
		labelUser:     user,
		labelAliases:  strings.Join(aliases, ","),
	}
	if s.PublicIP != "" {
		labels[labelPublicIP] = s.PublicIP
	}
	endpoint := map[string]any{"Aliases": aliases}
	ipam := map[string]string{}
	if s.PublicIP != "" {
		ipam["IPv4Address"] = s.PublicIP
	}
	if s.PublicIPv6 != "" && !d.noIPv6 {
		ipam["IPv6Address"] = s.PublicIPv6
	}
	if len(ipam) > 0 {
		endpoint["IPAMConfig"] = ipam
	}
	containerCfg := map[string]any{
		"Image":        tag,
		"Hostname":     s.Name,
		"Env":          env,
		"ExposedPorts": exposed,
		"Labels":       labels,
		"HostConfig":   host,
		"NetworkingConfig": map[string]any{
			"EndpointsConfig": map[string]any{edgeNetwork: endpoint},
		},
	}
	if systemd {
		containerCfg["StopSignal"] = "SIGRTMIN+3"
	}
	id, err := d.c.CreateContainer(ctx, cname(s.InstanceID), containerCfg)
	if err != nil {
		return err
	}
	seed, err := seedTar(s, d.firewallMode == "guest")
	if err != nil {
		return err
	}
	if err := d.c.CopyToContainer(ctx, id, "/", seed); err != nil {
		_ = d.c.Remove(ctx, cname(s.InstanceID))
		return fmt.Errorf("copy NoCloud seed: %w", err)
	}
	// Private networks are attached after creation; each member keeps the
	// address the API assigned it inside the network CIDR.
	for _, n := range s.PrivateNetworks {
		if err := d.ensureNetwork(ctx, n); err != nil {
			return err
		}
		if err := d.c.ConnectNetworkIP(ctx, netName(n.ID), id, n.IP, []string{s.Name}); err != nil {
			return err
		}
	}
	if err := d.c.Start(ctx, id); err != nil {
		return err
	}
	if err := d.waitReady(ctx, id); err != nil {
		return err
	}
	if d.firewallMode != "guest" {
		if len(s.Firewall) > 0 {
			if err := d.ApplyFirewall(ctx, s.InstanceID, s.Firewall); err != nil {
				log.Printf("docker runtime: applying firewall to instance %d: %v", s.InstanceID, err)
			}
		} else if err := d.removeHostFirewall(ctx, s.InstanceID); err != nil {
			log.Printf("docker runtime: clearing host firewall for instance %d: %v", s.InstanceID, err)
		}
	}
	return nil
}

// waitReady polls until the entrypoint has started sshd.
func (d *Driver) waitReady(ctx context.Context, id string) error {
	deadline := time.Now().Add(d.readyWait)
	for {
		code, out, err := d.c.Exec(ctx, id, nil, []string{"test", "-f", "/run/cl-ready"})
		if err == nil && code == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("instance did not become ready within %s (last: code=%d out=%q err=%v)", d.readyWait, code, out, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}

func (d *Driver) Start(ctx context.Context, id int64) error {
	if err := d.c.Start(ctx, cname(id)); err != nil {
		return err
	}
	return d.waitReady(ctx, cname(id))
}

func (d *Driver) Stop(ctx context.Context, id int64) error {
	return d.c.Stop(ctx, cname(id), stopTimeout)
}

func (d *Driver) Restart(ctx context.Context, id int64) error {
	if err := d.c.Restart(ctx, cname(id), stopTimeout); err != nil {
		return err
	}
	return d.waitReady(ctx, cname(id))
}

// Rescue is simulated: the container is simply made sure to be running.
func (d *Driver) Rescue(ctx context.Context, s runtime.Spec) error {
	_, err := d.ensureRunning(ctx, s.InstanceID)
	return err
}

// ResetPassword re-applies credentials inside the container.
func (d *Driver) ResetPassword(ctx context.Context, s runtime.Spec) error {
	wasStopped, err := d.ensureRunning(ctx, s.InstanceID)
	if err != nil {
		return err
	}
	env := []string{"CL_SSH_KEYS=" + strings.Join(s.SSHKeys, "\n")}
	if s.RootPassword != "" {
		env = append(env, "CL_PASSWORD="+s.RootPassword)
	}
	code, out, err := d.c.Exec(ctx, cname(s.InstanceID), env, []string{"/usr/local/bin/cl-set"})
	if err == nil && code != 0 {
		err = fmt.Errorf("cl-set exited %d: %s", code, out)
	}
	if wasStopped {
		if serr := d.c.Stop(ctx, cname(s.InstanceID), stopTimeout); err == nil {
			err = serr
		}
	}
	return err
}

// Reinstall replaces the container (all data is lost, as with a real reinstall).
func (d *Driver) Reinstall(ctx context.Context, s runtime.Spec) error { return d.Create(ctx, s) }

func (d *Driver) Destroy(ctx context.Context, id int64) error {
	if d.firewallMode != "guest" {
		if err := d.removeHostFirewall(ctx, id); err != nil {
			log.Printf("docker runtime: removing host firewall for instance %d: %v", id, err)
		}
	}
	return d.c.Remove(ctx, cname(id))
}

// ensureRunning starts the container if needed and reports whether it was stopped.
func (d *Driver) ensureRunning(ctx context.Context, id int64) (wasStopped bool, err error) {
	info, err := d.c.Inspect(ctx, cname(id))
	if err != nil {
		return false, err
	}
	if info.State.Running {
		return false, nil
	}
	if err := d.c.Start(ctx, info.ID); err != nil {
		return true, err
	}
	return true, d.waitReady(ctx, info.ID)
}

// Connection reports how to reach the instance over SSH from the host.
func (d *Driver) Connection(ctx context.Context, id int64) (runtime.Conn, error) {
	info, err := d.c.Inspect(ctx, cname(id))
	if err != nil {
		return runtime.Conn{}, err
	}
	port, _ := strconv.Atoi(info.Config.Labels[labelPort])
	host := d.bindAddr
	if host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	ports := map[string]int{}
	for key, binds := range info.NetworkSettings.Ports {
		for _, b := range binds {
			if b.HostPort != "" {
				if p, err := strconv.Atoi(b.HostPort); err == nil {
					ports[key] = p
				}
				break
			}
		}
	}
	if len(ports) == 0 {
		ports = nil
	}
	return runtime.Conn{Host: host, Port: port, User: info.Config.Labels[labelUser], Running: info.State.Running, Ports: ports}, nil
}

// HTTPTarget returns an HTTP base URL for the instance's workload. It prefers
// the container's address on the shared edge network and falls back to a
// published host port (needed on engines where the host cannot dial container
// IPs directly).
func (d *Driver) HTTPTarget(ctx context.Context, instanceID int64, port int) (string, error) {
	info, err := d.c.Inspect(ctx, cname(instanceID))
	if err != nil {
		return "", err
	}
	for _, b := range info.NetworkSettings.Ports[fmt.Sprintf("%d/tcp", port)] {
		if b.HostPort != "" {
			return "http://127.0.0.1:" + b.HostPort, nil
		}
	}
	if n, ok := info.NetworkSettings.Networks[edgeNetwork]; ok && n.IPAddress != "" {
		return fmt.Sprintf("http://%s:%d", n.IPAddress, port), nil
	}
	return "", fmt.Errorf("instance %d has no address for port %d", instanceID, port)
}

// Reconcile removes containers, networks and snapshot images that the API no
// longer knows about.
func (d *Driver) Reconcile(ctx context.Context, k runtime.Known) error {
	list, err := d.c.ListByLabel(ctx, labelInstance)
	if err != nil {
		return err
	}
	for _, c := range list {
		id, err := strconv.ParseInt(c.Config.Labels[labelInstance], 10, 64)
		if err != nil || k.Instance(id) {
			continue
		}
		log.Printf("docker runtime: removing orphaned container for unknown instance %d", id)
		if err := d.c.Remove(ctx, c.ID); err != nil {
			return err
		}
	}
	imgs, err := d.c.ListImagesByLabel(ctx, labelSnapshot)
	if err != nil {
		return err
	}
	for _, im := range imgs {
		inst, _ := strconv.ParseInt(im.Labels[labelSnapInst], 10, 64)
		snap := im.Labels[labelSnapshot]
		if k.Snapshot(inst, snap) {
			continue
		}
		log.Printf("docker runtime: removing orphaned snapshot image %s", snapRef(inst, snap))
		d.DeleteSnapshot(ctx, inst, snap)
	}
	nets, err := d.c.ListNetworksByLabel(ctx, labelNetwork)
	if err != nil {
		return err
	}
	for _, n := range nets {
		if n.Labels[labelNetwork] == "" {
			continue // shared edge network or another driver's network
		}
		id, _ := strconv.ParseInt(n.Labels[labelNetwork], 10, 64)
		if k.Network(id) {
			continue
		}
		log.Printf("docker runtime: removing orphaned network %s", n.Name)
		if err := d.c.RemoveNetwork(ctx, n.Name); err != nil {
			log.Printf("docker runtime: could not remove network %s: %v", n.Name, err)
		}
	}
	if err := d.reconcileHostFirewalls(ctx, k); err != nil {
		log.Printf("docker runtime: host firewall reconcile: %v", err)
	}
	return nil
}

func freePort(bind string) (int, error) {
	l, err := net.Listen("tcp", net.JoinHostPort(bind, "0"))
	if err != nil {
		// bind address may only exist inside a VM; fall back to loopback for the probe
		l, err = net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return 0, err
		}
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

func netName(id int64) string { return fmt.Sprintf("contalocal-pn-%d", id) }

func snapRepo(instanceID int64) string { return fmt.Sprintf("contalocal/snapshot-%d", instanceID) }

func snapRef(instanceID int64, snapshotID string) string {
	return snapRepo(instanceID) + ":" + snapshotID
}

// Snapshot commits the container's filesystem. The workload keeps running.
func (d *Driver) Snapshot(ctx context.Context, s runtime.Spec, snapshotID string) error {
	return d.c.Commit(ctx, cname(s.InstanceID), snapRepo(s.InstanceID), snapshotID, map[string]string{
		labelSnapshot: snapshotID, labelSnapInst: strconv.FormatInt(s.InstanceID, 10),
	})
}

// Rollback replaces the container with one created from the snapshot image,
// keeping the SSH port. Files and credentials return to their snapshot state.
func (d *Driver) Rollback(ctx context.Context, s runtime.Spec, snapshotID string) error {
	port := 0
	if info, err := d.c.Inspect(ctx, cname(s.InstanceID)); err == nil {
		port, _ = strconv.Atoi(info.Config.Labels[labelPort])
	}
	if err := d.c.Remove(ctx, cname(s.InstanceID)); err != nil {
		return err
	}
	if port == 0 {
		var err error
		if port, err = freePort(d.bindAddr); err != nil {
			return err
		}
	}
	return d.run(ctx, s, snapRef(s.InstanceID, snapshotID), port)
}

// DeleteSnapshot removes the snapshot image. If a container created by a
// rollback still builds on it the engine may refuse; that is logged, not fatal.
func (d *Driver) DeleteSnapshot(ctx context.Context, instanceID int64, snapshotID string) error {
	if err := d.c.RemoveImage(ctx, snapRef(instanceID, snapshotID)); err != nil {
		log.Printf("docker runtime: could not remove snapshot image %s: %v", snapRef(instanceID, snapshotID), err)
	}
	return nil
}

// ensureEdgeNetwork creates the shared public network, or migrates an older
// one to publicSubnet. Every instance is addressed by its emulated public IPv4
// on this network, so it must cover the full 198.18.0.0/16 range.
func (d *Driver) ensureEdgeNetwork(ctx context.Context) error {
	info, ok, err := d.c.InspectNetwork(ctx, edgeNetwork)
	if err != nil {
		return err
	}
	if ok && info.Labels[labelNoIPv6] == "1" {
		d.noIPv6 = true
	}
	wantIPv6 := !d.noIPv6
	if ok && info.Subnet == publicSubnet &&
		(!wantIPv6 || (info.EnableIPv6 && sameCIDR(info.IPv6Subnet, publicIPv6Subnet))) {
		return nil
	}
	if !ok {
		return d.createEdgeNetwork(ctx)
	}
	// Older emulators let Docker choose the subnet, or ran IPv4 only. Rebuild
	// the network and reconnect the guests with their recorded addresses and
	// aliases. For containers created before those labels existed, keep the
	// old host number: the previous dynamic allocation matched the
	// public-address allocation.
	log.Printf("docker runtime: migrating %s (subnet %s, ipv6 %v) to %s with IPv6", edgeNetwork, info.Subnet, info.EnableIPv6, publicSubnet)
	type attached struct {
		name, ip, ip6 string
		aliases       []string
	}
	var saved []attached
	for _, name := range info.Containers {
		ci, err := d.c.Inspect(ctx, name)
		if err != nil {
			return err
		}
		a := attached{name: name, ip: ci.Config.Labels[labelPublicIP]}
		if v := ci.Config.Labels[labelAliases]; v != "" {
			a.aliases = strings.Split(v, ",")
		}
		if len(a.aliases) == 0 {
			// Containers from before the labels existed: rebuild the DNS names
			// from the hostname and the FQDN passed to the entrypoint.
			if ci.Config.Hostname != "" {
				a.aliases = []string{ci.Config.Hostname}
			}
			for _, e := range ci.Config.Env {
				if v, ok := strings.CutPrefix(e, "CL_FQDN="); ok && v != "" {
					a.aliases = append(a.aliases, v)
				}
			}
		}
		if n, ok := ci.NetworkSettings.Networks[edgeNetwork]; ok {
			if a.ip == "" {
				a.ip = migrateAddress(n.IPAddress)
			}
			a.ip6 = n.GlobalIPv6Address
		}
		if a.ip6 == "" {
			if iid, err := strconv.ParseInt(ci.Config.Labels[labelInstance], 10, 64); err == nil {
				a.ip6 = addressing.PublicIPv6(iid)
			}
		}
		saved = append(saved, a)
		if err := d.c.DisconnectNetwork(ctx, edgeNetwork, name); err != nil {
			return err
		}
	}
	if err := d.c.RemoveNetwork(ctx, edgeNetwork); err != nil {
		return err
	}
	if err := d.createEdgeNetwork(ctx); err != nil {
		return err
	}
	for _, a := range saved {
		ip6 := a.ip6
		if d.noIPv6 {
			ip6 = ""
		}
		if err := d.c.ConnectNetworkIPs(ctx, edgeNetwork, a.name, a.ip, ip6, a.aliases); err != nil {
			return err
		}
	}
	return nil
}

// createEdgeNetwork creates the public network, falling back to IPv4 when the
// engine cannot do IPv6 bridges (the guests still work, just without IPv6).
func (d *Driver) createEdgeNetwork(ctx context.Context) error {
	labels := map[string]string{labelEdge: "1"}
	if !d.noIPv6 {
		err := d.c.CreateNetwork(ctx, edgeNetwork, publicSubnet, labels, NetworkOptions{IPv6Subnet: publicIPv6Subnet})
		if err == nil {
			return nil
		}
		log.Printf("docker runtime: IPv6 unavailable on %s (%v); continuing with IPv4 only", edgeNetwork, err)
		d.noIPv6 = true
		labels[labelNoIPv6] = "1"
	}
	return d.c.CreateNetwork(ctx, edgeNetwork, publicSubnet, labels, NetworkOptions{})
}

// sameCIDR compares two CIDRs after canonicalisation.
func sameCIDR(a, b string) bool {
	_, na, errA := net.ParseCIDR(a)
	_, nb, errB := net.ParseCIDR(b)
	return errA == nil && errB == nil && na.String() == nb.String()
}

// migrateAddress keeps the host number of an address from the old
// Docker-assigned edge subnet and places it in the public subnet.
func migrateAddress(old string) string {
	ip := net.ParseIP(old).To4()
	if ip == nil {
		return ""
	}
	return fmt.Sprintf("198.18.0.%d", ip[3])
}

// ensureNetwork creates the docker network for a private network if missing.
// macvlan keeps it isolated from every other network (the engine does not
// isolate plain bridges from each other); an internal bridge is the fallback.
func (d *Driver) ensureNetwork(ctx context.Context, n runtime.NetworkRef) error {
	name := netName(n.ID)
	ok, err := d.c.NetworkExists(ctx, name)
	if err != nil || ok {
		return err
	}
	labels := map[string]string{labelNetwork: strconv.FormatInt(n.ID, 10)}
	err = d.c.CreateNetwork(ctx, name, n.CIDR, labels, NetworkOptions{Driver: "macvlan", Parent: d.parent, NoGateway: true})
	if err != nil {
		log.Printf("docker runtime: macvlan unavailable (%v), using internal bridge for %s", err, name)
		return d.c.CreateNetwork(ctx, name, n.CIDR, labels, NetworkOptions{Internal: true, NoGateway: true})
	}
	return nil
}

func (d *Driver) CreateNetwork(ctx context.Context, n runtime.NetworkRef) error {
	return d.ensureNetwork(ctx, n)
}

func (d *Driver) DeleteNetwork(ctx context.Context, id int64) error {
	return d.c.RemoveNetwork(ctx, netName(id))
}

// AttachNetwork connects the instance's container (running or stopped).
func (d *Driver) AttachNetwork(ctx context.Context, instanceID int64, n runtime.NetworkRef) error {
	if err := d.ensureNetwork(ctx, n); err != nil {
		return err
	}
	return d.c.ConnectNetworkIP(ctx, netName(n.ID), cname(instanceID), n.IP, nil)
}

func (d *Driver) DetachNetwork(ctx context.Context, instanceID int64, n runtime.NetworkRef) error {
	return d.c.DisconnectNetwork(ctx, netName(n.ID), cname(instanceID))
}
