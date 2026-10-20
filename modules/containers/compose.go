package containers

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"go.yaml.in/yaml/v3"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Project is a compose file as a stack runs it: its services in the order
// they start, the networks and named volumes they use, and what the file
// asks for that a stack does without.
type Project struct {
	Services []ComposeService `json:"services"`
	Networks []ComposeNetwork `json:"networks,omitempty"`
	Volumes  []string         `json:"volumes,omitempty"`
	Warnings []string         `json:"warnings,omitempty"`
}

// ComposeService is one service of a compose file.
type ComposeService struct {
	Name       string            `json:"name"`
	Image      string            `json:"image"`
	Command    []string          `json:"command,omitempty"`
	Entrypoint []string          `json:"entrypoint,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	Ports      []ComposePort     `json:"ports,omitempty"`
	Mounts     []ComposeMount    `json:"mounts,omitempty"`
	// NetworkMode is host, none or service:<name>, for the network of
	// another of the stack's services; the service joins Networks otherwise.
	NetworkMode string              `json:"networkMode,omitempty"`
	Networks    []ComposeAttachment `json:"networks,omitempty"`
	DependsOn   []string            `json:"dependsOn,omitempty"`
	Restart     string              `json:"restart,omitempty"`
	MaxRetries  int                 `json:"maxRetries,omitempty"`
	Health      *system.HealthCheck `json:"health,omitempty"`
	NanoCPUs    int64               `json:"nanoCpus,omitempty"`
	Memory      int64               `json:"memory,omitempty"`
	MemoryRes   int64               `json:"memoryReservation,omitempty"`
	Pids        int64               `json:"pids,omitempty"`
	ShmSize     int64               `json:"shmSize,omitempty"`
	Privileged  bool                `json:"privileged,omitempty"`
	CapAdd      []string            `json:"capAdd,omitempty"`
	CapDrop     []string            `json:"capDrop,omitempty"`
	Devices     []string            `json:"devices,omitempty"`
	GroupAdd    []string            `json:"groupAdd,omitempty"`
	User        string              `json:"user,omitempty"`
	WorkingDir  string              `json:"workingDir,omitempty"`
	Hostname    string              `json:"hostname,omitempty"`
	Labels      map[string]string   `json:"labels,omitempty"`
	DNS         []string            `json:"dns,omitempty"`
	ExtraHosts  []string            `json:"extraHosts,omitempty"`
	Sysctls     map[string]string   `json:"sysctls,omitempty"`
	Init        bool                `json:"init,omitempty"`
	ReadOnly    bool                `json:"readOnly,omitempty"`
	StopSignal  string              `json:"stopSignal,omitempty"`
	StopTimeout int                 `json:"stopTimeout,omitempty"`
	Tty         bool                `json:"tty,omitempty"`
	StdinOpen   bool                `json:"stdinOpen,omitempty"`
	HostPID     bool                `json:"hostPid,omitempty"`
	// EnvFiles are read in order, below what Env sets.
	EnvFiles []ComposeEnvFile `json:"envFiles,omitempty"`
}

// ComposePort is a port a service publishes.
type ComposePort struct {
	HostIP    string `json:"hostIp,omitempty"`
	Host      uint16 `json:"host"`
	Container uint16 `json:"container"`
	Protocol  string `json:"protocol"`
}

// Mount types of compose files.
const (
	MountBind   = "bind"
	MountVolume = "volume"
	MountTmpfs  = "tmpfs"
)

// ComposeMount is something a service mounts: a named volume, a directory
// relative to the stack's data directory or of the server, or a tmpfs.
type ComposeMount struct {
	Type string `json:"type"`
	// Source is a named volume's name, a path relative to the stack's data
	// directory (starting with ./), or an absolute path.
	Source   string `json:"source,omitempty"`
	Target   string `json:"target"`
	ReadOnly bool   `json:"readOnly,omitempty"`
	Size     int64  `json:"size,omitempty"`
	// File is a single file of the stack's directory, as secrets and
	// configs are, rather than a directory.
	File bool `json:"file,omitempty"`
	// Content is what the stack writes to the file first, for secrets and
	// configs that come from the compose file or the stack's variables.
	// It is never shown.
	Content *string `json:"-"`
}

// ComposeAttachment is a network a service joins.
type ComposeAttachment struct {
	Network string   `json:"network"`
	Aliases []string `json:"aliases,omitempty"`
	IPv4    string   `json:"ipv4,omitempty"`
	IPv6    string   `json:"ipv6,omitempty"`
}

// ComposeNetwork is a network of a compose file.
type ComposeNetwork struct {
	Name     string                 `json:"name"`
	Driver   string                 `json:"driver"`
	Subnets  []system.NetworkSubnet `json:"subnets,omitempty"`
	IPv6     bool                   `json:"ipv6,omitempty"`
	Internal bool                   `json:"internal,omitempty"`
	Options  map[string]string      `json:"options,omitempty"`
	// External names a network that is there already, made outside the
	// stack, such as one of Racksail's container networks.
	External string `json:"external,omitempty"`
}

// Bounds on what a compose file may hold.
const (
	maxComposeServices = 64
	maxComposePorts    = 256
)

// errCompose is a compose file that can't be used.
type errCompose struct{ reason string }

func (e errCompose) Error() string { return e.reason }

func composeErr(format string, args ...any) error {
	return errCompose{reason: fmt.Sprintf(format, args...)}
}

var (
	serviceNamePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,62}$`)
	envNamePattern     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,127}$`)
	capPattern         = regexp.MustCompile(`^(CAP_)?[A-Z][A-Z_]{1,31}$`)
	signalPattern      = regexp.MustCompile(`^(SIG)?[A-Z0-9]{2,10}$`)
)

// ParseCompose reads a compose file, with ${...} replaced from vars, the
// way docker compose reads one, and turns it into what a stack runs.
// Features a stack can't honour are errors, such as building images or
// secrets kept in files next to the compose file; features it does without
// are warnings.
func ParseCompose(data []byte, vars map[string]string) (*Project, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, composeErr("it is empty")
	}
	if len(data) > 256<<10 {
		return nil, composeErr("it is larger than 256 KB")
	}
	var doc yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&doc); err != nil {
		return nil, composeErr("it isn't valid YAML: %s", yamlMessage(err))
	}
	var top map[string]any
	if err := doc.Decode(&top); err != nil {
		return nil, composeErr("its top level must be a mapping: %s", yamlMessage(err))
	}
	p := &Project{}
	in := &interpolator{vars: vars, p: p}
	tree, err := in.walk(top, "")
	if err != nil {
		return nil, err
	}
	top = tree.(map[string]any)
	for _, key := range sortedKeys(top) {
		switch {
		case key == "services", key == "networks", key == "volumes", key == "version", key == "name", strings.HasPrefix(key, "x-"):
		case key == "secrets" || key == "configs":
		default:
			return nil, composeErr("it has a top-level %s, which isn't part of the compose specification", key)
		}
	}
	services, ok := top["services"].(map[string]any)
	if !ok || len(services) == 0 {
		return nil, composeErr("it has no services")
	}
	if len(services) > maxComposeServices {
		return nil, composeErr("it has %d services; a stack runs at most %d", len(services), maxComposeServices)
	}
	if err := resolveExtends(services); err != nil {
		return nil, err
	}
	files := map[string]map[string]fileObject{}
	for _, kind := range []string{"secrets", "configs"} {
		if files[kind], err = parseFileObjects(top[kind], kind, vars); err != nil {
			return nil, err
		}
	}
	networks, err := parseNetworks(top["networks"])
	if err != nil {
		return nil, err
	}
	volumes, err := parseVolumes(top["volumes"])
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	for _, n := range networks {
		known[n.Name] = true
	}
	usesDefault := false
	ports := 0
	for _, name := range sortedKeys(services) {
		raw, ok := services[name].(map[string]any)
		if !ok {
			return nil, composeErr("the service %s must be a mapping", name)
		}
		if !serviceNamePattern.MatchString(name) {
			return nil, composeErr("%q can't be a service's name: use letters, digits, dots, dashes and underscores", name)
		}
		svc, skip, err := parseService(name, raw, volumes, files, p)
		if err != nil {
			return nil, err
		}
		if skip {
			continue
		}
		for _, att := range svc.Networks {
			if att.Network == "default" {
				usesDefault = true
				continue
			}
			if !known[att.Network] {
				return nil, composeErr("the service %s joins the network %s, which the file doesn't define", name, att.Network)
			}
		}
		ports += len(svc.Ports)
		p.Services = append(p.Services, svc)
	}
	if len(p.Services) == 0 {
		return nil, composeErr("every service is in a profile, so nothing would run")
	}
	for i, svc := range p.Services {
		other, ok := svc.sharedNetwork()
		if !ok {
			continue
		}
		if !slices.ContainsFunc(p.Services, func(o ComposeService) bool { return o.Name == other }) {
			return nil, composeErr("the service %s shares the network of %s, which the file doesn't run", svc.Name, other)
		}
		// The service starts once the one whose network it shares runs.
		if !slices.Contains(svc.DependsOn, other) {
			p.Services[i].DependsOn = append(p.Services[i].DependsOn, other)
			slices.Sort(p.Services[i].DependsOn)
		}
	}
	if ports > maxComposePorts {
		return nil, composeErr("it publishes %d ports; a stack publishes at most %d", ports, maxComposePorts)
	}
	if usesDefault && !known["default"] {
		networks = append(networks, ComposeNetwork{Name: "default", Driver: "bridge"})
	}
	sort.Slice(networks, func(i, j int) bool { return networks[i].Name < networks[j].Name })
	p.Networks = networks
	for name := range volumes {
		p.Volumes = append(p.Volumes, name)
	}
	sort.Strings(p.Volumes)
	if err := p.order(); err != nil {
		return nil, err
	}
	slices.Sort(p.Warnings)
	p.Warnings = slices.Compact(p.Warnings)
	return p, nil
}

// yamlMessage is the parser's message without its prefix.
func yamlMessage(err error) string {
	return strings.TrimPrefix(err.Error(), "yaml: ")
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// order puts services after those they depend on, and refuses services
// that depend on ones that don't exist or on themselves in a circle.
func (p *Project) order() error {
	byName := map[string]ComposeService{}
	for _, s := range p.Services {
		byName[s.Name] = s
	}
	var out []ComposeService
	state := map[string]int{}
	var visit func(name string, path []string) error
	visit = func(name string, path []string) error {
		switch state[name] {
		case 1:
			return composeErr("the services depend on each other in a circle: %s", strings.Join(append(path, name), " → "))
		case 2:
			return nil
		}
		state[name] = 1
		s := byName[name]
		for _, dep := range s.DependsOn {
			if _, ok := byName[dep]; !ok {
				return composeErr("the service %s depends on %s, which the file doesn't define or which is in a profile", name, dep)
			}
			if err := visit(dep, append(path, name)); err != nil {
				return err
			}
		}
		state[name] = 2
		out = append(out, s)
		return nil
	}
	for _, s := range p.Services {
		if err := visit(s.Name, nil); err != nil {
			return err
		}
	}
	p.Services = out
	return nil
}

// Service returns a service by name.
func (p *Project) Service(name string) (ComposeService, bool) {
	i := slices.IndexFunc(p.Services, func(s ComposeService) bool { return s.Name == name })
	if i < 0 {
		return ComposeService{}, false
	}
	return p.Services[i], true
}

// interpolator replaces ${...} in every string value of a compose file.
type interpolator struct {
	vars map[string]string
	p    *Project
	// unset are the variables warned of already.
	unset map[string]bool
}

func (in *interpolator) walk(v any, where string) (any, error) {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			next, err := in.walk(val, where+"."+k)
			if err != nil {
				return nil, err
			}
			out[k] = next
		}
		return out, nil
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			next, err := in.walk(val, fmt.Sprintf("%s[%d]", where, i))
			if err != nil {
				return nil, err
			}
			out[i] = next
		}
		return out, nil
	case string:
		return in.expand(t, where)
	}
	return v, nil
}

// maxNesting bounds how deep substitutions nest in one another's
// defaults; compose files need a few levels at most.
const maxNesting = 32

// expand replaces $NAME, ${NAME}, ${NAME:-default}, ${NAME-default},
// ${NAME:?message}, ${NAME?message}, ${NAME:+other} and ${NAME+other},
// and $$ with $. It reads the string once, nested defaults included, so a
// file costs time in proportion to its length however its defaults nest.
func (in *interpolator) expand(s, where string) (string, error) {
	if !strings.Contains(s, "$") {
		return s, nil
	}
	var b strings.Builder
	if _, err := in.scan(s, 0, 0, &b, where); err != nil {
		return "", err
	}
	return b.String(), nil
}

// scan expands s from i into b: to its end at depth 0, and in a default
// up to the brace that closes its substitution, whose index it returns.
// Braces in between count as compose counts them, so a default may hold
// {...}. A nil b only finds the end, for defaults that aren't used.
func (in *interpolator) scan(s string, i, depth int, b *strings.Builder, where string) (int, error) {
	write := func(t string) {
		if b != nil {
			b.WriteString(t)
		}
	}
	braces := 0
	for i < len(s) {
		c := s[i]
		switch {
		case c == '{' && depth > 0:
			braces++
			write("{")
			i++
		case c == '}' && depth > 0:
			if braces == 0 {
				return i, nil
			}
			braces--
			write("}")
			i++
		case c != '$' || i+1 >= len(s):
			write(s[i : i+1])
			i++
		case s[i+1] == '$':
			write("$")
			i += 2
		case s[i+1] == '{':
			end, err := in.braced(s, i+2, depth+1, b, where)
			if err != nil {
				return 0, err
			}
			i = end + 1
		case s[i+1] == '_' || unicode.IsLetter(rune(s[i+1])):
			j := i + 1
			for j < len(s) && (s[j] == '_' || unicode.IsLetter(rune(s[j])) || unicode.IsDigit(rune(s[j]))) {
				j++
			}
			if b != nil {
				b.WriteString(in.lookup(s[i+1 : j]))
			}
			i = j
		default:
			write("$")
			i++
		}
	}
	if depth > 0 {
		return 0, composeErr("%s has a ${ without its }", strings.TrimPrefix(where, "."))
	}
	return i, nil
}

// braced expands the substitution whose name starts at start into b, and
// returns the index of the brace that closes it. Its default is read once:
// expanded when it is used, as compose does, and only skipped over when
// it isn't, as it is when b is nil.
func (in *interpolator) braced(s string, start, depth int, b *strings.Builder, where string) (int, error) {
	at := strings.TrimPrefix(where, ".")
	if depth > maxNesting {
		return 0, composeErr("%s nests substitutions more than %d deep", at, maxNesting)
	}
	i := start
	for i < len(s) && !strings.ContainsRune(":-?+}", rune(s[i])) {
		i++
	}
	if i >= len(s) {
		return 0, composeErr("%s has a ${ without its }", at)
	}
	name, op := s[start:i], ""
	if s[i] != '}' {
		op = s[i : i+1]
		if s[i] == ':' && i+1 < len(s) && strings.ContainsRune("-?+", rune(s[i+1])) {
			op = s[i : i+2]
		}
		i += len(op)
	}
	end := func() (int, error) {
		if op == "" {
			return i, nil
		}
		return in.scan(s, i, depth, nil, where)
	}
	if b == nil {
		return end()
	}
	known := op == "" || op == ":-" || op == "-" || op == ":?" || op == "?" || op == ":+" || op == "+"
	if !envNamePattern.MatchString(name) || !known {
		e, err := end()
		if err != nil {
			return 0, err
		}
		if !known {
			return 0, composeErr("${%s} in %s isn't a substitution compose knows", s[start:e], at)
		}
		return 0, composeErr("${%s} in %s isn't a variable", s[start:e], at)
	}
	value, set := in.vars[name]
	useArg := false
	switch op {
	case "":
		b.WriteString(in.lookup(name))
		return i, nil
	case ":-":
		useArg = value == ""
	case "-":
		useArg = !set
	case ":?", "?":
		if value == "" && (op == ":?" || !set) {
			e, err := end()
			if err != nil {
				return 0, err
			}
			return 0, composeErr("%s needs the variable %s: %s", at, name, s[i:e])
		}
	case ":+":
		useArg, value = value != "", ""
	case "+":
		useArg, value = set, ""
	}
	if useArg {
		return in.scan(s, i, depth, b, where)
	}
	b.WriteString(value)
	return end()
}

func (in *interpolator) lookup(name string) string {
	v, ok := in.vars[name]
	if !ok && !in.unset[name] {
		if in.unset == nil {
			in.unset = map[string]bool{}
		}
		in.unset[name] = true
		in.p.Warnings = append(in.p.Warnings, fmt.Sprintf("the variable %s isn't set, so it is empty", name))
	}
	return v
}

// Service keys a stack honours, and those it does without.
var (
	ignoredServiceKeys = map[string]string{
		"container_name":      "containers are named after the stack and the service",
		"platform":            "images are pulled for the server's own architecture",
		"pull_policy":         "images are pulled when the stack is created or updated",
		"logging":             "the engine keeps every container's output the same way",
		"cpu_shares":          "CPU is limited with cpus",
		"cpuset":              "CPU is limited with cpus",
		"cpu_quota":           "CPU is limited with cpus",
		"cpu_period":          "CPU is limited with cpus",
		"memswap_limit":       "memory is limited with mem_limit",
		"mac_address":         "the engine gives each container its own MAC address",
		"ulimits":             "the engine's defaults apply",
		"security_opt":        "containers keep the engine's security profile",
		"cgroup_parent":       "Racksail chooses where containers run",
		"userns_mode":         "Racksail chooses the user namespaces",
		"external_links":      "services reach containers of other stacks through shared networks",
		"gpus":                "GPUs are given through /dev/dri in devices",
		"runtime":             "containers run with the engine's own runtime",
		"domainname":          "containers keep the engine's domain",
		"oom_score_adj":       "the kernel's defaults apply",
		"storage_opt":         "the engine's storage settings apply",
		"isolation":           "only Linux containers run",
		"blkio_config":        "disk use isn't limited per container",
		"device_cgroup_rules": "devices are given whole in devices",
		"annotations":         "labels carry what containers need to know",
		"attach":              "output is always kept",
		"develop":             "it is for development tools",
	}
)

func parseService(name string, raw map[string]any, volumes map[string]composeVolume, files map[string]map[string]fileObject, p *Project) (ComposeService, bool, error) {
	s := ComposeService{Name: name, Env: map[string]string{}}
	warn := func(format string, args ...any) {
		p.Warnings = append(p.Warnings, fmt.Sprintf("%s: ", name)+fmt.Sprintf(format, args...))
	}
	if profiles, ok := raw["profiles"]; ok && profiles != nil {
		warn("it is in a profile, so it doesn't run")
		return s, true, nil
	}
	image, _ := raw["image"].(string)
	if _, build := raw["build"]; build {
		if image == "" {
			return s, false, composeErr("the service %s builds its image, which stacks can't; give it an image to pull", name)
		}
		warn("its build is left out and the image is pulled")
	}
	if image == "" {
		return s, false, composeErr("the service %s has no image", name)
	}
	if _, err := system.ParseImageRef(image); err != nil {
		return s, false, composeErr("the image of %s, %s, isn't an image reference", name, image)
	}
	s.Image = image
	var err error
	for _, key := range sortedKeys(raw) {
		v := raw[key]
		switch key {
		case "image", "build", "profiles", "expose", "links", "stop_grace_period":
		case "command":
			if s.Command, err = commandWords(v); err != nil {
				return s, false, composeErr("the command of %s: %s", name, err)
			}
		case "entrypoint":
			if s.Entrypoint, err = commandWords(v); err != nil {
				return s, false, composeErr("the entrypoint of %s: %s", name, err)
			}
		case "environment":
			env, err := stringMap(v, true)
			if err != nil {
				return s, false, composeErr("the environment of %s: %s", name, err)
			}
			for k, val := range env {
				if !envNamePattern.MatchString(k) {
					return s, false, composeErr("%q in the environment of %s isn't a variable's name", k, name)
				}
				s.Env[k] = val
			}
		case "env_file":
			if s.EnvFiles, err = parseEnvFiles(v); err != nil {
				return s, false, composeErr("env_file of %s: %s", name, err)
			}
		case "ports":
			list, ok := v.([]any)
			if !ok {
				return s, false, composeErr("the ports of %s must be a list", name)
			}
			for _, item := range list {
				ports, err := parsePort(item)
				if err != nil {
					return s, false, composeErr("a port of %s: %s", name, err)
				}
				for _, pt := range ports {
					if pt.Host == 0 {
						warn("port %d/%s is only reachable from other containers; give it a host port to publish it", pt.Container, pt.Protocol)
						continue
					}
					s.Ports = append(s.Ports, pt)
				}
			}
		case "volumes":
			list, ok := v.([]any)
			if !ok {
				return s, false, composeErr("the volumes of %s must be a list", name)
			}
			for _, item := range list {
				m, err := parseMount(item, volumes)
				if err != nil {
					return s, false, composeErr("a volume of %s: %s", name, err)
				}
				s.Mounts = append(s.Mounts, m)
			}
		case "tmpfs":
			for _, t := range stringList(v) {
				target, opts, _ := strings.Cut(t, ":")
				m := ComposeMount{Type: MountTmpfs, Target: path.Clean(target)}
				// Of the mount options, only the size matters to a tmpfs here.
				for _, o := range strings.Split(opts, ",") {
					if size, ok := strings.CutPrefix(strings.TrimSpace(o), "size="); ok {
						n, err := byteSize(size)
						if err != nil {
							return s, false, composeErr("the tmpfs %s of %s has the size %q", target, name, size)
						}
						m.Size = n
					}
				}
				s.Mounts = append(s.Mounts, m)
			}
		case "network_mode":
			mode, _ := v.(string)
			switch {
			case mode == "host" || mode == "none":
				s.NetworkMode = mode
			case mode == "bridge" || mode == "":
			case strings.HasPrefix(mode, "service:") && serviceNamePattern.MatchString(strings.TrimPrefix(mode, "service:")):
				if strings.TrimPrefix(mode, "service:") == name {
					return s, false, composeErr("the service %s can't share its own network", name)
				}
				s.NetworkMode = mode
			default:
				return s, false, composeErr("the service %s has network_mode %s; stacks run services on host, none, networks or the network of another of their services", name, mode)
			}
		case "networks":
			atts, err := parseAttachments(v)
			if err != nil {
				return s, false, composeErr("the networks of %s: %s", name, err)
			}
			s.Networks = atts
		case "depends_on":
			s.DependsOn = dependencies(v)
		case "restart":
			r, _ := v.(string)
			policy, retries, ok := restartPolicy(r)
			if !ok {
				return s, false, composeErr("the service %s restarts %q; use no, always, unless-stopped or on-failure", name, r)
			}
			s.Restart, s.MaxRetries = policy, retries
		case "healthcheck":
			h, err := parseHealth(v)
			if err != nil {
				return s, false, composeErr("the health check of %s: %s", name, err)
			}
			s.Health = h
		case "deploy":
			if err := parseDeploy(v, &s, warn); err != nil {
				return s, false, composeErr("deploy of %s: %s", name, err)
			}
		case "cpus":
			cpus, err := number(v)
			if err != nil || cpus < 0 {
				return s, false, composeErr("cpus of %s isn't a number of CPUs", name)
			}
			s.NanoCPUs = int64(cpus * 1e9)
		case "mem_limit", "mem_reservation", "shm_size":
			size, err := byteSize(v)
			if err != nil {
				return s, false, composeErr("%s of %s: %s", key, name, err)
			}
			switch key {
			case "mem_limit":
				s.Memory = size
			case "mem_reservation":
				s.MemoryRes = size
			default:
				s.ShmSize = size
			}
		case "pids_limit":
			n, err := number(v)
			if err != nil || n < -1 {
				return s, false, composeErr("pids_limit of %s isn't a number", name)
			}
			s.Pids = int64(n)
		case "privileged":
			s.Privileged = truth(v)
		case "cap_add", "cap_drop":
			for _, c := range stringList(v) {
				c = strings.TrimPrefix(strings.ToUpper(c), "CAP_")
				if c != "ALL" && !capPattern.MatchString(c) {
					return s, false, composeErr("%q in %s of %s isn't a capability", c, key, name)
				}
				if key == "cap_add" {
					s.CapAdd = append(s.CapAdd, c)
				} else {
					s.CapDrop = append(s.CapDrop, c)
				}
			}
		case "devices":
			for _, d := range stringList(v) {
				host, rest, _ := strings.Cut(d, ":")
				container, _, _ := strings.Cut(rest, ":")
				if container != "" && container != host {
					return s, false, composeErr("the device %s of %s must keep its path in the container", host, name)
				}
				s.Devices = append(s.Devices, path.Clean(host))
			}
		case "group_add":
			s.GroupAdd = stringList(v)
		case "user":
			s.User = scalar(v)
		case "working_dir":
			s.WorkingDir = scalar(v)
		case "hostname":
			s.Hostname = scalar(v)
		case "labels":
			if s.Labels, err = stringMap(v, false); err != nil {
				return s, false, composeErr("the labels of %s: %s", name, err)
			}
		case "dns":
			s.DNS = stringList(v)
		case "extra_hosts":
			hosts, err := extraHosts(v)
			if err != nil {
				return s, false, composeErr("extra_hosts of %s: %s", name, err)
			}
			s.ExtraHosts = hosts
		case "sysctls":
			if s.Sysctls, err = stringMap(v, false); err != nil {
				return s, false, composeErr("sysctls of %s: %s", name, err)
			}
		case "init":
			s.Init = truth(v)
		case "read_only":
			s.ReadOnly = truth(v)
		case "stop_signal":
			s.StopSignal = strings.ToUpper(scalar(v))
			if !signalPattern.MatchString(s.StopSignal) {
				return s, false, composeErr("stop_signal of %s isn't a signal", name)
			}
		case "tty":
			s.Tty = truth(v)
		case "stdin_open":
			s.StdinOpen = truth(v)
		case "pid":
			if scalar(v) == "host" {
				s.HostPID = true
			}
		case "ipc":
			if scalar(v) == "host" {
				return s, false, composeErr("the service %s shares the server's IPC namespace, which stacks don't allow", name)
			}
		case "secrets", "configs":
			mounts, err := fileMounts(v, key, files[key], warn)
			if err != nil {
				return s, false, composeErr("the %s of %s: %s", key, name, err)
			}
			s.Mounts = append(s.Mounts, mounts...)
		case "scale":
			if n, _ := number(v); n > 1 {
				warn("it runs as one container, not %v", v)
			}
		default:
			if strings.HasPrefix(key, "x-") {
				continue
			}
			if why, ok := ignoredServiceKeys[key]; ok {
				warn("%s is left out: %s", key, why)
				continue
			}
			return s, false, composeErr("the service %s has %s, which isn't part of the compose specification", name, key)
		}
	}
	if grace, ok := raw["stop_grace_period"]; ok {
		d, err := composeDuration(grace)
		if err != nil {
			return s, false, composeErr("stop_grace_period of %s: %s", name, err)
		}
		s.StopTimeout = int(d / time.Second)
	}
	if s.NetworkMode == "" && len(s.Networks) == 0 {
		s.Networks = []ComposeAttachment{{Network: "default"}}
	}
	if s.NetworkMode != "" && len(s.Networks) > 0 {
		return s, false, composeErr("the service %s has network_mode %s and networks; it can have only one of them", name, s.NetworkMode)
	}
	if other, ok := s.sharedNetwork(); ok && (len(s.Ports) > 0 || s.Hostname != "" || len(s.DNS) > 0 || len(s.ExtraHosts) > 0) {
		return s, false, composeErr("the service %s shares the network of %s, which publishes its ports and has its names; move them to %s", name, other, other)
	}
	if len(s.Env) == 0 {
		s.Env = nil
	}
	targets := map[string]bool{}
	for _, m := range s.Mounts {
		if targets[m.Target] {
			return s, false, composeErr("the service %s mounts two things at %s", name, m.Target)
		}
		targets[m.Target] = true
	}
	return s, false, nil
}

func scalar(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case nil:
		return ""
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	}
	return fmt.Sprint(v)
}

func truth(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case string:
		b, _ := strconv.ParseBool(t)
		return b
	}
	return false
}

func number(v any) (float64, error) {
	switch t := v.(type) {
	case int:
		return float64(t), nil
	case float64:
		if math.IsNaN(t) || math.IsInf(t, 0) {
			return 0, errors.New("not a number")
		}
		return t, nil
	case string:
		return strconv.ParseFloat(strings.TrimSpace(t), 64)
	}
	return 0, fmt.Errorf("%v isn't a number", v)
}

func stringList(v any) []string {
	switch t := v.(type) {
	case string:
		return []string{t}
	case []any:
		out := make([]string, 0, len(t))
		for _, item := range t {
			out = append(out, scalar(item))
		}
		return out
	}
	return nil
}

// stringMap reads the two ways compose writes a mapping of strings: a
// mapping, or a list of key=value. withEmpty keeps keys without values,
// as environments do.
func stringMap(v any, withEmpty bool) (map[string]string, error) {
	out := map[string]string{}
	switch t := v.(type) {
	case nil:
	case map[string]any:
		for k, val := range t {
			if val == nil && !withEmpty {
				continue
			}
			out[k] = scalar(val)
		}
	case []any:
		for _, item := range t {
			s := scalar(item)
			k, val, ok := strings.Cut(s, "=")
			if !ok && !withEmpty {
				return nil, fmt.Errorf("%q isn't key=value", s)
			}
			out[k] = val
		}
	default:
		return nil, errors.New("it must be a mapping or a list")
	}
	return out, nil
}

// commandWords reads a command: a list as it is, or a string split the
// way a shell would, which compose does.
func commandWords(v any) ([]string, error) {
	switch t := v.(type) {
	case nil:
		return nil, nil
	case []any:
		return stringList(t), nil
	case string:
		return shellWords(t)
	}
	return nil, errors.New("it must be a string or a list")
}

// shellWords splits a line into words as a POSIX shell does, with quotes
// and backslashes, but without expanding anything.
func shellWords(s string) ([]string, error) {
	var words []string
	var cur strings.Builder
	inWord := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\' && i+1 < len(s):
			i++
			cur.WriteByte(s[i])
			inWord = true
		case c == '\'':
			end := strings.IndexByte(s[i+1:], '\'')
			if end < 0 {
				return nil, errors.New("a quote isn't closed")
			}
			cur.WriteString(s[i+1 : i+1+end])
			i += end + 1
			inWord = true
		case c == '"':
			i++
			for ; i < len(s) && s[i] != '"'; i++ {
				if s[i] == '\\' && i+1 < len(s) && strings.IndexByte(`"\$`+"`", s[i+1]) >= 0 {
					i++
				}
				cur.WriteByte(s[i])
			}
			if i >= len(s) {
				return nil, errors.New("a quote isn't closed")
			}
			inWord = true
		case c == ' ' || c == '\t' || c == '\n':
			if inWord {
				words = append(words, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteByte(c)
			inWord = true
		}
	}
	if inWord {
		words = append(words, cur.String())
	}
	return words, nil
}

// parsePort reads a port in compose's short syntax, such as
// 127.0.0.1:8080:80/tcp or 1000-1010:1000-1010, or its long syntax.
func parsePort(v any) ([]ComposePort, error) {
	if m, ok := v.(map[string]any); ok {
		pt := ComposePort{HostIP: scalar(m["host_ip"]), Protocol: "tcp"}
		if p := scalar(m["protocol"]); p != "" {
			pt.Protocol = p
		}
		target, err := portNumber(scalar(m["target"]))
		if err != nil {
			return nil, err
		}
		pt.Container = target
		if pub := scalar(m["published"]); pub != "" {
			if pt.Host, err = portNumber(pub); err != nil {
				return nil, err
			}
		}
		if pt.Protocol != "tcp" && pt.Protocol != "udp" {
			return nil, fmt.Errorf("protocol %q", pt.Protocol)
		}
		return []ComposePort{pt}, nil
	}
	s := scalar(v)
	proto := "tcp"
	if spec, p, ok := strings.Cut(s, "/"); ok {
		s, proto = spec, p
	}
	if proto != "tcp" && proto != "udp" {
		return nil, fmt.Errorf("protocol %q", proto)
	}
	ip := ""
	if strings.HasPrefix(s, "[") {
		end := strings.Index(s, "]:")
		if end < 0 {
			return nil, fmt.Errorf("%q", v)
		}
		ip, s = s[1:end], s[end+2:]
	}
	parts := strings.Split(s, ":")
	var host, container string
	switch len(parts) {
	case 1:
		container = parts[0]
	case 2:
		host, container = parts[0], parts[1]
	case 3:
		ip, host, container = parts[0], parts[1], parts[2]
	default:
		return nil, fmt.Errorf("%q isn't a port", v)
	}
	if ip != "" {
		if _, err := netip.ParseAddr(ip); err != nil {
			return nil, fmt.Errorf("%q isn't an address", ip)
		}
	}
	cFrom, cTo, err := portRange(container)
	if err != nil {
		return nil, err
	}
	var hFrom, hTo uint16
	if host != "" {
		if hFrom, hTo, err = portRange(host); err != nil {
			return nil, err
		}
		if hTo-hFrom != cTo-cFrom {
			return nil, fmt.Errorf("%q maps ranges of different lengths", v)
		}
	}
	var out []ComposePort
	for i := 0; i <= int(cTo-cFrom); i++ {
		pt := ComposePort{HostIP: ip, Container: cFrom + uint16(i), Protocol: proto}
		if host != "" {
			pt.Host = hFrom + uint16(i)
		}
		out = append(out, pt)
		if len(out) > maxComposePorts {
			return nil, fmt.Errorf("%q is too large a range", v)
		}
	}
	return out, nil
}

func portNumber(s string) (uint16, error) {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n < 1 || n > 65535 {
		return 0, fmt.Errorf("%q isn't a port", s)
	}
	return uint16(n), nil
}

func portRange(s string) (uint16, uint16, error) {
	from, to, ok := strings.Cut(s, "-")
	a, err := portNumber(from)
	if err != nil {
		return 0, 0, err
	}
	if !ok {
		return a, a, nil
	}
	b, err := portNumber(to)
	if err != nil || b < a {
		return 0, 0, fmt.Errorf("%q isn't a range of ports", s)
	}
	return a, b, nil
}

// composeVolume is a named volume of a compose file: a directory of the
// stack's own, or a directory of the server it binds.
type composeVolume struct {
	Bind string
}

func parseVolumes(v any) (map[string]composeVolume, error) {
	out := map[string]composeVolume{}
	m, ok := v.(map[string]any)
	if v == nil {
		return out, nil
	}
	if !ok {
		return nil, composeErr("its volumes must be a mapping")
	}
	for name, raw := range m {
		if !serviceNamePattern.MatchString(name) {
			return nil, composeErr("%q can't be a volume's name", name)
		}
		vol := composeVolume{}
		if cfg, ok := raw.(map[string]any); ok {
			if truth(cfg["external"]) {
				return nil, composeErr("the volume %s is external, which stacks don't support; mount a directory instead", name)
			}
			if d := scalar(cfg["driver"]); d != "" && d != "local" {
				return nil, composeErr("the volume %s uses the %s driver; stacks keep volumes as directories", name, d)
			}
			if opts, ok := cfg["driver_opts"].(map[string]any); ok {
				o := scalar(opts["o"])
				if scalar(opts["type"]) != "none" || !strings.Contains(o, "bind") {
					return nil, composeErr("the volume %s has driver options stacks don't support; only a bind of a directory", name)
				}
				vol.Bind = path.Clean(scalar(opts["device"]))
				if !path.IsAbs(vol.Bind) {
					return nil, composeErr("the volume %s binds %q, which isn't an absolute path", name, vol.Bind)
				}
			}
		}
		out[name] = vol
	}
	return out, nil
}

// parseMount reads a volume of a service in the short syntax, such as
// data:/var/lib/data or ./config:/config:ro, or the long one.
func parseMount(v any, volumes map[string]composeVolume) (ComposeMount, error) {
	var m ComposeMount
	if raw, ok := v.(map[string]any); ok {
		m.Type, m.Source, m.Target, m.ReadOnly = scalar(raw["type"]), scalar(raw["source"]), scalar(raw["target"]), truth(raw["read_only"])
		if m.Type == "" {
			m.Type = MountVolume
		}
		if t, ok := raw["tmpfs"].(map[string]any); ok {
			size, err := byteSize(t["size"])
			if err != nil {
				return m, err
			}
			m.Size = size
		}
	} else {
		parts := strings.Split(scalar(v), ":")
		switch len(parts) {
		case 1:
			m.Target = parts[0]
		case 2, 3:
			m.Source, m.Target = parts[0], parts[1]
			if len(parts) == 3 {
				for _, opt := range strings.Split(parts[2], ",") {
					switch opt {
					case "ro":
						m.ReadOnly = true
					case "rw", "z", "Z", "cached", "delegated", "consistent", "nocopy", "rprivate", "private", "rshared", "shared", "rslave", "slave":
					default:
						return m, fmt.Errorf("%q has the option %q", v, opt)
					}
				}
			}
		default:
			return m, fmt.Errorf("%q isn't a volume", v)
		}
		switch {
		case m.Source == "":
			m.Type = MountVolume
		case strings.HasPrefix(m.Source, ".") || strings.HasPrefix(m.Source, "/") || strings.HasPrefix(m.Source, "~"):
			m.Type = MountBind
		default:
			m.Type = MountVolume
		}
	}
	if m.Target == "" || !path.IsAbs(m.Target) {
		return m, fmt.Errorf("%q has no absolute path in the container", v)
	}
	m.Target = path.Clean(m.Target)
	switch m.Type {
	case MountVolume:
		if m.Source == "" {
			// An anonymous volume is kept like a named one of the service,
			// so its data survives the container.
			return m, nil
		}
		vol, ok := volumes[m.Source]
		if !ok {
			return m, fmt.Errorf("the volume %s isn't defined in the file's volumes", m.Source)
		}
		if vol.Bind != "" {
			m.Type, m.Source = MountBind, vol.Bind
		}
	case MountBind:
		if strings.HasPrefix(m.Source, "~") {
			return m, fmt.Errorf("%s is in a home directory, which stacks can't mount", m.Source)
		}
		if !strings.HasPrefix(m.Source, "/") {
			rel := path.Clean(m.Source)
			if rel == ".." || strings.HasPrefix(rel, "../") {
				return m, fmt.Errorf("%s leaves the stack's directory", m.Source)
			}
			m.Source = "./" + strings.TrimPrefix(rel, "./")
			if rel == "." {
				m.Source = "."
			}
		} else {
			m.Source = path.Clean(m.Source)
		}
	case MountTmpfs:
		m.Source = ""
	default:
		return m, fmt.Errorf("the mount type %q isn't supported", m.Type)
	}
	return m, nil
}

func parseNetworks(v any) ([]ComposeNetwork, error) {
	if v == nil {
		return nil, nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, composeErr("its networks must be a mapping")
	}
	var out []ComposeNetwork
	for _, name := range sortedKeys(m) {
		if !serviceNamePattern.MatchString(name) {
			return nil, composeErr("%q can't be a network's name", name)
		}
		n := ComposeNetwork{Name: name, Driver: "bridge"}
		cfg, _ := m[name].(map[string]any)
		if cfg != nil {
			if truth(cfg["external"]) || isMap(cfg["external"]) {
				n.External = name
				if ext, ok := cfg["external"].(map[string]any); ok && scalar(ext["name"]) != "" {
					n.External = scalar(ext["name"])
				}
				if s := scalar(cfg["name"]); s != "" {
					n.External = s
				}
				if !system.ValidContainerName(n.External) {
					return nil, composeErr("the external network %q isn't a network's name", n.External)
				}
				out = append(out, n)
				continue
			}
			if d := scalar(cfg["driver"]); d != "" {
				n.Driver = d
			}
			if !slices.Contains([]string{"bridge", "macvlan", "ipvlan"}, n.Driver) {
				return nil, composeErr("the network %s uses the %s driver; stacks make bridge, macvlan and ipvlan networks", name, n.Driver)
			}
			n.IPv6, n.Internal = truth(cfg["enable_ipv6"]), truth(cfg["internal"])
			if opts, err := stringMap(cfg["driver_opts"], false); err == nil && len(opts) > 0 {
				n.Options = opts
			}
			if ipam, ok := cfg["ipam"].(map[string]any); ok {
				list, _ := ipam["config"].([]any)
				for _, item := range list {
					c, _ := item.(map[string]any)
					sub := system.NetworkSubnet{Subnet: scalar(c["subnet"]), Gateway: scalar(c["gateway"]), IPRange: scalar(c["ip_range"])}
					if _, err := netip.ParsePrefix(sub.Subnet); err != nil {
						return nil, composeErr("the network %s has the range %q", name, sub.Subnet)
					}
					n.Subnets = append(n.Subnets, sub)
				}
			}
		}
		out = append(out, n)
	}
	return out, nil
}

func isMap(v any) bool {
	_, ok := v.(map[string]any)
	return ok
}

func parseAttachments(v any) ([]ComposeAttachment, error) {
	var out []ComposeAttachment
	switch t := v.(type) {
	case []any:
		for _, item := range t {
			out = append(out, ComposeAttachment{Network: scalar(item)})
		}
	case map[string]any:
		for _, name := range sortedKeys(t) {
			att := ComposeAttachment{Network: name}
			if cfg, ok := t[name].(map[string]any); ok {
				att.Aliases = stringList(cfg["aliases"])
				att.IPv4, att.IPv6 = scalar(cfg["ipv4_address"]), scalar(cfg["ipv6_address"])
				for _, a := range []string{att.IPv4, att.IPv6} {
					if a == "" {
						continue
					}
					if _, err := netip.ParseAddr(a); err != nil {
						return nil, fmt.Errorf("%q isn't an address", a)
					}
				}
			}
			out = append(out, att)
		}
	default:
		return nil, errors.New("they must be a list or a mapping")
	}
	return out, nil
}

func dependencies(v any) []string {
	switch t := v.(type) {
	case []any:
		out := stringList(t)
		sort.Strings(out)
		return out
	case map[string]any:
		return sortedKeys(t)
	}
	return nil
}

func restartPolicy(s string) (string, int, bool) {
	policy, retries, _ := strings.Cut(s, ":")
	switch policy {
	case "no", "always", "unless-stopped":
		return policy, 0, retries == ""
	case "on-failure":
		n := 0
		if retries != "" {
			var err error
			if n, err = strconv.Atoi(retries); err != nil || n < 0 {
				return "", 0, false
			}
		}
		return policy, n, true
	case "":
		return "", 0, true
	}
	return "", 0, false
}

func parseHealth(v any) (*system.HealthCheck, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("it must be a mapping")
	}
	h := &system.HealthCheck{}
	if truth(m["disable"]) {
		h.Test = []string{"NONE"}
		return h, nil
	}
	switch t := m["test"].(type) {
	case string:
		h.Test = []string{"CMD-SHELL", t}
	case []any:
		h.Test = stringList(t)
		if len(h.Test) == 0 || !slices.Contains([]string{"CMD", "CMD-SHELL", "NONE"}, h.Test[0]) {
			return nil, errors.New("its test must start with CMD, CMD-SHELL or NONE")
		}
	case nil:
		return nil, errors.New("it has no test")
	default:
		return nil, errors.New("its test must be a string or a list")
	}
	for key, dst := range map[string]*time.Duration{"interval": &h.Interval, "timeout": &h.Timeout, "start_period": &h.StartPeriod} {
		if raw, ok := m[key]; ok {
			d, err := composeDuration(raw)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", key, err)
			}
			*dst = d
		}
	}
	if raw, ok := m["retries"]; ok {
		n, err := number(raw)
		if err != nil || n < 0 {
			return nil, errors.New("retries must be a number")
		}
		h.Retries = int(n)
	}
	return h, nil
}

// composeDuration reads a duration as compose writes one, such as 30s or
// 1m30s.
func composeDuration(v any) (time.Duration, error) {
	s := strings.TrimSpace(scalar(v))
	if n, err := strconv.ParseFloat(s, 64); err == nil {
		return time.Duration(n * float64(time.Second)), nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("%q isn't a duration such as 30s or 1m30s", s)
	}
	return d, nil
}

// byteSize reads a size as compose writes one: bytes, or a number with b,
// k, m or g, in powers of 1024.
func byteSize(v any) (int64, error) {
	if v == nil {
		return 0, nil
	}
	if n, ok := v.(int); ok {
		return int64(n), nil
	}
	if f, ok := v.(float64); ok {
		return int64(f), nil
	}
	s := strings.ToLower(strings.TrimSpace(scalar(v)))
	s = strings.TrimSuffix(s, "b")
	mult := int64(1)
	switch {
	case strings.HasSuffix(s, "k"):
		mult, s = 1<<10, strings.TrimSuffix(s, "k")
	case strings.HasSuffix(s, "m"):
		mult, s = 1<<20, strings.TrimSuffix(s, "m")
	case strings.HasSuffix(s, "g"):
		mult, s = 1<<30, strings.TrimSuffix(s, "g")
	case strings.HasSuffix(s, "t"):
		mult, s = 1<<40, strings.TrimSuffix(s, "t")
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f < 0 || f*float64(mult) > 1<<50 {
		return 0, fmt.Errorf("%q isn't a size such as 512m or 2g", scalar(v))
	}
	return int64(f * float64(mult)), nil
}

func extraHosts(v any) ([]string, error) {
	var out []string
	add := func(name, addr string) error {
		if _, err := netip.ParseAddr(strings.Trim(addr, "[]")); err != nil && addr != "host-gateway" {
			return fmt.Errorf("%q isn't an address", addr)
		}
		out = append(out, name+":"+addr)
		return nil
	}
	switch t := v.(type) {
	case map[string]any:
		for _, name := range sortedKeys(t) {
			if err := add(name, scalar(t[name])); err != nil {
				return nil, err
			}
		}
	case []any:
		for _, item := range stringList(t) {
			name, addr, ok := strings.Cut(item, ":")
			if !ok {
				name, addr, ok = strings.Cut(item, "=")
			}
			if !ok {
				return nil, fmt.Errorf("%q isn't name:address", item)
			}
			if err := add(name, addr); err != nil {
				return nil, err
			}
		}
	default:
		return nil, errors.New("they must be a list or a mapping")
	}
	return out, nil
}

func parseDeploy(v any, s *ComposeService, warn func(string, ...any)) error {
	m, ok := v.(map[string]any)
	if !ok {
		return errors.New("it must be a mapping")
	}
	if r, ok := m["replicas"]; ok {
		if n, _ := number(r); n > 1 {
			warn("it runs as one container, not %v replicas", r)
		}
	}
	if res, ok := m["resources"].(map[string]any); ok {
		if limits, ok := res["limits"].(map[string]any); ok {
			if c, ok := limits["cpus"]; ok {
				cpus, err := number(c)
				if err != nil || cpus < 0 {
					return errors.New("its cpus limit isn't a number")
				}
				s.NanoCPUs = int64(cpus * 1e9)
			}
			if mem, ok := limits["memory"]; ok {
				size, err := byteSize(mem)
				if err != nil {
					return err
				}
				s.Memory = size
			}
			if p, ok := limits["pids"]; ok {
				n, err := number(p)
				if err != nil {
					return errors.New("its pids limit isn't a number")
				}
				s.Pids = int64(n)
			}
		}
		if reservations, ok := res["reservations"].(map[string]any); ok {
			if mem, ok := reservations["memory"]; ok {
				size, err := byteSize(mem)
				if err != nil {
					return err
				}
				s.MemoryRes = size
			}
			if _, ok := reservations["devices"]; ok {
				warn("device reservations are left out; give GPUs through /dev/dri in devices")
			}
		}
	}
	if rp, ok := m["restart_policy"].(map[string]any); ok && s.Restart == "" {
		switch scalar(rp["condition"]) {
		case "none":
			s.Restart = "no"
		case "on-failure":
			s.Restart = "on-failure"
			if n, err := number(rp["max_attempts"]); err == nil {
				s.MaxRetries = int(n)
			}
		case "any", "":
			s.Restart = "always"
		}
	}
	return nil
}
