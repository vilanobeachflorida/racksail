package system

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// Containers reaches the container engines of a machine through their HTTP
// APIs: Docker Engine or Podman running as root for the server's own apps,
// and rootless Podman of each account that runs containers. Podman answers
// Docker's API, so one client speaks to all of them.
type Containers interface {
	// Ping says whether an engine answers, and what it is.
	Ping(ctx context.Context, e EngineRef) (EngineInfo, error)
	// EnableRootless makes an account's rootless Podman ready: its user's
	// systemd instance runs in the account's slice and keeps running while
	// nobody is signed in, and its Podman socket listens.
	EnableRootless(ctx context.Context, setup RootlessSetup) (bool, error)
	// DisableRootless stops an account's rootless Podman; purge also
	// removes its images and container storage.
	DisableRootless(ctx context.Context, user string, purge bool) (bool, error)
	// RemoveEngineData removes what the server's engine kept, its images,
	// containers and networks, once it no longer runs, as when its
	// software is removed.
	RemoveEngineData(ctx context.Context, e EngineRef) (bool, error)

	PullImage(ctx context.Context, e EngineRef, ref string, auth *RegistryAuth) (ContainerImage, error)
	// InspectImage answers ErrNotFound for an image the engine doesn't have.
	InspectImage(ctx context.Context, e EngineRef, ref string) (ContainerImage, error)
	TagImage(ctx context.Context, e EngineRef, image, ref string) error
	Images(ctx context.Context, e EngineRef) ([]ContainerImage, error)
	RemoveImage(ctx context.Context, e EngineRef, image string) error
	// RegistryDigest asks the image's registry which digest its tag points
	// to now, without pulling it.
	RegistryDigest(ctx context.Context, e EngineRef, ref string, auth *RegistryAuth) (string, error)

	Networks(ctx context.Context, e EngineRef) ([]NetworkInfo, error)
	CreateNetwork(ctx context.Context, e EngineRef, spec ContainerNetworkSpec) error
	RemoveNetwork(ctx context.Context, e EngineRef, name string) error
	ConnectNetwork(ctx context.Context, e EngineRef, network, container string, att NetworkAttachment) error

	// ListContainers lists containers whose labels include every one given.
	ListContainers(ctx context.Context, e EngineRef, labels map[string]string) ([]ContainerInfo, error)
	// InspectContainer answers ErrNotFound for a container that isn't there.
	InspectContainer(ctx context.Context, e EngineRef, name string) (ContainerInfo, error)
	CreateContainer(ctx context.Context, e EngineRef, spec ContainerSpec) (string, error)
	StartContainer(ctx context.Context, e EngineRef, name string) error
	StopContainer(ctx context.Context, e EngineRef, name string, timeout time.Duration) error
	RestartContainer(ctx context.Context, e EngineRef, name string, timeout time.Duration) error
	PauseContainer(ctx context.Context, e EngineRef, name string) error
	UnpauseContainer(ctx context.Context, e EngineRef, name string) error
	RemoveContainer(ctx context.Context, e EngineRef, name string) error
	// UpdateRestart changes a container's restart policy where it is, as
	// stopping an app does, so it isn't created again; an engine that can't
	// answers ErrInvalid.
	UpdateRestart(ctx context.Context, e EngineRef, name, policy string, maxRetries int) error
	Logs(ctx context.Context, e EngineRef, name string, opts LogOptions) ([]LogLine, error)
	// FollowLogs calls fn with the lines Logs would return, then with each
	// line the container writes, as the engine's own follow does, until
	// ctx ends, fn fails or the container stops.
	FollowLogs(ctx context.Context, e EngineRef, name string, opts LogOptions, fn func(LogLine) error) error
	Stats(ctx context.Context, e EngineRef, name string) (ContainerStats, error)
	// Exec starts a command in a running container and connects to it.
	Exec(ctx context.Context, e EngineRef, name string, spec ExecSpec) (ExecSession, error)
}

// Container runtimes.
const (
	RuntimeDocker = "docker"
	RuntimePodman = "podman"
)

// ErrEngineStopped is what calls to an engine that doesn't answer return,
// as when it isn't installed yet or was stopped.
var ErrEngineStopped = errors.New("the container engine isn't running")

// Where the engines listen.
const (
	DockerSocket = "/run/docker.sock"
	PodmanSocket = "/run/podman/podman.sock"
)

// Labels Racksail puts on what it makes in an engine.
const (
	// LabelOwner is the resource a container or network belongs to.
	LabelOwner = "racksail.com/owner"
	// LabelConfig is the hash of the settings a container was created
	// with, so an unchanged container is left alone.
	LabelConfig = "racksail.com/config"
	// LabelService is the compose service a container runs.
	LabelService = "racksail.com/service"
	// LabelPins lists what the pins a server's container mounts hold
	// (Pins), so a container made before they did is made again.
	LabelPins = "racksail.com/pins"
)

// EngineRef names one engine of the machine.
type EngineRef struct {
	Runtime string `json:"runtime" enum:"docker,podman" doc:"docker or podman"`
	// User is the account user whose rootless Podman it is; empty for the
	// engine running as root.
	User string `json:"user,omitempty" doc:"The account user whose rootless Podman it is; empty for the server's own engine"`
	// UID is the user's ID, which names the directory its socket is in.
	UID int `json:"uid,omitempty" doc:"The account user's ID"`
}

var (
	accountUserPattern   = lazyregexp.New(`^[a-z][a-z0-9]{2,15}$`)
	containerNamePattern = lazyregexp.New(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
)

// Validate checks the runtime, and that a rootless engine is an account's
// Podman.
func (e EngineRef) Validate() error {
	switch e.Runtime {
	case RuntimeDocker, RuntimePodman:
	default:
		return fmt.Errorf("container runtime %q: %w", e.Runtime, ErrInvalid)
	}
	if e.User == "" {
		if e.UID != 0 {
			return fmt.Errorf("the server's engine has no user ID: %w", ErrInvalid)
		}
		return nil
	}
	if e.Runtime != RuntimePodman {
		return fmt.Errorf("rootless engines are Podman's: %w", ErrInvalid)
	}
	if !accountUserPattern.MatchString(e.User) {
		return fmt.Errorf("%q isn't an account's user: %w", e.User, ErrInvalid)
	}
	if e.UID != 0 && (e.UID < AccountUIDMin || e.UID > AccountUIDMax) {
		return fmt.Errorf("user ID %d isn't an account's: %w", e.UID, ErrInvalid)
	}
	return nil
}

// ValidateNamed checks an engine as a caller names it: an account's engine
// by its user alone, since only the machine knows the user's ID
// (ResolveEngine).
func (e EngineRef) ValidateNamed() error {
	if e.UID != 0 {
		return fmt.Errorf("the engine's user ID is looked up on the machine, not given: %w", ErrInvalid)
	}
	return e.Validate()
}

// Reachable checks an engine as a backend reaches it: an account's engine
// needs its user's ID, which says where its socket is and who must listen
// on it, and that ID must be an account's, so no engine is looked for in
// root's runtime directory or another user's.
func (e EngineRef) Reachable() error {
	if err := e.Validate(); err != nil {
		return err
	}
	if e.Rootless() && (e.UID < AccountUIDMin || e.UID > AccountUIDMax) {
		return fmt.Errorf("%s needs its account user's ID: %w", e, ErrInvalid)
	}
	return nil
}

// ResolveEngine fills in the user ID of an account's rootless engine,
// which callers name by user, from the machine's users. A user who isn't an
// account's, such as root, has no engine Racksail reaches, and an ID given
// must be the user's.
func ResolveEngine(ctx context.Context, users Users, e EngineRef) (EngineRef, error) {
	if err := e.Validate(); err != nil {
		return e, err
	}
	if !e.Rootless() {
		return e, nil
	}
	u, err := users.LookupUser(ctx, e.User)
	if err != nil {
		return e, err
	}
	if u.System || u.UID < AccountUIDMin || u.UID > AccountUIDMax {
		return e, fmt.Errorf("%s isn't an account's user: %w", e.User, ErrInvalid)
	}
	if e.UID != 0 && e.UID != u.UID {
		return e, fmt.Errorf("%s has the user ID %d, not %d: %w", e.User, u.UID, e.UID, ErrInvalid)
	}
	e.UID = u.UID
	return e, e.Reachable()
}

// Rootless reports whether the engine is an account's rootless Podman.
func (e EngineRef) Rootless() bool { return e.User != "" }

// Owner is the user ID that owns the engine's socket and runs the process
// listening on it: root for the server's engines, and the account's user
// for its own.
func (e EngineRef) Owner() int {
	if e.Rootless() {
		return e.UID
	}
	return 0
}

// CheckSocketStep holds one step of the way to an engine's socket, as a
// backend finds it without following links, to who may change it, since
// the agent reaches engines as root: a directory on the way must belong to
// root or to the engine's own user and be writable by nobody else, who
// could swap the socket below it, and the socket itself must belong to the
// engine's user. A link is refused wherever it is. root and owner are the
// IDs of those two users.
func CheckSocketStep(p string, mode fs.FileMode, uid, root, owner int, socket bool) error {
	switch {
	case mode&fs.ModeSymlink != 0:
		return fmt.Errorf("%s is a symbolic link, which isn't followed to an engine: %w", p, ErrInvalid)
	case socket && mode.Type() != fs.ModeSocket:
		return fmt.Errorf("%s isn't a socket: %w", p, ErrInvalid)
	case socket && uid != owner:
		return fmt.Errorf("%s belongs to user %d, not to the engine's user %d: %w", p, uid, owner, ErrInvalid)
	case socket:
		return nil
	case !mode.IsDir():
		return fmt.Errorf("%s isn't a directory: %w", p, ErrInvalid)
	case uid != root && uid != owner:
		return fmt.Errorf("%s belongs to user %d, who could swap the engine's socket: %w", p, uid, ErrInvalid)
	case mode.Perm()&0o022 != 0:
		return fmt.Errorf("%s may be written by others, who could swap the engine's socket: %w", p, ErrInvalid)
	}
	return nil
}

// CheckEnginePeer holds the process listening on an engine's socket, as the
// kernel tells it once connected, to the engine's user, so neither a link
// nor a socket swapped in after the way was checked hands a call to another
// engine, such as the server's own.
func CheckEnginePeer(socket string, uid, owner int) error {
	if uid != owner {
		return fmt.Errorf("the process listening on %s runs as user %d, not as the engine's user %d: %w", socket, uid, owner, ErrInvalid)
	}
	return nil
}

// Socket is where the engine's API listens.
func (e EngineRef) Socket() string {
	switch {
	case e.User != "":
		return fmt.Sprintf("/run/user/%d/podman/podman.sock", e.UID)
	case e.Runtime == RuntimePodman:
		return PodmanSocket
	}
	return DockerSocket
}

// String names the engine for messages and keys.
func (e EngineRef) String() string {
	if e.User != "" {
		return e.Runtime + ":" + e.User
	}
	return e.Runtime
}

// ValidContainerName reports whether a name is one engines accept for a
// container or a network.
func ValidContainerName(name string) bool { return containerNamePattern.MatchString(name) }

// RootlessSetup is what an account's rootless Podman needs.
type RootlessSetup struct {
	User string
	UID  int
	// Slice is the account's slice, which its containers run in.
	Slice string
}

// EngineInfo describes an engine that answers.
type EngineInfo struct {
	Runtime    string `json:"runtime" doc:"docker or podman"`
	Version    string `json:"version" doc:"The engine's version"`
	APIVersion string `json:"apiVersion,omitempty" doc:"The version of its API"`
	Rootless   bool   `json:"rootless,omitempty" doc:"Whether it runs as an account's user"`
	Containers int    `json:"containers" doc:"How many containers it has"`
	Running    int    `json:"running" doc:"How many of them run"`
	Images     int    `json:"images" doc:"How many images it keeps"`
	// StorageDriver and DataRoot say where it keeps images and containers.
	StorageDriver string `json:"storageDriver,omitempty" doc:"How it stores images and containers"`
	DataRoot      string `json:"dataRoot,omitempty" doc:"Where it keeps them"`
	CgroupDriver  string `json:"cgroupDriver,omitempty" doc:"Who manages its containers' cgroups"`
}

// RegistryAuth signs in to a private registry.
type RegistryAuth struct {
	Server   string `json:"server" doc:"The registry's host, such as ghcr.io"`
	Username string `json:"username" doc:"Who signs in"`
	Password string `json:"password" doc:"Their password or token"`
}

// ContainerImage describes an image a container engine keeps.
type ContainerImage struct {
	ID          string    `json:"id" doc:"The image's ID, the digest of its configuration"`
	RepoTags    []string  `json:"repoTags,omitempty" doc:"The tags that name it"`
	RepoDigests []string  `json:"repoDigests,omitempty" doc:"The registry digests it was pulled by"`
	SizeBytes   int64     `json:"sizeBytes" doc:"What it takes on disk, in bytes"`
	Created     time.Time `json:"created,omitzero" doc:"When it was built"`
	// Containers counts the containers made from it, -1 when unknown.
	Containers int `json:"containers" doc:"How many containers use it"`
}

// Digest returns the registry digest of the image for a repository, such
// as docker.io/library/nginx, or "" when it wasn't pulled from there.
func (i ContainerImage) Digest(repository string) string {
	if d := i.Digests(repository); len(d) > 0 {
		return d[0]
	}
	return ""
}

// Digests returns every registry digest of the image for a repository.
// Docker Engine keeps the one it pulled the image by; Podman keeps a
// multi-arch image by its list's digest, which a registry answers for the
// tag, and by its platform's, so a check of the tag compares with them all.
func (i ContainerImage) Digests(repository string) []string {
	var out []string
	for _, rd := range i.RepoDigests {
		repo, digest, ok := strings.Cut(rd, "@")
		if !ok {
			continue
		}
		if r, err := ParseImageRef(repo); err == nil && r.Repository() == repository && !slices.Contains(out, digest) {
			out = append(out, digest)
		}
	}
	return out
}

// ContainerSpec is a container as Racksail creates it.
type ContainerSpec struct {
	Name  string `json:"name" doc:"The container's name"`
	Image string `json:"image" doc:"The image, as a reference or an image ID"`
	// Command and Entrypoint replace the image's own when set.
	Command    []string          `json:"command,omitempty" doc:"Replaces the image's command"`
	Entrypoint []string          `json:"entrypoint,omitempty" doc:"Replaces the image's entrypoint"`
	Env        []string          `json:"env,omitempty" doc:"Environment, as KEY=value"`
	Labels     map[string]string `json:"labels,omitempty" doc:"The container's labels"`
	User       string            `json:"user,omitempty" doc:"Who the command runs as inside, such as 1000:1000"`
	WorkingDir string            `json:"workingDir,omitempty" doc:"Where the command starts"`
	Hostname   string            `json:"hostname,omitempty" doc:"The container's host name"`
	Ports      []PortBinding     `json:"ports,omitempty" doc:"Ports published on the server"`
	Mounts     []ContainerMount  `json:"mounts,omitempty" doc:"Directories and memory file systems it mounts"`
	Devices    []string          `json:"devices,omitempty" doc:"Device paths of the server it may use, such as /dev/dri"`
	GroupAdd   []string          `json:"groupAdd,omitempty" doc:"Further groups its processes belong to, by ID"`
	// Network is host, none, or the name of the network it joins first;
	// Networks lists every network it joins with its addresses there.
	Network    string              `json:"network" doc:"host, none or the network it joins first"`
	Networks   []NetworkAttachment `json:"networks,omitempty" doc:"The networks it joins and its addresses on them"`
	DNS        []string            `json:"dns,omitempty" doc:"Name servers it uses instead of the engine's"`
	ExtraHosts []string            `json:"extraHosts,omitempty" doc:"Further entries of its hosts file, as name:address"`
	Restart    string              `json:"restart,omitempty" enum:"no,always,unless-stopped,on-failure" doc:"When the engine starts it again"`
	// MaxRetries bounds on-failure restarts.
	MaxRetries int          `json:"maxRetries,omitempty" doc:"How often an on-failure restart is tried"`
	Health     *HealthCheck `json:"health,omitempty" doc:"How the engine checks that it works; the image's own check when left out"`
	// NanoCPUs and MemoryBytes cap what it uses.
	NanoCPUs          int64             `json:"nanoCpus,omitempty" doc:"CPU it may use, in billionths of a CPU"`
	MemoryBytes       int64             `json:"memoryBytes,omitempty" doc:"Memory it may use, in bytes"`
	MemoryReservation int64             `json:"memoryReservation,omitempty" doc:"Memory it is meant to stay under, in bytes"`
	PidsLimit         int64             `json:"pidsLimit,omitempty" doc:"How many processes it may run"`
	Privileged        bool              `json:"privileged,omitempty" doc:"Whether it runs with every privilege of the server"`
	CapAdd            []string          `json:"capAdd,omitempty" doc:"Capabilities it gets beyond the default ones"`
	CapDrop           []string          `json:"capDrop,omitempty" doc:"Default capabilities it doesn't get"`
	ShmSizeBytes      int64             `json:"shmSizeBytes,omitempty" doc:"The size of its /dev/shm, in bytes"`
	Init              bool              `json:"init,omitempty" doc:"Whether a small init process reaps its zombies"`
	ReadOnlyRoot      bool              `json:"readOnlyRoot,omitempty" doc:"Whether its own file system is read-only"`
	Sysctls           map[string]string `json:"sysctls,omitempty" doc:"Kernel settings of its namespaces"`
	StopSignal        string            `json:"stopSignal,omitempty" doc:"The signal that asks it to stop"`
	StopTimeout       int               `json:"stopTimeout,omitempty" doc:"Seconds it has to stop before it is killed"`
	Tty               bool              `json:"tty,omitempty" doc:"Whether it gets a terminal"`
	OpenStdin         bool              `json:"openStdin,omitempty" doc:"Whether its standard input stays open"`
	// CgroupParent is the slice its cgroup goes under.
	CgroupParent string `json:"cgroupParent,omitempty" doc:"The slice it runs in"`
	// LogMaxBytes and LogMaxFiles bound what the engine keeps of its
	// output.
	LogMaxBytes int64 `json:"logMaxBytes,omitempty" doc:"How large a log file grows before the next one starts, in bytes"`
	LogMaxFiles int   `json:"logMaxFiles,omitempty" doc:"How many log files are kept"`
}

// PortBinding publishes a container port on the server.
type PortBinding struct {
	HostIP        string `json:"hostIp,omitempty" doc:"The server's address it listens on; every address when empty"`
	HostPort      uint16 `json:"hostPort" maximum:"65535" doc:"The port on the server"`
	ContainerPort uint16 `json:"containerPort" maximum:"65535" doc:"The port in the container"`
	Protocol      string `json:"protocol" enum:"tcp,udp" doc:"tcp or udp"`
}

// ContainerMount is something a container mounts.
type ContainerMount struct {
	// Type is bind, for a directory or file of the server, or tmpfs.
	Type      string `json:"type" enum:"bind,tmpfs" doc:"bind or tmpfs"`
	Source    string `json:"source,omitempty" doc:"The server's directory or file, for a bind mount"`
	Target    string `json:"target" doc:"Where it is mounted in the container"`
	ReadOnly  bool   `json:"readOnly,omitempty" doc:"Whether it is mounted read-only"`
	SizeBytes int64  `json:"sizeBytes,omitempty" doc:"The size of a tmpfs, in bytes"`
}

// NetworkAttachment is a network a container joins.
type NetworkAttachment struct {
	Network string   `json:"network" doc:"The network's name"`
	Aliases []string `json:"aliases,omitempty" doc:"Further names other containers reach it by"`
	IPv4    string   `json:"ipv4,omitempty" doc:"Its IPv4 address there; one is given when empty"`
	IPv6    string   `json:"ipv6,omitempty" doc:"Its IPv6 address there; one is given when empty"`
}

// HealthCheck is how an engine checks that a container works.
type HealthCheck struct {
	// Test is CMD followed by the command, CMD-SHELL with a shell line, or
	// NONE to turn the image's own check off.
	Test        []string      `json:"test" doc:"CMD and the command, CMD-SHELL and a shell line, or NONE"`
	Interval    time.Duration `json:"interval,omitempty" doc:"How often it runs, in nanoseconds"`
	Timeout     time.Duration `json:"timeout,omitempty" doc:"How long one check may take, in nanoseconds"`
	StartPeriod time.Duration `json:"startPeriod,omitempty" doc:"How long failures don't count after it starts, in nanoseconds"`
	Retries     int           `json:"retries,omitempty" doc:"How many failures in a row make it unhealthy"`
}

// Validate checks what a container may be created with: names engines
// accept, absolute mount targets and clean sources, ports and limits.
func (s ContainerSpec) Validate() error {
	var errs []error
	if !ValidContainerName(s.Name) {
		errs = append(errs, fmt.Errorf("container name %q", s.Name))
	}
	if s.Image == "" {
		errs = append(errs, errors.New("the container needs an image"))
	} else if !strings.HasPrefix(s.Image, "sha256:") {
		if _, err := ParseImageRef(s.Image); err != nil {
			errs = append(errs, err)
		}
	}
	for _, e := range s.Env {
		if k, _, ok := strings.Cut(e, "="); !ok || k == "" || strings.ContainsRune(e, 0) {
			errs = append(errs, fmt.Errorf("environment entry %q isn't KEY=value", e))
		}
	}
	for _, p := range s.Ports {
		if p.ContainerPort == 0 || (p.Protocol != "tcp" && p.Protocol != "udp") {
			errs = append(errs, fmt.Errorf("port %d/%s", p.ContainerPort, p.Protocol))
		}
		if p.HostIP != "" {
			if _, err := netip.ParseAddr(p.HostIP); err != nil {
				errs = append(errs, fmt.Errorf("port %d: address %q", p.ContainerPort, p.HostIP))
			}
		}
	}
	targets := map[string]bool{}
	for _, m := range s.Mounts {
		if !path.IsAbs(m.Target) || path.Clean(m.Target) != m.Target || m.Target == "/" {
			errs = append(errs, fmt.Errorf("mount target %q must be an absolute path", m.Target))
		}
		if targets[m.Target] {
			errs = append(errs, fmt.Errorf("two mounts at %s", m.Target))
		}
		targets[m.Target] = true
		switch m.Type {
		case "bind":
			if !path.IsAbs(m.Source) || path.Clean(m.Source) != m.Source || m.Source == "/" {
				errs = append(errs, fmt.Errorf("mount source %q must be a clean absolute path below the root", m.Source))
			}
		case "tmpfs":
			if m.Source != "" || m.SizeBytes < 0 {
				errs = append(errs, fmt.Errorf("tmpfs at %s takes a size and no source", m.Target))
			}
		default:
			errs = append(errs, fmt.Errorf("mount type %q", m.Type))
		}
	}
	for _, d := range s.Devices {
		if !path.IsAbs(d) || path.Clean(d) != d || !strings.HasPrefix(d, "/dev/") {
			errs = append(errs, fmt.Errorf("device %q", d))
		}
	}
	switch s.Restart {
	case "", "no", "always", "unless-stopped", "on-failure":
	default:
		errs = append(errs, fmt.Errorf("restart policy %q", s.Restart))
	}
	if other, ok := s.SharesNetworkOf(); ok {
		if !ValidContainerName(other) || other == s.Name {
			errs = append(errs, fmt.Errorf("network %q", s.Network))
		}
		if len(s.Networks) > 0 || len(s.Ports) > 0 || s.Hostname != "" || len(s.DNS) > 0 || len(s.ExtraHosts) > 0 {
			errs = append(errs, fmt.Errorf("a container on the network of %s takes its ports, names and networks from it", other))
		}
	} else if s.Network == "" {
		errs = append(errs, errors.New("the container needs a network: host, none, container:<name> or a network's name"))
	} else if s.Network != "host" && s.Network != "none" && !ValidContainerName(s.Network) {
		errs = append(errs, fmt.Errorf("network %q", s.Network))
	}
	for _, n := range s.Networks {
		if !ValidContainerName(n.Network) {
			errs = append(errs, fmt.Errorf("network %q", n.Network))
		}
	}
	if s.NanoCPUs < 0 || s.MemoryBytes < 0 || s.MemoryReservation < 0 || s.PidsLimit < 0 || s.ShmSizeBytes < 0 || s.LogMaxBytes < 0 || s.LogMaxFiles < 0 {
		errs = append(errs, errors.New("limits can't be negative"))
	}
	return invalid(errs)
}

// invalid joins what is wrong with an input as one ErrInvalid, or nil.
func invalid(errs []error) error {
	if len(errs) == 0 {
		return nil
	}
	return fmt.Errorf("%w: %w", errors.Join(errs...), ErrInvalid)
}

// Hash is a digest of the settings, which LabelConfig carries so a
// container created with the same settings is left as it is. The restart
// policy is left out: it changes where the container is, as stopping an
// app does, without creating it again.
func (s ContainerSpec) Hash() string {
	c := s
	c.Restart, c.MaxRetries = "", 0
	c.Labels = nil
	for k, v := range s.Labels {
		if k == LabelConfig {
			continue
		}
		if c.Labels == nil {
			c.Labels = map[string]string{}
		}
		c.Labels[k] = v
	}
	raw, _ := json.Marshal(c)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16])
}

// CreateBody renders the body of the engine API's container create call:
// the Docker Engine API, which Podman answers too. image is the image's ID
// or reference as the engine should resolve it.
func (s ContainerSpec) CreateBody(image string) ([]byte, error) {
	type restart struct {
		Name              string `json:"Name"`
		MaximumRetryCount int    `json:"MaximumRetryCount"`
	}
	type device struct {
		PathOnHost        string `json:"PathOnHost"`
		PathInContainer   string `json:"PathInContainer"`
		CgroupPermissions string `json:"CgroupPermissions"`
	}
	type binding struct {
		HostIP   string `json:"HostIp"`
		HostPort string `json:"HostPort"`
	}
	type mount struct {
		Type         string         `json:"Type"`
		Source       string         `json:"Source,omitempty"`
		Target       string         `json:"Target"`
		ReadOnly     bool           `json:"ReadOnly"`
		BindOptions  map[string]any `json:"BindOptions,omitempty"`
		TmpfsOptions map[string]any `json:"TmpfsOptions,omitempty"`
	}
	type logConfig struct {
		Type   string            `json:"Type"`
		Config map[string]string `json:"Config,omitempty"`
	}
	type hostConfig struct {
		Mounts            []mount              `json:"Mounts,omitempty"`
		PortBindings      map[string][]binding `json:"PortBindings,omitempty"`
		RestartPolicy     restart              `json:"RestartPolicy"`
		NetworkMode       string               `json:"NetworkMode"`
		Devices           []device             `json:"Devices,omitempty"`
		GroupAdd          []string             `json:"GroupAdd,omitempty"`
		NanoCpus          int64                `json:"NanoCpus,omitempty"`
		Memory            int64                `json:"Memory,omitempty"`
		MemoryReservation int64                `json:"MemoryReservation,omitempty"`
		PidsLimit         int64                `json:"PidsLimit,omitempty"`
		Privileged        bool                 `json:"Privileged,omitempty"`
		CapAdd            []string             `json:"CapAdd,omitempty"`
		CapDrop           []string             `json:"CapDrop,omitempty"`
		ShmSize           int64                `json:"ShmSize,omitempty"`
		Init              *bool                `json:"Init,omitempty"`
		ReadonlyRootfs    bool                 `json:"ReadonlyRootfs,omitempty"`
		DNS               []string             `json:"Dns,omitempty"`
		ExtraHosts        []string             `json:"ExtraHosts,omitempty"`
		Sysctls           map[string]string    `json:"Sysctls,omitempty"`
		CgroupParent      string               `json:"CgroupParent,omitempty"`
		LogConfig         *logConfig           `json:"LogConfig,omitempty"`
	}
	type endpoint struct {
		Aliases    []string          `json:"Aliases,omitempty"`
		IPAMConfig map[string]string `json:"IPAMConfig,omitempty"`
	}
	type networking struct {
		EndpointsConfig map[string]endpoint `json:"EndpointsConfig"`
	}
	type healthcheck struct {
		Test        []string `json:"Test"`
		Interval    int64    `json:"Interval,omitempty"`
		Timeout     int64    `json:"Timeout,omitempty"`
		StartPeriod int64    `json:"StartPeriod,omitempty"`
		Retries     int      `json:"Retries,omitempty"`
	}
	type body struct {
		Image            string              `json:"Image"`
		Cmd              []string            `json:"Cmd,omitempty"`
		Entrypoint       []string            `json:"Entrypoint,omitempty"`
		Env              []string            `json:"Env,omitempty"`
		Labels           map[string]string   `json:"Labels,omitempty"`
		User             string              `json:"User,omitempty"`
		WorkingDir       string              `json:"WorkingDir,omitempty"`
		Hostname         string              `json:"Hostname,omitempty"`
		ExposedPorts     map[string]struct{} `json:"ExposedPorts,omitempty"`
		Tty              bool                `json:"Tty,omitempty"`
		OpenStdin        bool                `json:"OpenStdin,omitempty"`
		StopSignal       string              `json:"StopSignal,omitempty"`
		StopTimeout      *int                `json:"StopTimeout,omitempty"`
		Healthcheck      *healthcheck        `json:"Healthcheck,omitempty"`
		HostConfig       hostConfig          `json:"HostConfig"`
		NetworkingConfig *networking         `json:"NetworkingConfig,omitempty"`
	}
	if err := s.Validate(); err != nil {
		return nil, err
	}
	b := body{
		Image: image, Cmd: s.Command, Entrypoint: s.Entrypoint, Env: s.Env, Labels: s.Labels, User: s.User,
		WorkingDir: s.WorkingDir, Hostname: s.Hostname, Tty: s.Tty, OpenStdin: s.OpenStdin, StopSignal: s.StopSignal,
	}
	if s.StopTimeout > 0 {
		t := s.StopTimeout
		b.StopTimeout = &t
	}
	if h := s.Health; h != nil {
		b.Healthcheck = &healthcheck{Test: h.Test, Interval: int64(h.Interval), Timeout: int64(h.Timeout), StartPeriod: int64(h.StartPeriod), Retries: h.Retries}
	}
	hc := hostConfig{
		RestartPolicy: restart{Name: s.Restart, MaximumRetryCount: s.MaxRetries}, NetworkMode: s.Network,
		GroupAdd: s.GroupAdd, NanoCpus: s.NanoCPUs, Memory: s.MemoryBytes, MemoryReservation: s.MemoryReservation,
		PidsLimit: s.PidsLimit, Privileged: s.Privileged, CapAdd: s.CapAdd, CapDrop: s.CapDrop, ShmSize: s.ShmSizeBytes,
		ReadonlyRootfs: s.ReadOnlyRoot, DNS: s.DNS, ExtraHosts: s.ExtraHosts, Sysctls: s.Sysctls, CgroupParent: s.CgroupParent,
	}
	if hc.RestartPolicy.Name == "" {
		hc.RestartPolicy.Name = "no"
	}
	if s.Init {
		yes := true
		hc.Init = &yes
	}
	if s.LogMaxBytes > 0 || s.LogMaxFiles > 0 {
		cfg := map[string]string{}
		if s.LogMaxBytes > 0 {
			cfg["max-size"] = strconv.FormatInt(s.LogMaxBytes, 10)
		}
		if s.LogMaxFiles > 0 {
			cfg["max-file"] = strconv.Itoa(s.LogMaxFiles)
		}
		hc.LogConfig = &logConfig{Type: "json-file", Config: cfg}
	}
	for _, m := range s.Mounts {
		out := mount{Type: m.Type, Source: m.Source, Target: m.Target, ReadOnly: m.ReadOnly}
		switch m.Type {
		case "bind":
			out.BindOptions = map[string]any{"Propagation": "rprivate"}
		case "tmpfs":
			if m.SizeBytes > 0 {
				out.TmpfsOptions = map[string]any{"SizeBytes": m.SizeBytes}
			}
		}
		hc.Mounts = append(hc.Mounts, out)
	}
	for _, d := range s.Devices {
		hc.Devices = append(hc.Devices, device{PathOnHost: d, PathInContainer: d, CgroupPermissions: "rwm"})
	}
	for _, p := range s.Ports {
		key := fmt.Sprintf("%d/%s", p.ContainerPort, p.Protocol)
		if b.ExposedPorts == nil {
			b.ExposedPorts = map[string]struct{}{}
			hc.PortBindings = map[string][]binding{}
		}
		b.ExposedPorts[key] = struct{}{}
		host := ""
		if p.HostPort != 0 {
			host = strconv.Itoa(int(p.HostPort))
		}
		hc.PortBindings[key] = append(hc.PortBindings[key], binding{HostIP: p.HostIP, HostPort: host})
	}
	b.HostConfig = hc
	// The engine joins a container to one network as it creates it; the
	// others are joined once it exists.
	if first := s.FirstNetwork(); first != nil {
		ep := endpoint{Aliases: first.Aliases}
		if first.IPv4 != "" || first.IPv6 != "" {
			ep.IPAMConfig = map[string]string{}
			if first.IPv4 != "" {
				ep.IPAMConfig["IPv4Address"] = first.IPv4
			}
			if first.IPv6 != "" {
				ep.IPAMConfig["IPv6Address"] = first.IPv6
			}
		}
		b.NetworkingConfig = &networking{EndpointsConfig: map[string]endpoint{first.Network: ep}}
	}
	return json.MarshalIndent(b, "", "  ")
}

// SharesNetworkOf returns the container whose network this one shares,
// for a network written container:<name>, as compose's network_mode
// service:<name> is.
func (s ContainerSpec) SharesNetworkOf() (string, bool) {
	return strings.CutPrefix(s.Network, "container:")
}

// FirstNetwork is the attachment of the network the container joins as it
// is created; nil for containers on the host's network, none, or another
// container's.
func (s ContainerSpec) FirstNetwork() *NetworkAttachment {
	if _, shared := s.SharesNetworkOf(); shared || s.Network == "host" || s.Network == "none" {
		return nil
	}
	for i := range s.Networks {
		if s.Networks[i].Network == s.Network {
			return &s.Networks[i]
		}
	}
	return &NetworkAttachment{Network: s.Network}
}

// LaterNetworks are the networks a container joins once it exists.
func (s ContainerSpec) LaterNetworks() []NetworkAttachment {
	if s.FirstNetwork() == nil {
		return nil
	}
	var out []NetworkAttachment
	for _, n := range s.Networks {
		if n.Network != s.Network {
			out = append(out, n)
		}
	}
	return out
}

// ContainerInfo is a container as an engine reports it.
type ContainerInfo struct {
	ID      string `json:"id" doc:"The container's ID"`
	Name    string `json:"name" doc:"Its name"`
	Image   string `json:"image" doc:"The image it was created from, as named"`
	ImageID string `json:"imageId" doc:"The ID of that image"`
	// State is created, running, paused, restarting, exited or dead.
	State string `json:"state" enum:"created,running,paused,restarting,exited,removing,dead" doc:"What it is doing"`
	// Health is starting, healthy or unhealthy for containers with a
	// health check.
	Health string `json:"health,omitempty" enum:"starting,healthy,unhealthy" doc:"What its health check found"`
	// HealthOutput says why the check fails better than the container's own
	// output does, as when the check runs a program its image doesn't have.
	HealthOutput string    `json:"healthOutput,omitempty" doc:"What its health check printed the last time it failed, while it fails"`
	StartedAt    time.Time `json:"startedAt,omitzero" doc:"When it last started"`
	FinishedAt   time.Time `json:"finishedAt,omitzero" doc:"When it last stopped"`
	ExitCode     int       `json:"exitCode,omitempty" doc:"How its last run ended"`
	RestartCount int       `json:"restartCount,omitempty" doc:"How often the engine started it again"`
	// Restart and MaxRetries are its restart policy.
	Restart    string                     `json:"restart,omitempty" doc:"When the engine starts it again: no, always, unless-stopped or on-failure"`
	MaxRetries int                        `json:"maxRetries,omitempty" doc:"How often an on-failure restart is tried"`
	Labels     map[string]string          `json:"labels,omitempty" doc:"Its labels"`
	Ports      []PortBinding              `json:"ports,omitempty" doc:"The ports it publishes"`
	Networks   map[string]NetworkEndpoint `json:"networks,omitempty" doc:"Its addresses, by network"`
	// NetworkOf is the container whose network it uses, as a container
	// behind a VPN's does.
	NetworkOf string `json:"networkOf,omitempty" doc:"The container whose network it uses, by its name or ID"`
	// Privileged, Binds, CapAdd and Devices say what of the server it was
	// given, which TakesServer reads.
	Privileged bool     `json:"privileged,omitempty" doc:"Whether it runs with every privilege of the server"`
	Binds      []string `json:"binds,omitempty" doc:"The server's directories and files it mounts"`
	CapAdd     []string `json:"capAdd,omitempty" doc:"Capabilities it got beyond the default ones"`
	Devices    []string `json:"devices,omitempty" doc:"The server's devices it may use, by their paths on the server"`
}

// Running reports whether the container's processes run.
func (c ContainerInfo) Running() bool { return c.State == "running" || c.State == "restarting" }

// NetworkEndpoint is a container's place on a network.
type NetworkEndpoint struct {
	IPv4 string `json:"ipv4,omitempty" doc:"Its IPv4 address"`
	IPv6 string `json:"ipv6,omitempty" doc:"Its IPv6 address"`
	MAC  string `json:"mac,omitempty" doc:"Its MAC address"`
}

// ContainerNetworkSpec is a network as Racksail creates it in an engine.
type ContainerNetworkSpec struct {
	Name string `json:"name" doc:"The network's name"`
	// Driver is bridge, macvlan or ipvlan.
	Driver   string            `json:"driver" enum:"bridge,macvlan,ipvlan" doc:"How the network reaches others"`
	Subnets  []NetworkSubnet   `json:"subnets,omitempty" doc:"Its address ranges; the engine picks one when empty"`
	IPv6     bool              `json:"ipv6,omitempty" doc:"Whether containers get IPv6 addresses"`
	Internal bool              `json:"internal,omitempty" doc:"Whether it reaches nothing beyond its containers"`
	Options  map[string]string `json:"options,omitempty" doc:"Driver options, such as the parent interface of a macvlan network"`
	Labels   map[string]string `json:"labels,omitempty" doc:"Its labels"`
}

// NetworkSubnet is an address range of a network.
type NetworkSubnet struct {
	Subnet  string `json:"subnet" doc:"The range, such as 192.168.1.0/24"`
	Gateway string `json:"gateway,omitempty" doc:"Its gateway"`
	IPRange string `json:"ipRange,omitempty" doc:"The part of the range containers get addresses from"`
}

// networkDrivers are the drivers Racksail creates networks with.
var networkDrivers = []string{"bridge", "macvlan", "ipvlan"}

// Validate checks the name, the driver and the address ranges.
func (n ContainerNetworkSpec) Validate() error {
	var errs []error
	if !ValidContainerName(n.Name) || n.Name == "host" || n.Name == "none" || n.Name == "bridge" {
		errs = append(errs, fmt.Errorf("network name %q", n.Name))
	}
	if !slices.Contains(networkDrivers, n.Driver) {
		errs = append(errs, fmt.Errorf("network driver %q", n.Driver))
	}
	for _, s := range n.Subnets {
		p, err := netip.ParsePrefix(s.Subnet)
		if err != nil {
			errs = append(errs, fmt.Errorf("subnet %q", s.Subnet))
			continue
		}
		if s.Gateway != "" {
			if gw, err := netip.ParseAddr(s.Gateway); err != nil || !p.Contains(gw) {
				errs = append(errs, fmt.Errorf("gateway %q isn't in %s", s.Gateway, s.Subnet))
			}
		}
		if s.IPRange != "" {
			if r, err := netip.ParsePrefix(s.IPRange); err != nil || !p.Contains(r.Addr()) || r.Bits() < p.Bits() {
				errs = append(errs, fmt.Errorf("address range %q isn't in %s", s.IPRange, s.Subnet))
			}
		}
	}
	return invalid(errs)
}

// CreateBody renders the body of the engine API's network create call.
func (n ContainerNetworkSpec) CreateBody() ([]byte, error) {
	if err := n.Validate(); err != nil {
		return nil, err
	}
	type config struct {
		Subnet  string `json:"Subnet"`
		Gateway string `json:"Gateway,omitempty"`
		IPRange string `json:"IPRange,omitempty"`
	}
	type ipam struct {
		Driver string   `json:"Driver"`
		Config []config `json:"Config,omitempty"`
	}
	body := struct {
		Name       string            `json:"Name"`
		Driver     string            `json:"Driver"`
		EnableIPv6 bool              `json:"EnableIPv6,omitempty"`
		Internal   bool              `json:"Internal,omitempty"`
		IPAM       ipam              `json:"IPAM"`
		Options    map[string]string `json:"Options,omitempty"`
		Labels     map[string]string `json:"Labels,omitempty"`
	}{Name: n.Name, Driver: n.Driver, EnableIPv6: n.IPv6, Internal: n.Internal, IPAM: ipam{Driver: "default"}, Options: n.Options, Labels: n.Labels}
	for _, s := range n.Subnets {
		body.IPAM.Config = append(body.IPAM.Config, config(s))
	}
	return json.MarshalIndent(body, "", "  ")
}

// Matches reports whether a network an engine has is the one the spec
// describes, so it can be left as it is.
func (n ContainerNetworkSpec) Matches(info NetworkInfo) bool {
	if info.Driver != n.Driver || info.Internal != n.Internal || info.IPv6 != n.IPv6 {
		return false
	}
	for k, v := range n.Options {
		if info.Options[k] != v {
			return false
		}
	}
	if len(n.Subnets) == 0 {
		return true
	}
	have := map[string]bool{}
	for _, s := range info.Subnets {
		have[s.Subnet] = true
	}
	for _, s := range n.Subnets {
		if !have[s.Subnet] {
			return false
		}
	}
	return true
}

// NetworkInfo is a network as an engine reports it.
type NetworkInfo struct {
	ID         string            `json:"id" doc:"The network's ID"`
	Name       string            `json:"name" doc:"Its name"`
	Driver     string            `json:"driver" doc:"Its driver"`
	Subnets    []NetworkSubnet   `json:"subnets,omitempty" doc:"Its address ranges"`
	IPv6       bool              `json:"ipv6,omitempty" doc:"Whether it gives IPv6 addresses"`
	Internal   bool              `json:"internal,omitempty" doc:"Whether it reaches nothing beyond its containers"`
	Options    map[string]string `json:"options,omitempty" doc:"Its driver options"`
	Labels     map[string]string `json:"labels,omitempty" doc:"Its labels"`
	Containers []string          `json:"containers,omitempty" doc:"The containers on it, by name"`
}

// LogOptions narrow what Logs returns.
type LogOptions struct {
	// Tail is how many of the last lines; all of them when zero.
	Tail int
	// Since leaves out lines from before it.
	Since time.Time
}

// LogLine is one line a container wrote.
type LogLine struct {
	Time   time.Time `json:"time" doc:"When it was written"`
	Stream string    `json:"stream" enum:"stdout,stderr" doc:"stdout or stderr"`
	Text   string    `json:"text" doc:"The line, without its newline"`
}

// ContainerStats is what a container uses now.
type ContainerStats struct {
	Time             time.Time `json:"time" doc:"When it was measured"`
	CPUPercent       float64   `json:"cpuPercent" doc:"CPU used, as a percentage of one CPU"`
	MemoryBytes      int64     `json:"memoryBytes" doc:"Memory used, in bytes"`
	MemoryLimitBytes int64     `json:"memoryLimitBytes,omitempty" doc:"Memory it may use, in bytes"`
	NetRxBytes       int64     `json:"netRxBytes" doc:"Bytes received over its networks"`
	NetTxBytes       int64     `json:"netTxBytes" doc:"Bytes sent over its networks"`
	BlockReadBytes   int64     `json:"blockReadBytes" doc:"Bytes read from disks"`
	BlockWriteBytes  int64     `json:"blockWriteBytes" doc:"Bytes written to disks"`
	PIDs             int64     `json:"pids" doc:"How many processes run in it"`
}

// ExecSpec is a command to run in a container.
type ExecSpec struct {
	Cmd  []string
	User string
	Tty  bool
	Env  []string
	// Cols and Rows size its terminal.
	Cols, Rows uint16
}

// ExecSession is a command running in a container: writing sends its
// input, reading returns its output.
type ExecSession interface {
	io.ReadWriteCloser
	// Resize changes the size of its terminal.
	Resize(ctx context.Context, cols, rows uint16) error
	// ExitCode waits for the command to end and returns how it ended.
	ExitCode(ctx context.Context) (int, error)
}

// ImageRef is an image reference, split into its parts: registry, path,
// tag and digest.
type ImageRef struct {
	// Domain is the registry's host, with its port when it has one.
	Domain string
	// Path is the repository within the registry, such as library/nginx.
	Path   string
	Tag    string
	Digest string
}

// DockerHub is where images named without a registry come from.
const DockerHub = "docker.io"

var (
	refComponent  = `[a-z0-9]+(?:(?:[._]|__|[-]+)[a-z0-9]+)*`
	refPathRegexp = lazyregexp.New(`^` + refComponent + `(?:/` + refComponent + `)*$`)
	refDomain     = lazyregexp.New(`^(?:[a-zA-Z0-9](?:[a-zA-Z0-9-]*[a-zA-Z0-9])?)(?:\.(?:[a-zA-Z0-9](?:[a-zA-Z0-9-]*[a-zA-Z0-9])?))*(?::[0-9]{1,5})?$`)
	refTag        = lazyregexp.New(`^[\w][\w.-]{0,127}$`)
	refDigest     = lazyregexp.New(`^[a-z0-9]+(?:[.+_-][a-z0-9]+)*:[a-zA-Z0-9=_-]{32,}$`)
)

// ParseImageRef reads an image reference such as nginx, nginx:1.27,
// ghcr.io/home-assistant/home-assistant:stable or
// nginx@sha256:<digest>, the way engines do: a first part with a dot or a
// colon, or localhost, is the registry, and images without one come from
// Docker Hub.
func ParseImageRef(s string) (ImageRef, error) {
	if s == "" || len(s) > 512 || strings.ContainsAny(s, " \t\n\x00") {
		return ImageRef{}, fmt.Errorf("image reference %q: %w", s, ErrInvalid)
	}
	var r ImageRef
	rest := s
	if name, digest, ok := strings.Cut(rest, "@"); ok {
		if !refDigest.MatchString(digest) {
			return ImageRef{}, fmt.Errorf("image reference %q has the digest %q: %w", s, digest, ErrInvalid)
		}
		r.Digest, rest = digest, name
	}
	// A tag follows the last colon that comes after the last slash.
	if i := strings.LastIndexByte(rest, ':'); i > strings.LastIndexByte(rest, '/') {
		r.Tag, rest = rest[i+1:], rest[:i]
		if !refTag.MatchString(r.Tag) {
			return ImageRef{}, fmt.Errorf("image reference %q has the tag %q: %w", s, r.Tag, ErrInvalid)
		}
	}
	first, remainder, hasSlash := strings.Cut(rest, "/")
	if hasSlash && (strings.ContainsAny(first, ".:") || first == "localhost") {
		if !refDomain.MatchString(first) {
			return ImageRef{}, fmt.Errorf("image reference %q has the registry %q: %w", s, first, ErrInvalid)
		}
		r.Domain, r.Path = first, remainder
	} else {
		r.Domain, r.Path = DockerHub, rest
	}
	if r.Domain == "index.docker.io" {
		r.Domain = DockerHub
	}
	if r.Domain == DockerHub && !strings.Contains(r.Path, "/") {
		r.Path = "library/" + r.Path
	}
	if !refPathRegexp.MatchString(r.Path) || len(r.Domain)+len(r.Path) > 255 {
		return ImageRef{}, fmt.Errorf("image reference %q: the repository must be lowercase letters, digits and separators: %w", s, ErrInvalid)
	}
	if r.Tag == "" && r.Digest == "" {
		r.Tag = "latest"
	}
	return r, nil
}

// Repository is the registry and the path, such as
// docker.io/library/nginx.
func (r ImageRef) Repository() string { return r.Domain + "/" + r.Path }

// String writes the reference in full: registry, path, tag and digest.
func (r ImageRef) String() string {
	s := r.Repository()
	if r.Tag != "" {
		s += ":" + r.Tag
	}
	if r.Digest != "" {
		s += "@" + r.Digest
	}
	return s
}

// Tagged is the reference by its tag alone, without a digest.
func (r ImageRef) Tagged() string {
	tag := r.Tag
	if tag == "" {
		tag = "latest"
	}
	return r.Repository() + ":" + tag
}

// WithDigest is the reference to an image of the repository by digest.
func (r ImageRef) WithDigest(digest string) string { return r.Repository() + "@" + digest }

// Familiar writes the reference the short way people do: without Docker
// Hub's registry and library/, and without a latest tag.
func (r ImageRef) Familiar() string {
	s := r.Repository()
	if r.Domain == DockerHub {
		s = strings.TrimPrefix(r.Path, "library/")
	}
	if r.Tag != "" && (r.Tag != "latest" || r.Digest != "") {
		s += ":" + r.Tag
	}
	if r.Digest != "" {
		s += "@" + r.Digest
	}
	return s
}

// SortedLabels returns label keys in order, for rendering that must not
// depend on map order.
func SortedLabels(labels map[string]string) []string {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
