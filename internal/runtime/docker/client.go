// Package docker implements the runtime driver on top of the Docker Engine
// API. It speaks plain HTTP over the engine socket, so it works with Colima,
// Podman (Docker-compatible socket), Rancher Desktop, OrbStack and Docker
// Engine alike; nothing here depends on Docker Desktop.
package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Client is a minimal Docker Engine API client (unversioned paths).
type Client struct {
	Host string // normalised, e.g. unix:///path or tcp://host:port
	http *http.Client
	base string
}

// APIError is returned for HTTP status >= 400.
type APIError struct {
	Status int
	Msg    string
}

func (e *APIError) Error() string { return fmt.Sprintf("docker API %d: %s", e.Status, e.Msg) }

// IsNotFound reports whether err is a 404 from the engine.
func IsNotFound(err error) bool {
	e, ok := err.(*APIError)
	return ok && e.Status == http.StatusNotFound
}

// NewClient connects lazily to host (unix:// or tcp://, http:// accepted).
func NewClient(host string) (*Client, error) {
	u, err := url.Parse(host)
	if err != nil {
		return nil, fmt.Errorf("invalid docker host %q: %w", host, err)
	}
	c := &Client{Host: host, base: "http://docker"}
	tr := &http.Transport{}
	switch u.Scheme {
	case "unix":
		path := u.Path
		tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", path)
		}
	case "tcp", "http":
		c.base = "http://" + u.Host
		c.Host = "tcp://" + u.Host
	default:
		return nil, fmt.Errorf("unsupported docker host scheme %q (use unix:// or tcp://)", u.Scheme)
	}
	c.http = &http.Client{Transport: tr}
	return c, nil
}

func (c *Client) do(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var rdr io.Reader
	ctype := ""
	switch b := body.(type) {
	case nil:
	case io.Reader:
		rdr, ctype = b, "application/x-tar"
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			return nil, err
		}
		rdr, ctype = bytes.NewReader(raw), "application/json"
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rdr)
	if err != nil {
		return nil, err
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		var m struct {
			Message string `json:"message"`
		}
		msg := strings.TrimSpace(string(raw))
		if json.Unmarshal(raw, &m) == nil && m.Message != "" {
			msg = m.Message
		}
		return nil, &APIError{Status: resp.StatusCode, Msg: msg}
	}
	return resp, nil
}

// call performs a request and decodes a JSON response into out (if non-nil).
func (c *Client) call(ctx context.Context, method, path string, body, out any) error {
	resp, err := c.do(ctx, method, path, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// Ping checks that the engine answers on its socket.
func (c *Client) Ping(ctx context.Context) error {
	resp, err := c.do(ctx, http.MethodGet, "/_ping", nil)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// EngineInfo is the engine's total capacity.
type EngineInfo struct {
	NCPU     int   `json:"NCPU"`
	MemTotal int64 `json:"MemTotal"`
}

func (c *Client) Info(ctx context.Context) (EngineInfo, error) {
	var i EngineInfo
	err := c.call(ctx, http.MethodGet, "/info", nil, &i)
	return i, err
}

// ImageExists reports whether a local image with this reference exists.
func (c *Client) ImageExists(ctx context.Context, ref string) (bool, error) {
	err := c.call(ctx, http.MethodGet, "/images/"+url.PathEscape(ref)+"/json", nil, nil)
	if IsNotFound(err) {
		return false, nil
	}
	return err == nil, err
}

// Build sends a tar build context and waits for the build to finish.
func (c *Client) Build(ctx context.Context, tag string, tarCtx io.Reader) error {
	q := url.Values{"t": {tag}, "rm": {"1"}, "forcerm": {"1"}}
	resp, err := c.do(ctx, http.MethodPost, "/build?"+q.Encode(), tarCtx)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	dec := json.NewDecoder(resp.Body)
	for {
		var m struct {
			Error string `json:"error"`
		}
		if err := dec.Decode(&m); err == io.EOF {
			return nil
		} else if err != nil {
			return err
		}
		if m.Error != "" {
			return fmt.Errorf("image build failed: %s", strings.TrimSpace(m.Error))
		}
	}
}

// CreateContainer returns the new container id.
func (c *Client) CreateContainer(ctx context.Context, name string, cfg map[string]any) (string, error) {
	var out struct {
		ID string `json:"Id"`
	}
	err := c.call(ctx, http.MethodPost, "/containers/create?name="+url.QueryEscape(name), cfg, &out)
	return out.ID, err
}

func (c *Client) Start(ctx context.Context, id string) error {
	return c.call(ctx, http.MethodPost, "/containers/"+id+"/start", nil, nil)
}

// CopyToContainer extracts a tar archive into path inside the container. It is
// used to place the NoCloud seed before the container starts.
func (c *Client) CopyToContainer(ctx context.Context, id, path string, tar io.Reader) error {
	resp, err := c.do(ctx, http.MethodPut, "/containers/"+id+"/archive?path="+url.QueryEscape(path), tar)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}

func (c *Client) Stop(ctx context.Context, id string, timeoutSec int) error {
	return c.call(ctx, http.MethodPost, fmt.Sprintf("/containers/%s/stop?t=%d", id, timeoutSec), nil, nil)
}

func (c *Client) Restart(ctx context.Context, id string, timeoutSec int) error {
	return c.call(ctx, http.MethodPost, fmt.Sprintf("/containers/%s/restart?t=%d", id, timeoutSec), nil, nil)
}

// Remove force-removes a container and its anonymous volumes; missing is fine.
func (c *Client) Remove(ctx context.Context, id string) error {
	err := c.call(ctx, http.MethodDelete, "/containers/"+id+"?force=1&v=1", nil, nil)
	if IsNotFound(err) {
		return nil
	}
	return err
}

// ContainerInfo is the subset of inspect output the driver needs.
type ContainerInfo struct {
	ID     string
	State  struct{ Running bool }
	Config struct {
		Hostname string
		Env      []string
		Labels   map[string]string
	}
	NetworkSettings struct {
		Ports map[string][]struct {
			HostIP   string `json:"HostIp"`
			HostPort string `json:"HostPort"`
		} `json:"Ports"`
		Networks map[string]struct {
			IPAddress         string `json:"IPAddress"`
			GlobalIPv6Address string `json:"GlobalIPv6Address"`
		} `json:"Networks"`
	} `json:"NetworkSettings"`
}

func (c *Client) Inspect(ctx context.Context, id string) (ContainerInfo, error) {
	var raw struct {
		ID    string `json:"Id"`
		State struct {
			Running bool `json:"Running"`
		} `json:"State"`
		Config struct {
			Hostname string            `json:"Hostname"`
			Env      []string          `json:"Env"`
			Labels   map[string]string `json:"Labels"`
		} `json:"Config"`
		NetworkSettings struct {
			Ports map[string][]struct {
				HostIP   string `json:"HostIp"`
				HostPort string `json:"HostPort"`
			} `json:"Ports"`
			Networks map[string]struct {
				IPAddress         string `json:"IPAddress"`
				GlobalIPv6Address string `json:"GlobalIPv6Address"`
			} `json:"Networks"`
		} `json:"NetworkSettings"`
	}
	if err := c.call(ctx, http.MethodGet, "/containers/"+id+"/json", nil, &raw); err != nil {
		return ContainerInfo{}, err
	}
	var ci ContainerInfo
	ci.ID, ci.State.Running = raw.ID, raw.State.Running
	ci.Config.Labels, ci.Config.Hostname, ci.Config.Env = raw.Config.Labels, raw.Config.Hostname, raw.Config.Env
	ci.NetworkSettings.Ports = raw.NetworkSettings.Ports
	ci.NetworkSettings.Networks = raw.NetworkSettings.Networks
	return ci, nil
}

// ListByLabel lists all containers (running or not) carrying the label key.
func (c *Client) ListByLabel(ctx context.Context, label string) ([]ContainerInfo, error) {
	f, _ := json.Marshal(map[string][]string{"label": {label}})
	var raw []struct {
		ID     string            `json:"Id"`
		Labels map[string]string `json:"Labels"`
	}
	if err := c.call(ctx, http.MethodGet, "/containers/json?all=1&filters="+url.QueryEscape(string(f)), nil, &raw); err != nil {
		return nil, err
	}
	out := make([]ContainerInfo, 0, len(raw))
	for _, r := range raw {
		var ci ContainerInfo
		ci.ID, ci.Config.Labels = r.ID, r.Labels
		out = append(out, ci)
	}
	return out, nil
}

// Exec runs cmd in a running container and returns exit code and combined output.
func (c *Client) Exec(ctx context.Context, id string, env, cmd []string) (int, string, error) {
	var created struct {
		ID string `json:"Id"`
	}
	err := c.call(ctx, http.MethodPost, "/containers/"+id+"/exec",
		map[string]any{"AttachStdout": true, "AttachStderr": true, "Env": env, "Cmd": cmd}, &created)
	if err != nil {
		return -1, "", err
	}
	resp, err := c.do(ctx, http.MethodPost, "/exec/"+created.ID+"/start", map[string]any{"Detach": false, "Tty": false})
	if err != nil {
		return -1, "", err
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	var info struct {
		ExitCode int `json:"ExitCode"`
	}
	if err := c.call(ctx, http.MethodGet, "/exec/"+created.ID+"/json", nil, &info); err != nil {
		return -1, "", err
	}
	return info.ExitCode, demux(raw), nil
}

// demux strips Docker's 8-byte stream frame headers (stdout/stderr multiplexing).
func demux(b []byte) string {
	var out bytes.Buffer
	for len(b) >= 8 && b[0] <= 2 && b[1] == 0 && b[2] == 0 && b[3] == 0 {
		n := int(b[4])<<24 | int(b[5])<<16 | int(b[6])<<8 | int(b[7])
		b = b[8:]
		if n > len(b) {
			n = len(b)
		}
		out.Write(b[:n])
		b = b[n:]
	}
	out.Write(b)
	return strings.TrimSpace(out.String())
}

// Commit snapshots a container's filesystem into repo:tag, labelled for cleanup.
func (c *Client) Commit(ctx context.Context, container, repo, tag string, labels map[string]string) error {
	q := url.Values{"container": {container}, "repo": {repo}, "tag": {tag}}
	for k, v := range labels {
		q.Add("changes", fmt.Sprintf("LABEL %s=%q", k, v))
	}
	return c.call(ctx, http.MethodPost, "/commit?"+q.Encode(), nil, nil)
}

// RemoveImage removes an image reference; a missing image is fine.
func (c *Client) RemoveImage(ctx context.Context, ref string) error {
	err := c.call(ctx, http.MethodDelete, "/images/"+url.PathEscape(ref)+"?force=1", nil, nil)
	if IsNotFound(err) {
		return nil
	}
	return err
}

// ImageRef is a tagged image carrying labels.
type ImageRef struct {
	Tags   []string
	Labels map[string]string
}

// ListImagesByLabel lists images that carry the label key.
func (c *Client) ListImagesByLabel(ctx context.Context, label string) ([]ImageRef, error) {
	f, _ := json.Marshal(map[string][]string{"label": {label}})
	var raw []struct {
		RepoTags []string          `json:"RepoTags"`
		Labels   map[string]string `json:"Labels"`
	}
	if err := c.call(ctx, http.MethodGet, "/images/json?filters="+url.QueryEscape(string(f)), nil, &raw); err != nil {
		return nil, err
	}
	out := make([]ImageRef, 0, len(raw))
	for _, r := range raw {
		out = append(out, ImageRef{Tags: r.RepoTags, Labels: r.Labels})
	}
	return out, nil
}

// NetworkExists reports whether a docker network with this name exists.
func (c *Client) NetworkExists(ctx context.Context, name string) (bool, error) {
	err := c.call(ctx, http.MethodGet, "/networks/"+url.PathEscape(name), nil, nil)
	if IsNotFound(err) {
		return false, nil
	}
	return err == nil, err
}

// NetworkOptions configures network creation.
type NetworkOptions struct {
	Internal   bool   // no gateway to other networks
	Driver     string // "bridge" (default) or "macvlan"
	Parent     string // macvlan parent interface
	IPv6Subnet string // enables IPv6 and adds this subnet when set
	NoGateway  bool   // leave the subnet gateway unset (pure L2 private network)
}

func (c *Client) CreateNetwork(ctx context.Context, name, subnet string, labels map[string]string, o NetworkOptions) error {
	driver := o.Driver
	if driver == "" {
		driver = "bridge"
	}
	body := map[string]any{"Name": name, "Driver": driver, "CheckDuplicate": true, "Labels": labels}
	if o.Internal {
		// Private networks have no gateway to the outside: members can only
		// reach each other, like a ContaLocal private network.
		body["Internal"] = true
	}
	if o.Parent != "" {
		body["Options"] = map[string]string{"parent": o.Parent}
	}
	var ipam []map[string]string
	if subnet != "" {
		cfg := map[string]string{"Subnet": subnet}
		if gw := firstHost(subnet); gw != "" && !o.NoGateway {
			cfg["Gateway"] = gw
		}
		ipam = append(ipam, cfg)
	}
	if o.IPv6Subnet != "" {
		// Docker assigns the first address of the subnet as the IPv6 gateway.
		ipam = append(ipam, map[string]string{"Subnet": o.IPv6Subnet})
		body["EnableIPv6"] = true
	}
	if len(ipam) > 0 {
		body["IPAM"] = map[string]any{"Driver": "default", "Config": ipam}
	}
	return c.call(ctx, http.MethodPost, "/networks/create", body, nil)
}

// firstHost returns the first usable address of an IPv4 CIDR (the conventional
// bridge gateway), or "" when the CIDR cannot be parsed.
func firstHost(subnet string) string {
	_, n, err := net.ParseCIDR(subnet)
	if err != nil || n.IP.To4() == nil {
		return ""
	}
	ip := n.IP.To4()
	return net.IPv4(ip[0], ip[1], ip[2], ip[3]+1).String()
}

// RemoveNetwork removes a network; a missing one is fine.
func (c *Client) RemoveNetwork(ctx context.Context, name string) error {
	err := c.call(ctx, http.MethodDelete, "/networks/"+url.PathEscape(name), nil, nil)
	if IsNotFound(err) {
		return nil
	}
	return err
}

// ConnectNetwork attaches a container; already being attached is fine.
func (c *Client) ConnectNetwork(ctx context.Context, network, container string) error {
	return c.ConnectNetworkAliases(ctx, network, container, nil)
}

// ConnectNetworkAliases attaches a container with DNS aliases on the network.
func (c *Client) ConnectNetworkAliases(ctx context.Context, network, container string, aliases []string) error {
	return c.ConnectNetworkIP(ctx, network, container, "", aliases)
}

// ConnectNetworkIP attaches a container with an optional static IPv4 address
// and DNS aliases on the network. The address must belong to the network's
// subnet; the engine rejects duplicates.
func (c *Client) ConnectNetworkIP(ctx context.Context, network, container, ip string, aliases []string) error {
	return c.ConnectNetworkIPs(ctx, network, container, ip, "", aliases)
}

// ConnectNetworkIPs attaches a container to a network with static addresses.
// Empty addresses are left to the engine.
func (c *Client) ConnectNetworkIPs(ctx context.Context, network, container, ipv4, ipv6 string, aliases []string) error {
	body := map[string]any{"Container": container}
	ep := map[string]any{}
	if len(aliases) > 0 {
		ep["Aliases"] = aliases
	}
	ipam := map[string]string{}
	if ipv4 != "" {
		ipam["IPv4Address"] = ipv4
	}
	if ipv6 != "" {
		ipam["IPv6Address"] = ipv6
	}
	if len(ipam) > 0 {
		ep["IPAMConfig"] = ipam
	}
	if len(ep) > 0 {
		body["EndpointConfig"] = ep
	}
	err := c.call(ctx, http.MethodPost, "/networks/"+url.PathEscape(network)+"/connect", body, nil)
	if e, ok := err.(*APIError); ok && strings.Contains(e.Msg, "already exists") {
		return nil
	}
	return err
}

// NetworkInfo is a network's address plan and the containers attached to it.
type NetworkInfo struct {
	Subnet     string
	Gateway    string
	IPv6Subnet string
	EnableIPv6 bool
	Labels     map[string]string
	Containers []string // container names
}

// InspectNetwork returns the network's first IPv4 subnet and its attached
// containers. The bool is false when the network does not exist.
func (c *Client) InspectNetwork(ctx context.Context, name string) (NetworkInfo, bool, error) {
	var raw struct {
		EnableIPv6 bool              `json:"EnableIPv6"`
		Labels     map[string]string `json:"Labels"`
		IPAM       struct {
			Config []struct {
				Subnet  string `json:"Subnet"`
				Gateway string `json:"Gateway"`
			} `json:"Config"`
		} `json:"IPAM"`
		Containers map[string]struct {
			Name string `json:"Name"`
		} `json:"Containers"`
	}
	err := c.call(ctx, http.MethodGet, "/networks/"+url.PathEscape(name), nil, &raw)
	if IsNotFound(err) {
		return NetworkInfo{}, false, nil
	}
	if err != nil {
		return NetworkInfo{}, false, err
	}
	info := NetworkInfo{EnableIPv6: raw.EnableIPv6, Labels: raw.Labels}
	for _, cfg := range raw.IPAM.Config {
		switch {
		case cfg.Subnet == "":
		case strings.Contains(cfg.Subnet, ":"):
			info.IPv6Subnet = cfg.Subnet
		default:
			info.Subnet, info.Gateway = cfg.Subnet, cfg.Gateway
		}
	}
	for _, ctr := range raw.Containers {
		info.Containers = append(info.Containers, ctr.Name)
	}
	return info, true, nil
}

// DisconnectNetwork detaches a container; not being attached is fine.
func (c *Client) DisconnectNetwork(ctx context.Context, network, container string) error {
	err := c.call(ctx, http.MethodPost, "/networks/"+url.PathEscape(network)+"/disconnect", map[string]any{"Container": container, "Force": true}, nil)
	if e, ok := err.(*APIError); ok && (e.Status == http.StatusNotFound || strings.Contains(e.Msg, "not connected")) {
		return nil
	}
	return err
}

// ListNetworksByLabel lists networks carrying the label key.
func (c *Client) ListNetworksByLabel(ctx context.Context, label string) ([]struct {
	Name   string
	Labels map[string]string
}, error) {
	f, _ := json.Marshal(map[string][]string{"label": {label}})
	var raw []struct {
		Name   string            `json:"Name"`
		Labels map[string]string `json:"Labels"`
	}
	err := c.call(ctx, http.MethodGet, "/networks?filters="+url.QueryEscape(string(f)), nil, &raw)
	out := make([]struct {
		Name   string
		Labels map[string]string
	}, len(raw))
	for i, r := range raw {
		out[i].Name, out[i].Labels = r.Name, r.Labels
	}
	return out, err
}
