// Package runtime defines how instance lifecycle operations are carried out.
//
// The noop driver only changes API state. A docker driver (later phase) will
// back instances with real containers behind the same interface.
package runtime

import "context"

// NetworkRef identifies a private network to the driver.
type NetworkRef struct {
	ID   int64
	CIDR string
	// IP is the member's address inside CIDR. Empty lets the engine pick one.
	IP string
}

// Spec describes an instance to the driver.
type Spec struct {
	InstanceID   int64
	Name         string
	ImageID      string
	ImageName    string
	DockerImage  string
	CPUCores     int
	RAMMb        int
	DiskMb       int
	SSHKeys      []string // resolved public keys
	RootPassword string   // resolved password
	UserData     string
	DefaultUser  string
	Region       string
	DataCenter   string
	ProductID    string
	ProductName  string
	// FQDN is vmd<id>.<instance domain>, used for cloud-init's fqdn and
	// metadata. The short hostname remains Name, matching the real provider.
	FQDN string
	// PublicIP is the instance's emulated public IPv4 address. It is assigned
	// to the guest on the shared public network, so instances really talk to
	// each other via their public addresses. Empty means a dynamic address.
	PublicIP string
	// PublicIPv6 is the instance's emulated public IPv6 address, assigned to
	// the guest on the same network. Empty leaves IPv6 to the engine.
	PublicIPv6 string
	// Firewall lists the effective inbound rules of the firewalls assigned to
	// the instance. The driver applies them to the guest at boot and whenever
	// they change (see FirewallApplier).
	Firewall []FirewallRule
	// GuestRuntime is "container" (default) or "systemd". The latter runs a
	// privileged systemd guest from an apt-based image, like Floci's systemd
	// AMIs, so systemd/cloud-init/Docker workloads are possible.
	GuestRuntime string
	// PublishPorts are container TCP ports published on the host (for example
	// 80 and 443) so HTTP or other workloads are reachable like a VPS.
	PublishPorts []PortMapping
	// APIURL is the emulator endpoint reachable from inside the instance, e.g.
	// http://host.docker.internal:4580.
	APIURL string
	// S3URL, S3AccessKey and S3SecretKey describe the local S3 gateway as seen
	// from inside the instance.
	S3URL       string
	S3AccessKey string
	S3SecretKey string
	// S3CACert is the PEM used to verify the local HTTPS S3 gateway. Empty
	// means the guest is not given a CA bundle.
	S3CACert string
	// ResourceLimits applies CPUCores/RAMMb as Docker limits. When false, the
	// guest uses the engine's resources without a reservation.
	ResourceLimits bool
	// PrivateNetworks the instance belongs to; (re)attached whenever the
	// workload is recreated (create, reinstall, rollback).
	PrivateNetworks []NetworkRef
}

// Driver performs lifecycle operations. All methods must be idempotent-safe:
// the state machine may retry after a restart in later versions.
type Driver interface {
	Name() string
	Create(ctx context.Context, s Spec) error
	Start(ctx context.Context, id int64) error
	Stop(ctx context.Context, id int64) error
	Restart(ctx context.Context, id int64) error
	Rescue(ctx context.Context, s Spec) error
	ResetPassword(ctx context.Context, s Spec) error
	Reinstall(ctx context.Context, s Spec) error
	Destroy(ctx context.Context, id int64) error

	// Snapshot captures the instance's current state under snapshotID.
	Snapshot(ctx context.Context, s Spec, snapshotID string) error
	// Rollback recreates the workload from a snapshot.
	Rollback(ctx context.Context, s Spec, snapshotID string) error
	DeleteSnapshot(ctx context.Context, instanceID int64, snapshotID string) error

	CreateNetwork(ctx context.Context, n NetworkRef) error
	DeleteNetwork(ctx context.Context, id int64) error
	AttachNetwork(ctx context.Context, instanceID int64, n NetworkRef) error
	DetachNetwork(ctx context.Context, instanceID int64, n NetworkRef) error
}

// PortMapping publishes a container TCP port on a host port. Host 0 lets the
// engine choose a free port.
type PortMapping struct {
	Container int
	Host      int
}

// FirewallRule is one active inbound rule of an assigned firewall. An empty
// Protocol matches any protocol; DestPorts entries are single ports ("80") or
// ranges ("1000-2000"); sources are CIDRs or "AnyIPv4"/"AnyIPv6".
type FirewallRule struct {
	Protocol  string
	DestPorts []string
	SrcIPv4   []string
	SrcIPv6   []string
	Action    string // "accept" or "drop"
}

// FirewallApplier is implemented by drivers that can enforce firewall rules
// on an instance. Metadata-only drivers don't implement it.
type FirewallApplier interface {
	// ApplyFirewall replaces the instance's rules. An empty slice removes the
	// firewall. The rules must also survive a stop/start or reboot.
	ApplyFirewall(ctx context.Context, instanceID int64, rules []FirewallRule) error
}

// Conn tells a user how to reach an instance from the host.
type Conn struct {
	Host    string `json:"host"`
	Port    int    `json:"port"`
	User    string `json:"user"`
	Running bool   `json:"running"`
	// Ports maps "80/tcp" to the published host port.
	Ports map[string]int `json:"ports,omitempty"`
}

// Connector is implemented by drivers that expose real network access.
type Connector interface {
	Connection(ctx context.Context, id int64) (Conn, error)
}

// Known tells a driver which resources the API still knows about.
type Known struct {
	Instance func(id int64) bool
	Network  func(id int64) bool
	Snapshot func(instanceID int64, snapshotID string) bool
}

// Reconciler is implemented by drivers that own external resources which can
// be orphaned (containers, networks, snapshot images).
type Reconciler interface {
	Reconcile(ctx context.Context, k Known) error
}

// Noop is the metadata-only driver.
type Noop struct{}

func (Noop) Name() string                              { return "noop" }
func (Noop) Create(context.Context, Spec) error        { return nil }
func (Noop) Start(context.Context, int64) error        { return nil }
func (Noop) Stop(context.Context, int64) error         { return nil }
func (Noop) Restart(context.Context, int64) error      { return nil }
func (Noop) Rescue(context.Context, Spec) error        { return nil }
func (Noop) ResetPassword(context.Context, Spec) error { return nil }
func (Noop) Reinstall(context.Context, Spec) error     { return nil }
func (Noop) Destroy(context.Context, int64) error      { return nil }

func (Noop) Snapshot(context.Context, Spec, string) error           { return nil }
func (Noop) Rollback(context.Context, Spec, string) error           { return nil }
func (Noop) DeleteSnapshot(context.Context, int64, string) error    { return nil }
func (Noop) CreateNetwork(context.Context, NetworkRef) error        { return nil }
func (Noop) DeleteNetwork(context.Context, int64) error             { return nil }
func (Noop) AttachNetwork(context.Context, int64, NetworkRef) error { return nil }
func (Noop) DetachNetwork(context.Context, int64, NetworkRef) error { return nil }
