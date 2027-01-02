// Package docker is a small Docker Engine API client covering only what
// Honeycomb needs. It talks plain HTTP so it works the same through the
// Docker socket or a socket proxy (DOCKER_HOST=tcp://socket-proxy:2375).
package docker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const apiVersion = "v1.44"

// Labels Honeycomb puts on everything it creates. It never touches a
// container without ManagedLabel.
const (
	ManagedLabel = "net.hive.honeycomb.managed"
	ServiceLabel = "net.hive.honeycomb.service"
	SpecLabel    = "net.hive.honeycomb.spec"
)

// NoNetwork is the Network of a container that has none.
const NoNetwork = "none"

// ErrNotFound is returned when a container or network doesn't exist.
var ErrNotFound = errors.New("not found")

type Client struct {
	http *http.Client
	base string
}

// New connects using DOCKER_HOST, falling back to the local socket.
func New() (*Client, error) {
	host := os.Getenv("DOCKER_HOST")
	if host == "" {
		host = "unix:///var/run/docker.sock"
	}
	u, err := url.Parse(host)
	if err != nil {
		return nil, fmt.Errorf("DOCKER_HOST %q: %w", host, err)
	}
	switch u.Scheme {
	case "unix":
		path := u.Path
		tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", path)
		}}
		return &Client{http: &http.Client{Transport: tr}, base: "http://docker/" + apiVersion}, nil
	case "tcp", "http":
		return &Client{http: &http.Client{}, base: "http://" + u.Host + "/" + apiVersion}, nil
	default:
		return nil, fmt.Errorf("DOCKER_HOST scheme %q is not supported (use unix:// or tcp://)", u.Scheme)
	}
}

func (c *Client) do(ctx context.Context, method, path string, query url.Values, body any) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	u := c.base + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("docker %s %s: %w", method, path, err)
	}
	if resp.StatusCode == http.StatusNotFound {
		resp.Body.Close()
		return nil, ErrNotFound
	}
	if resp.StatusCode >= 400 {
		defer resp.Body.Close()
		var e struct{ Message string }
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if json.Unmarshal(data, &e) != nil || e.Message == "" {
			e.Message = strings.TrimSpace(string(data))
		}
		return nil, fmt.Errorf("docker %s %s: %s (HTTP %d)", method, path, e.Message, resp.StatusCode)
	}
	return resp, nil
}

func (c *Client) json(ctx context.Context, method, path string, query url.Values, body, out any) error {
	resp, err := c.do(ctx, method, path, query, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		_, err = io.Copy(io.Discard, resp.Body)
		return err
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// Ping checks the daemon is reachable.
func (c *Client) Ping(ctx context.Context) error {
	return c.json(ctx, http.MethodGet, "/_ping", nil, nil, nil)
}

// ImageExists reports whether the image is already present locally.
func (c *Client) ImageExists(ctx context.Context, ref string) (bool, error) {
	err := c.json(ctx, http.MethodGet, "/images/"+url.PathEscape(ref)+"/json", nil, nil, nil)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// Pull downloads an image, reporting progress lines to progress (may be nil).
func (c *Client) Pull(ctx context.Context, ref string, progress func(string)) error {
	name, tag := ref, "latest"
	if n, digest, ok := strings.Cut(ref, "@"); ok {
		name, tag = n, digest
	} else if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		name, tag = ref[:i], ref[i+1:]
	}
	resp, err := c.do(ctx, http.MethodPost, "/images/create", url.Values{"fromImage": {name}, "tag": {tag}}, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	dec := json.NewDecoder(resp.Body)
	last := ""
	for {
		var m struct {
			Status, ID, Error string
		}
		if err := dec.Decode(&m); err == io.EOF {
			return nil
		} else if err != nil {
			return err
		}
		if m.Error != "" {
			return fmt.Errorf("pulling %s: %s", ref, m.Error)
		}
		// Only report layer-level milestones, not every progress tick.
		if progress != nil && m.Status != last && !strings.HasPrefix(m.Status, "Downloading") && !strings.HasPrefix(m.Status, "Extracting") {
			last = m.Status
			progress(strings.TrimSpace(m.Status + " " + m.ID))
		}
	}
}

// ContainerSpec is the subset of container options Honeycomb uses.
type ContainerSpec struct {
	Name        string
	Image       string
	Env         []string
	Cmd         []string
	Entrypoint  []string
	User        string
	Labels      map[string]string
	Binds       []string    // host:container[:ro]
	Ports       map[int]int // host:container, TCP
	UDPPorts    map[int]int `json:",omitempty"` // host:container, UDP; omitempty keeps older spec hashes
	Network     string
	Aliases     []string
	Healthcheck *Healthcheck
	ExtraHosts  []string `json:",omitempty"` // host:ip entries for /etc/hosts
	Restart     string   // unless-stopped by default
	AutoRemove  bool
	Devices     []string `json:",omitempty"` // the host's, such as /dev/kvm, under the same name
	Talks       bool     `json:",omitempty"` // it's used with Converse, and Docker keeps nothing of what it says
	Limits      *Limits  `json:",omitempty"` // nil for services Honeycomb trusts with Docker's defaults
}

// Limits holds a container back further than Docker does by itself. Any of
// them means no extra rights: every capability but those in CapAdd is dropped,
// and nothing in it can gain new ones.
type Limits struct {
	CapAdd   []string          `json:",omitempty"`
	ReadOnly bool              `json:",omitempty"` // the image's files can't change
	Tmpfs    map[string]string `json:",omitempty"` // folders in memory, with their mount options
	Memory   int64             `json:",omitempty"` // bytes, folders in memory included
	CPUs     float64           `json:",omitempty"`
	Pids     int64             `json:",omitempty"`
	LogMB    int               `json:",omitempty"` // how much output Docker keeps
	Runtime  string            `json:",omitempty"` // such as runsc (gVisor); empty is Docker's own
	Seccomp  string            `json:",omitempty"` // which system calls it may make, as JSON; empty is Docker's own list
}

type Healthcheck struct {
	Test        []string `json:"Test"`
	Interval    int64    `json:"Interval"`
	Timeout     int64    `json:"Timeout"`
	Retries     int      `json:"Retries"`
	StartPeriod int64    `json:"StartPeriod"`
}

// Create makes a container and returns its ID.
func (c *Client) Create(ctx context.Context, spec ContainerSpec) (string, error) {
	exposed := map[string]struct{}{}
	bindings := map[string][]map[string]string{}
	for host, ctr := range spec.Ports {
		k := fmt.Sprintf("%d/tcp", ctr)
		exposed[k] = struct{}{}
		bindings[k] = append(bindings[k], map[string]string{"HostPort": fmt.Sprint(host)})
	}
	for host, ctr := range spec.UDPPorts {
		k := fmt.Sprintf("%d/udp", ctr)
		exposed[k] = struct{}{}
		bindings[k] = append(bindings[k], map[string]string{"HostPort": fmt.Sprint(host)})
	}
	restart := spec.Restart
	if restart == "" && !spec.AutoRemove {
		restart = "unless-stopped"
	}
	hostConfig := map[string]any{
		"Binds":        spec.Binds,
		"PortBindings": bindings,
		"AutoRemove":   spec.AutoRemove,
		"NetworkMode":  spec.Network,
	}
	if len(spec.ExtraHosts) > 0 {
		hostConfig["ExtraHosts"] = spec.ExtraHosts
	}
	if len(spec.Devices) > 0 {
		devices := []map[string]string{}
		for _, d := range spec.Devices {
			devices = append(devices, map[string]string{"PathOnHost": d, "PathInContainer": d, "CgroupPermissions": "rw"})
		}
		hostConfig["Devices"] = devices
	}
	if l := spec.Limits; l != nil {
		hostConfig["CapDrop"] = []string{"ALL"}
		security := []string{"no-new-privileges"}
		if l.Seccomp != "" {
			security = append(security, "seccomp="+l.Seccomp)
		}
		hostConfig["SecurityOpt"] = security
		if len(l.CapAdd) > 0 {
			hostConfig["CapAdd"] = l.CapAdd
		}
		hostConfig["ReadonlyRootfs"] = l.ReadOnly
		hostConfig["Tmpfs"] = l.Tmpfs
		if l.Memory > 0 {
			hostConfig["Memory"], hostConfig["MemorySwap"] = l.Memory, l.Memory // no swap on top
		}
		if l.CPUs > 0 {
			// Unlike NanoCpus, this may be more than the machine has.
			hostConfig["CpuPeriod"], hostConfig["CpuQuota"] = 100_000, int64(l.CPUs*100_000)
		}
		if l.Pids > 0 {
			hostConfig["PidsLimit"] = l.Pids
		}
		if l.LogMB > 0 {
			hostConfig["LogConfig"] = map[string]any{"Type": "json-file", "Config": map[string]string{"max-size": fmt.Sprintf("%dm", l.LogMB), "max-file": "1"}}
		}
		if l.Runtime != "" {
			hostConfig["Runtime"] = l.Runtime
		}
	}
	if spec.Talks {
		hostConfig["LogConfig"] = map[string]any{"Type": "none"}
	}
	if restart != "" {
		hostConfig["RestartPolicy"] = map[string]any{"Name": restart}
	}
	body := map[string]any{
		"Image":        spec.Image,
		"Env":          spec.Env,
		"Labels":       spec.Labels,
		"ExposedPorts": exposed,
		"HostConfig":   hostConfig,
	}
	if spec.Talks {
		body["OpenStdin"], body["StdinOnce"], body["AttachStdin"], body["AttachStdout"] = true, true, true, true
	}
	if spec.Cmd != nil {
		body["Cmd"] = spec.Cmd
	}
	if spec.Entrypoint != nil {
		body["Entrypoint"] = spec.Entrypoint
	}
	if spec.User != "" {
		body["User"] = spec.User
	}
	if spec.Healthcheck != nil {
		body["Healthcheck"] = spec.Healthcheck
	}
	if spec.Network != "" && spec.Network != NoNetwork {
		body["NetworkingConfig"] = map[string]any{"EndpointsConfig": map[string]any{
			spec.Network: map[string]any{"Aliases": spec.Aliases},
		}}
	}
	var out struct{ Id string }
	q := url.Values{}
	if spec.Name != "" {
		q.Set("name", spec.Name)
	}
	if err := c.json(ctx, http.MethodPost, "/containers/create", q, body, &out); err != nil {
		return "", err
	}
	return out.Id, nil
}

func (c *Client) Start(ctx context.Context, id string) error {
	return c.json(ctx, http.MethodPost, "/containers/"+id+"/start", nil, nil, nil)
}

func (c *Client) Stop(ctx context.Context, id string, timeout time.Duration) error {
	return c.json(ctx, http.MethodPost, "/containers/"+id+"/stop", url.Values{"t": {fmt.Sprint(int(timeout.Seconds()))}}, nil, nil)
}

func (c *Client) Restart(ctx context.Context, id string) error {
	return c.json(ctx, http.MethodPost, "/containers/"+id+"/restart", url.Values{"t": {"30"}}, nil, nil)
}

func (c *Client) Remove(ctx context.Context, id string) error {
	err := c.json(ctx, http.MethodDelete, "/containers/"+id, url.Values{"force": {"true"}}, nil, nil)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

// Wait blocks until the container exits and returns its exit code.
func (c *Client) Wait(ctx context.Context, id string) (int, error) {
	var out struct{ StatusCode int }
	err := c.json(ctx, http.MethodPost, "/containers/"+id+"/wait", nil, nil, &out)
	return out.StatusCode, err
}

// ContainerInfo is the part of `docker inspect` Honeycomb reads.
type ContainerInfo struct {
	ID      string `json:"Id"`
	Name    string
	Created string
	Config  struct {
		Image  string
		Env    []string
		Labels map[string]string
	}
	// Mounts and networks are read when importing an existing server.
	Mounts []struct {
		Type        string
		Source      string
		Destination string
	}
	NetworkSettings struct {
		Networks map[string]struct{ IPAddress string }
	}
	// RestartCount is how often Docker started it again after it ended by
	// itself.
	RestartCount int
	State        struct {
		Status     string
		Running    bool
		ExitCode   int
		OOMKilled  bool
		StartedAt  string
		Restarting bool
		Health     *struct {
			Status string
		}
	}
}

// HealthStatus is healthy, unhealthy, starting, or "" when the image has no
// health check.
func (i *ContainerInfo) HealthStatus() string {
	if i.State.Health == nil {
		return ""
	}
	return i.State.Health.Status
}

func (c *Client) Inspect(ctx context.Context, id string) (*ContainerInfo, error) {
	var out ContainerInfo
	if err := c.json(ctx, http.MethodGet, "/containers/"+id+"/json", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ContainerSummary is one entry of `docker ps -a`.
type ContainerSummary struct {
	ID     string            `json:"id"`
	Name   string            `json:"name"`
	Image  string            `json:"image"`
	State  string            `json:"state"`
	Labels map[string]string `json:"-"`
}

// List returns every container, running or not.
func (c *Client) List(ctx context.Context) ([]ContainerSummary, error) {
	var raw []struct {
		Id     string
		Names  []string
		Image  string
		State  string
		Labels map[string]string
	}
	if err := c.json(ctx, http.MethodGet, "/containers/json", url.Values{"all": {"1"}}, nil, &raw); err != nil {
		return nil, err
	}
	out := make([]ContainerSummary, 0, len(raw))
	for _, r := range raw {
		name := r.Id
		if len(r.Names) > 0 {
			name = strings.TrimPrefix(r.Names[0], "/")
		}
		out = append(out, ContainerSummary{ID: r.Id, Name: name, Image: r.Image, State: r.State, Labels: r.Labels})
	}
	return out, nil
}

// Logs returns the last tail lines of stdout and stderr, interleaved.
func (c *Client) Logs(ctx context.Context, id string, tail int) (string, error) {
	resp, err := c.do(ctx, http.MethodGet, "/containers/"+id+"/logs", url.Values{
		"stdout": {"1"}, "stderr": {"1"}, "tail": {fmt.Sprint(tail)}, "timestamps": {"1"},
	}, nil)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	return demux(resp.Body)
}

// Output returns what a container wrote to stdout, up to limit bytes.
func (c *Client) Output(ctx context.Context, id string, limit int64) ([]byte, error) {
	resp, err := c.do(ctx, http.MethodGet, "/containers/"+id+"/logs", url.Values{"stdout": {"1"}}, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	// Each piece of up to 16 KB has a header of 8 bytes.
	out, err := demux(io.LimitReader(resp.Body, limit+limit/1024+1024))
	if int64(len(out)) > limit {
		return nil, fmt.Errorf("it wrote more than %d MB", limit>>20)
	}
	return []byte(out), err
}

// line connects to the input and output of a container that hasn't started yet,
// and then starts it. It ends with ctx.
func (c *Client) line(ctx context.Context, id string) (io.ReadWriteCloser, func() bool, error) {
	path := "/containers/" + id + "/attach"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path+"?stream=1&stdin=1&stdout=1", nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "tcp")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("docker POST %s: %w", path, err)
	}
	line, ok := resp.Body.(io.ReadWriteCloser)
	if resp.StatusCode != http.StatusSwitchingProtocols || !ok {
		resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			return nil, nil, ErrNotFound
		}
		return nil, nil, fmt.Errorf("docker POST %s: HTTP %d, where a line to the container was expected", path, resp.StatusCode)
	}
	if err := c.Start(ctx, id); err != nil {
		line.Close()
		return nil, nil, err
	}
	// From here on it's a plain connection, which the context doesn't end by itself.
	return line, context.AfterFunc(ctx, func() { line.Close() }), nil
}

// Attach starts a container made with Talks, and gives its input and output for
// as long as it runs, or until they're closed or ctx ends.
func (c *Client) Attach(ctx context.Context, id string) (io.ReadWriteCloser, error) {
	line, _, err := c.line(ctx, id)
	if err != nil {
		return nil, err
	}
	return &talk{ReadWriteCloser: line, from: bufio.NewReader(line)}, nil
}

// talk takes Docker's headers out of what a container says.
type talk struct {
	io.ReadWriteCloser
	from *bufio.Reader
	left uint32
}

func (t *talk) Read(into []byte) (int, error) {
	for t.left == 0 {
		var head [8]byte
		if _, err := io.ReadFull(t.from, head[:]); err != nil {
			return 0, err
		}
		if head[0] > 2 || head[1] != 0 {
			return 0, errors.New("docker sent something else than a container's output")
		}
		t.left = binary.BigEndian.Uint32(head[4:])
	}
	if uint32(len(into)) > t.left {
		into = into[:t.left]
	}
	n, err := t.from.Read(into)
	t.left -= uint32(n)
	return n, err
}

// Converse starts a container made with Talks, and gives it input. What it
// returns waits for all it writes back, up to limit. Neither touches the disk.
func (c *Client) Converse(ctx context.Context, id string, input []byte, limit int64) (func() ([]byte, error), error) {
	line, stop, err := c.line(ctx, id)
	if err != nil {
		return nil, err
	}
	go line.Write(input)
	return func() ([]byte, error) {
		defer line.Close()
		defer stop()
		// Each piece of up to 16 KB has a header of 8 bytes.
		out, err := demux(io.LimitReader(line, limit+limit/1024+1024))
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if int64(len(out)) > limit {
			return nil, fmt.Errorf("it wrote more than %d MB", limit>>20)
		}
		return []byte(out), err
	}, nil
}

// RemoveImage deletes an image that nothing uses.
func (c *Client) RemoveImage(ctx context.Context, ref string) error {
	err := c.json(ctx, http.MethodDelete, "/images/"+url.PathEscape(ref), nil, nil, nil)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

// demux strips Docker's 8-byte stream headers from non-TTY log output.
func demux(r io.Reader) (string, error) {
	br := bufio.NewReader(r)
	var out strings.Builder
	hdr := make([]byte, 8)
	for {
		if _, err := io.ReadFull(br, hdr); err == io.EOF {
			return out.String(), nil
		} else if err != nil {
			return out.String(), nil
		}
		if hdr[0] > 2 || hdr[1] != 0 {
			// Not multiplexed (TTY container): the rest is raw text.
			out.Write(hdr)
			rest, _ := io.ReadAll(br)
			out.Write(rest)
			return out.String(), nil
		}
		n := binary.BigEndian.Uint32(hdr[4:])
		if _, err := io.CopyN(&out, br, int64(n)); err != nil {
			return out.String(), nil
		}
	}
}

// EnsureNetwork creates a bridge network if it doesn't exist.
func (c *Client) EnsureNetwork(ctx context.Context, name string) error {
	err := c.json(ctx, http.MethodGet, "/networks/"+name, nil, nil, nil)
	if err == nil {
		return nil
	}
	if !errors.Is(err, ErrNotFound) {
		return err
	}
	return c.json(ctx, http.MethodPost, "/networks/create", nil, map[string]any{
		"Name":   name,
		"Driver": "bridge",
		"Labels": map[string]string{ManagedLabel: "true"},
	}, nil)
}

// CreateClosedNetwork creates a network that leads nowhere: not to the
// internet, and not to the server itself, which has no address on it. An
// internal network alone would leave the server's own ports open to whatever is
// on it.
func (c *Client) CreateClosedNetwork(ctx context.Context, name string, labels map[string]string) error {
	return c.json(ctx, http.MethodPost, "/networks/create", nil, map[string]any{
		"Name":       name,
		"Driver":     "bridge",
		"Internal":   true,
		"EnableIPv6": false,
		"Options":    map[string]string{"com.docker.network.bridge.inhibit_ipv4": "true"},
		"Labels":     labels,
	}, nil)
}

// RemoveNetwork deletes a network that nothing is on.
func (c *Client) RemoveNetwork(ctx context.Context, name string) error {
	err := c.json(ctx, http.MethodDelete, "/networks/"+name, nil, nil, nil)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

// Networks lists the names of the networks with a label.
func (c *Client) Networks(ctx context.Context, label string) ([]string, error) {
	filter, _ := json.Marshal(map[string][]string{"label": {label}})
	var raw []struct{ Name string }
	if err := c.json(ctx, http.MethodGet, "/networks", url.Values{"filters": {string(filter)}}, nil, &raw); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(raw))
	for _, n := range raw {
		names = append(names, n.Name)
	}
	return names, nil
}

// ConnectNetwork attaches a running container to a network, where it also
// answers to the aliases. It succeeds when the container is already attached,
// and then leaves its aliases as they are.
func (c *Client) ConnectNetwork(ctx context.Context, network, container string, aliases ...string) error {
	err := c.json(ctx, http.MethodPost, "/networks/"+network+"/connect", nil, map[string]any{
		"Container":      container,
		"EndpointConfig": map[string]any{"Aliases": aliases},
	}, nil)
	if err != nil && strings.Contains(err.Error(), "already exists") {
		return nil
	}
	return err
}

// DisconnectNetwork takes a container off a network. It succeeds when it isn't
// on it.
func (c *Client) DisconnectNetwork(ctx context.Context, network, container string) error {
	err := c.json(ctx, http.MethodPost, "/networks/"+network+"/disconnect", nil, map[string]any{"Container": container, "Force": true}, nil)
	if err != nil && (errors.Is(err, ErrNotFound) || strings.Contains(err.Error(), "is not connected")) {
		return nil
	}
	return err
}

// NetworkContainers lists the running containers on a network, by ID.
func (c *Client) NetworkContainers(ctx context.Context, network string) (map[string]string, error) {
	var out struct {
		Containers map[string]struct{ Name string }
	}
	if err := c.json(ctx, http.MethodGet, "/networks/"+network, nil, nil, &out); err != nil {
		return nil, err
	}
	names := map[string]string{}
	for id, ctr := range out.Containers {
		names[id] = ctr.Name
	}
	return names, nil
}

// Stats is one snapshot of a container's resource use.
type Stats struct {
	// CPUPercent is of one core, like `docker stats` (200 = two cores busy).
	CPUPercent float64 `json:"cpuPercent"`
	MemBytes   uint64  `json:"memBytes"`
	MemLimit   uint64  `json:"memLimit"`
}

// Counters are a container's running totals at one moment. Two of them give
// the rates in between. They start from zero when the container does.
type Counters struct {
	// CPU and System are time used by the container and by the whole machine,
	// both in nanoseconds over all cores.
	CPU, System uint64
	Cores       int
	MemBytes    uint64
	MemLimit    uint64
	// NetIn and NetOut are bytes over every network, DiskRead and DiskWrite
	// over every disk.
	NetIn, NetOut       uint64
	DiskRead, DiskWrite uint64
}

// Counters reads a container's totals. Unlike Stats it doesn't wait a second
// for Docker to take two samples.
func (c *Client) Counters(ctx context.Context, id string) (Counters, error) {
	var raw rawCounters
	if err := c.json(ctx, http.MethodGet, "/containers/"+id+"/stats", url.Values{"stream": {"false"}, "one-shot": {"true"}}, nil, &raw); err != nil {
		return Counters{}, err
	}
	return raw.counters(), nil
}

type rawCounters struct {
	CPU struct {
		Usage struct {
			Total uint64 `json:"total_usage"`
		} `json:"cpu_usage"`
		System uint64 `json:"system_cpu_usage"`
		Online int    `json:"online_cpus"`
	} `json:"cpu_stats"`
	Mem struct {
		Usage uint64            `json:"usage"`
		Limit uint64            `json:"limit"`
		Stats map[string]uint64 `json:"stats"`
	} `json:"memory_stats"`
	Networks map[string]struct {
		In  uint64 `json:"rx_bytes"`
		Out uint64 `json:"tx_bytes"`
	} `json:"networks"`
	Disk struct {
		Bytes []struct {
			Op    string `json:"op"`
			Value uint64 `json:"value"`
		} `json:"io_service_bytes_recursive"`
	} `json:"blkio_stats"`
}

func (r rawCounters) counters() Counters {
	mem := computeStats(0, 0, 0, 0, 0, r.Mem.Usage, r.Mem.Limit, r.Mem.Stats)
	out := Counters{CPU: r.CPU.Usage.Total, System: r.CPU.System, Cores: max(r.CPU.Online, 1), MemBytes: mem.MemBytes, MemLimit: mem.MemLimit}
	for _, n := range r.Networks {
		out.NetIn += n.In
		out.NetOut += n.Out
	}
	for _, d := range r.Disk.Bytes {
		// cgroup v1 writes "Read", v2 "read".
		switch strings.ToLower(d.Op) {
		case "read":
			out.DiskRead += d.Value
		case "write":
			out.DiskWrite += d.Value
		}
	}
	return out
}

// Stats reads a single resource snapshot without streaming.
func (c *Client) Stats(ctx context.Context, id string) (Stats, error) {
	var raw struct {
		CPU struct {
			Usage struct {
				Total uint64 `json:"total_usage"`
			} `json:"cpu_usage"`
			System uint64 `json:"system_cpu_usage"`
			Online int    `json:"online_cpus"`
		} `json:"cpu_stats"`
		PreCPU struct {
			Usage struct {
				Total uint64 `json:"total_usage"`
			} `json:"cpu_usage"`
			System uint64 `json:"system_cpu_usage"`
		} `json:"precpu_stats"`
		Mem struct {
			Usage uint64            `json:"usage"`
			Limit uint64            `json:"limit"`
			Stats map[string]uint64 `json:"stats"`
		} `json:"memory_stats"`
	}
	if err := c.json(ctx, http.MethodGet, "/containers/"+id+"/stats", url.Values{"stream": {"false"}}, nil, &raw); err != nil {
		return Stats{}, err
	}
	return computeStats(raw.CPU.Usage.Total, raw.PreCPU.Usage.Total, raw.CPU.System, raw.PreCPU.System, raw.CPU.Online,
		raw.Mem.Usage, raw.Mem.Limit, raw.Mem.Stats), nil
}

// computeStats follows the docker CLI: CPU is the container's share of the
// system's time since the previous sample, times the number of CPUs; memory
// leaves out the page cache.
func computeStats(cpu, preCPU, sys, preSys uint64, online int, mem, limit uint64, memStats map[string]uint64) Stats {
	var st Stats
	if online == 0 {
		online = 1
	}
	if sys > preSys && cpu >= preCPU {
		st.CPUPercent = float64(cpu-preCPU) / float64(sys-preSys) * float64(online) * 100
	}
	cache := memStats["inactive_file"]
	if v, ok := memStats["total_inactive_file"]; ok && cache == 0 {
		cache = v
	}
	if mem > cache {
		mem -= cache
	}
	st.MemBytes, st.MemLimit = mem, limit
	return st
}
