package containers

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"html"
	"io"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// An Unraid Docker template, as Community Applications and the Unraid web
// interface keep them in /boot/config/plugins/dockerMan/templates-user.
// Version 2 templates describe ports, paths, variables, devices and labels
// as Config elements; older ones have Networking, Data and Environment.
type unraidTemplate struct {
	XMLName     xml.Name       `xml:"Container"`
	Name        string         `xml:"Name"`
	Repository  string         `xml:"Repository"`
	Network     string         `xml:"Network"`
	MyIP        string         `xml:"MyIP"`
	Privileged  string         `xml:"Privileged"`
	Overview    string         `xml:"Overview"`
	Description string         `xml:"Description"`
	WebUI       string         `xml:"WebUI"`
	ExtraParams string         `xml:"ExtraParams"`
	PostArgs    string         `xml:"PostArgs"`
	Shell       string         `xml:"Shell"`
	Configs     []unraidConfig `xml:"Config"`
	// ExtraNetworks names the networks dockerMan joins the app to besides
	// its own, and TailscaleEnabled says Unraid's own hook joins it to a
	// tailnet, by the name TailscaleHostname gives when it is set.
	ExtraNetworks     string `xml:"ExtraNetworks"`
	TailscaleEnabled  string `xml:"TailscaleEnabled"`
	TailscaleHostname string `xml:"TailscaleHostname"`
	Networking        struct {
		Mode    string `xml:"Mode"`
		Publish struct {
			Ports []struct {
				HostPort      string `xml:"HostPort"`
				ContainerPort string `xml:"ContainerPort"`
				Protocol      string `xml:"Protocol"`
			} `xml:"Port"`
		} `xml:"Publish"`
	} `xml:"Networking"`
	Data struct {
		Volumes []struct {
			HostDir      string `xml:"HostDir"`
			ContainerDir string `xml:"ContainerDir"`
			Mode         string `xml:"Mode"`
		} `xml:"Volume"`
	} `xml:"Data"`
	Environment struct {
		Variables []struct {
			Name  string `xml:"Name"`
			Value string `xml:"Value"`
		} `xml:"Variable"`
	} `xml:"Environment"`
}

type unraidConfig struct {
	Name    string `xml:"Name,attr"`
	Target  string `xml:"Target,attr"`
	Default string `xml:"Default,attr"`
	Mode    string `xml:"Mode,attr"`
	Type    string `xml:"Type,attr"`
	Mask    string `xml:"Mask,attr"`
	Value   string `xml:",chardata"`
}

// ImportedApp is an app's settings made from a template, with the values
// of its secret variables, which go in the change's secrets, and what the
// template asks for that the app does differently.
type ImportedApp struct {
	Spec     AppSpec           `json:"spec" doc:"The app's settings, to review before creating it"`
	Secrets  map[string]string `json:"secrets,omitempty" doc:"The values of its secret variables, by name, which go in the change's secrets as secretEnv"`
	Warnings []Warning         `json:"warnings,omitempty" doc:"What the template asks for that the app does differently, or that needs a look before it is created"`

	// name is the container's name the template gives; network the
	// network it names, such as br0; and ports the ports it maps whatever
	// the network, which apply once the app joins a bridge network of its
	// own here.
	name    string
	network string
	ports   []AppPort
}

// maxTemplate bounds an Unraid template.
const maxTemplate = 1 << 20

var (
	nameCleaner   = lazyregexp.New(`[^a-z0-9-]+`)
	markupPattern = lazyregexp.New(`<[^>]*>|\[/?[a-zA-Z]+[^\]]*\]`)
)

// appName turns a template's name into an app's name, as a migration's
// plan names the app too.
func appName(name string) string { return capabilities.ContainerAppName(name) }

// unraidAppData are where Unraid keeps apps' own data, which becomes the
// app's data volumes here.
var unraidAppData = []string{"/mnt/user/appdata/", "/mnt/cache/appdata/"}

// ParseUnraidTemplate turns an Unraid Docker template into an app's
// settings for this server: appdata paths become the app's data volumes,
// other paths stay as they were for the person to map to shares or
// directories here, masked variables become secret ones, and the flags of
// ExtraParams become the settings they stand for.
func ParseUnraidTemplate(data []byte) (*ImportedApp, error) {
	if len(data) > maxTemplate {
		return nil, ErrTemplateInvalid.New("reason", "it is larger than 1 MB")
	}
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = false
	dec.CharsetReader = func(charset string, r io.Reader) (io.Reader, error) {
		if strings.EqualFold(charset, "utf-8") || strings.EqualFold(charset, "us-ascii") || strings.EqualFold(charset, "iso-8859-1") {
			return r, nil
		}
		return nil, fmt.Errorf("the character set %s isn't supported", charset)
	}
	var t unraidTemplate
	if err := dec.Decode(&t); err != nil {
		return nil, ErrTemplateInvalid.New("reason", "it isn't an Unraid Docker template: "+err.Error())
	}
	image := strings.TrimSpace(t.Repository)
	if image == "" {
		return nil, ErrTemplateInvalid.New("reason", "it names no image in Repository")
	}
	if _, err := system.ParseImageRef(image); err != nil {
		return nil, ErrTemplateInvalid.New("reason", fmt.Sprintf("its image %q isn't an image reference", image))
	}
	out := &ImportedApp{Secrets: map[string]string{}}
	warn := func(code string, params ...any) { out.Warnings = append(out.Warnings, warning(code, params...)) }
	s := &out.Spec
	s.Name = appName(t.Name)
	s.Image = image
	out.name = strings.TrimSpace(t.Name)
	s.Source = "Unraid template " + out.name
	if r := []rune(s.Source); len(r) > 200 {
		s.Source = string(r[:200])
	}
	desc := strings.TrimSpace(t.Overview)
	if desc == "" {
		desc = strings.TrimSpace(t.Description)
	}
	desc = strings.Join(strings.Fields(html.UnescapeString(markupPattern.ReplaceAllString(desc, " "))), " ")
	if len(desc) > 500 {
		desc = strings.TrimSpace(desc[:497]) + "..."
	}
	s.Description = desc
	s.Restart = "unless-stopped"
	s.Updates.Policy = UpdateNotify
	if truthText(t.Privileged) {
		s.Privileged = true
		warn("unraid.privileged")
	}
	mode := strings.TrimSpace(t.Network)
	if mode == "" {
		mode = strings.TrimSpace(t.Networking.Mode)
	}
	out.network = mode
	switch {
	case mode == "" || mode == "bridge":
		s.Network.Mode = NetworkBridge
	case mode == "host":
		s.Network.Mode = NetworkHost
		warn("unraid.host_network")
	case mode == "none":
		s.Network.Mode = NetworkNone
	case strings.HasPrefix(mode, "container:"):
		s.Network.Mode = NetworkBridge
		warn("unraid.container_network", "container", strings.TrimPrefix(mode, "container:"))
	case capabilities.UnraidVPNNetwork.MatchString(mode):
		// The tunnel is the old server's: on the bridge here, its traffic
		// would leave through this server's own connection instead.
		s.Network.Mode = NetworkBridge
		warn("unraid.vpn_network", "network", mode)
	default:
		// br0 and other custom networks give the app an address on the
		// LAN, which a container network here does.
		s.Network.Mode = NetworkCustom
		// MyIP names the app's addresses, split at spaces and commas,
		// as dockerMan reads it, one with a colon an IPv6 address.
		for _, a := range strings.Fields(strings.ReplaceAll(t.MyIP, ",", " ")) {
			switch {
			case strings.Contains(a, ":") && s.Network.IPv6 == "":
				s.Network.IPv6 = a
			case !strings.Contains(a, ":") && s.Network.IPv4 == "":
				s.Network.IPv4 = a
			}
		}
		warn("unraid.custom_network", "network", mode)
	}
	// Unraid joins an app to a tailnet with a hook of its own, and to the
	// networks ExtraNetworks names besides its own; neither comes here,
	// where an app joins one network.
	if capabilities.UnraidTailscale(t.TailscaleEnabled) {
		tailnet := []any{"named", "no"}
		if host := strings.TrimSpace(t.TailscaleHostname); host != "" {
			tailnet = []any{"named", "yes", "hostname", host}
		}
		warn("unraid.tailscale", tailnet...)
	}
	if extra := capabilities.UnraidExtraNetworks(t.ExtraNetworks, mode); len(extra) > 0 {
		warn("unraid.extra_networks", "count", len(extra), "networks", strings.Join(extra, ", "))
	}
	env := map[string]string{}
	volumeNames := map[string]bool{}
	addVolume := func(hostPath, target, mode, name string) {
		hostPath, target = strings.TrimSpace(hostPath), strings.TrimSpace(target)
		if target == "" {
			return
		}
		v := AppVolume{Path: path.Clean(target), ReadOnly: strings.HasPrefix(strings.ToLower(mode), "ro")}
		for _, prefix := range unraidAppData {
			if strings.HasPrefix(hostPath+"/", prefix) {
				v.Type = VolumeData
				v.Name = volumeName(path.Base(v.Path), name, volumeNames)
				volumeNames[v.Name] = true
				s.Volumes = append(s.Volumes, v)
				return
			}
		}
		v.Type, v.Source = VolumeHost, hostPath
		if hostPath == "" {
			v.Type, v.Name = VolumeData, volumeName(path.Base(v.Path), name, volumeNames)
			volumeNames[v.Name] = true
		} else {
			warn("unraid.unraid_path", "path", v.Path, "source", hostPath)
		}
		s.Volumes = append(s.Volumes, v)
	}
	for _, c := range t.Configs {
		value := strings.TrimSpace(c.Value)
		if value == "" {
			value = strings.TrimSpace(c.Default)
		}
		switch strings.ToLower(c.Type) {
		case "port":
			cp, err := strconv.Atoi(strings.TrimSpace(c.Target))
			if err != nil || cp < 1 || cp > 65535 {
				warn("unraid.bad_port", "port", c.Target, "setting", c.Name)
				continue
			}
			hp, err := strconv.Atoi(value)
			if err != nil || hp < 1 || hp > 65535 {
				hp = cp
			}
			proto := strings.ToLower(strings.TrimSpace(c.Mode))
			if proto != "udp" {
				proto = "tcp"
			}
			out.ports = append(out.ports, AppPort{Name: portName(c.Name), Container: uint16(cp), Host: uint16(hp), Protocol: proto})
		case "path":
			addVolume(value, c.Target, c.Mode, c.Name)
		case "variable":
			name := strings.TrimSpace(c.Target)
			if !envNamePattern.MatchString(name) {
				warn("unraid.bad_variable", "variable", name, "setting", c.Name)
				continue
			}
			if truthText(c.Mask) {
				out.Secrets[name] = value
				s.SecretEnvNames = append(s.SecretEnvNames, name)
				continue
			}
			env[name] = value
		case "device":
			addDevice(s, value)
		case "label":
			if name := strings.TrimSpace(c.Target); name != "" {
				if s.ContainerLabels == nil {
					s.ContainerLabels = map[string]string{}
				}
				s.ContainerLabels[name] = value
			}
		default:
			warn("unraid.unknown_setting", "setting", c.Name, "type", c.Type)
		}
	}
	// Older templates keep their ports, paths and variables in Networking,
	// Data and Environment, and some keep them there as well as in Config
	// elements, which say the same: what a Config element sets already is
	// taken once.
	for _, p := range t.Networking.Publish.Ports {
		cp, err := strconv.Atoi(strings.TrimSpace(p.ContainerPort))
		if err != nil || cp < 1 || cp > 65535 {
			continue
		}
		hp, err := strconv.Atoi(strings.TrimSpace(p.HostPort))
		if err != nil || hp < 1 || hp > 65535 {
			hp = cp
		}
		proto := "tcp"
		if strings.EqualFold(strings.TrimSpace(p.Protocol), "udp") {
			proto = "udp"
		}
		if slices.ContainsFunc(out.ports, func(q AppPort) bool { return int(q.Container) == cp && q.Protocol == proto }) {
			continue
		}
		out.ports = append(out.ports, AppPort{Container: uint16(cp), Host: uint16(hp), Protocol: proto})
	}
	// Ports are mapped on the default bridge alone: an app with an address
	// of its own on the LAN is reached there on its own ports.
	if s.Network.Mode == NetworkBridge {
		s.Ports = slices.Clone(out.ports)
	}
	for _, v := range t.Data.Volumes {
		target := strings.TrimSpace(v.ContainerDir)
		if target == "" || slices.ContainsFunc(s.Volumes, func(w AppVolume) bool { return w.Path == path.Clean(target) }) {
			continue
		}
		addVolume(v.HostDir, target, v.Mode, "")
	}
	for _, v := range t.Environment.Variables {
		name := strings.TrimSpace(v.Name)
		if _, set := env[name]; set || slices.Contains(s.SecretEnvNames, name) || !envNamePattern.MatchString(name) {
			continue
		}
		env[name] = v.Value
	}
	if err := applyExtraParams(s, env, t.ExtraParams, warn); err != nil {
		return nil, err
	}
	if len(env) > 0 {
		s.Env = env
	}
	if args := strings.TrimSpace(t.PostArgs); args != "" {
		words, err := shellWords(args)
		if err != nil {
			warn("unraid.post_args")
		} else {
			s.Command = words
		}
	}
	if web, ok := capabilities.ParseUnraidWebUI(t.WebUI); ok {
		// A port the address names as a number is the server's on a
		// bridge, mapped to one of the app's.
		hostPorts := map[uint16]uint16{}
		for _, p := range out.ports {
			if _, taken := hostPorts[p.Host]; p.Protocol == "tcp" && !taken {
				hostPorts[p.Host] = p.Container
			}
		}
		bridged := s.Network.Mode != NetworkHost && !capabilities.UnraidLANNetwork.MatchString(strings.ToLower(mode))
		if port, ok := web.ContainerPort(bridged, hostPorts); ok {
			s.Web = &AppWeb{Port: port, Scheme: web.Scheme, Path: web.Path}
		}
	}
	slices.Sort(s.SecretEnvNames)
	if len(out.Secrets) == 0 {
		out.Secrets = nil
	}
	return out, nil
}

func truthText(s string) bool {
	b, _ := strconv.ParseBool(strings.TrimSpace(s))
	return b
}

// portName turns a template's name of a port into one of the app's.
func portName(name string) string {
	n := appName(name)
	if n == "app" && strings.TrimSpace(name) == "" {
		return ""
	}
	return n
}

// volumeName picks a name for a data volume that the app doesn't have yet.
func volumeName(base, name string, taken map[string]bool) string {
	n := nameCleaner.ReplaceAllString(strings.ToLower(base), "-")
	n = strings.Trim(n, "-.")
	if n == "" {
		n = nameCleaner.ReplaceAllString(strings.ToLower(name), "-")
		n = strings.Trim(n, "-.")
	}
	if n == "" {
		n = "data"
	}
	if len(n) > 60 {
		n = n[:60]
	}
	candidate := n
	for i := 2; taken[candidate]; i++ {
		candidate = fmt.Sprintf("%s-%d", n, i)
	}
	return candidate
}

// addDevice gives an app a device: the GPU through /dev/dri, or another.
func addDevice(s *AppSpec, dev string) {
	dev = strings.TrimSpace(dev)
	host, _, _ := strings.Cut(dev, ":")
	host = path.Clean(host)
	if host == "." || host == "" {
		return
	}
	if host == "/dev/dri" || strings.HasPrefix(host, "/dev/dri/") {
		s.GPU = true
		return
	}
	if !slices.Contains(s.Devices, host) {
		s.Devices = append(s.Devices, host)
	}
}

// applyExtraParams reads the docker run flags of a template's ExtraParams
// into the app's settings. Flags without a setting here are left out with
// a warning.
func applyExtraParams(s *AppSpec, env map[string]string, params string, warn func(string, ...any)) error {
	params = strings.TrimSpace(params)
	if params == "" {
		return nil
	}
	words, err := shellWords(params)
	if err != nil {
		warn("unraid.extra_params")
		return nil
	}
	for i := 0; i < len(words); i++ {
		flag := words[i]
		if !strings.HasPrefix(flag, "-") {
			warn("unraid.word_left_out", "word", flag)
			continue
		}
		name, value, hasValue := strings.Cut(flag, "=")
		next := func() string {
			if hasValue {
				return value
			}
			if i+1 < len(words) {
				i++
				return words[i]
			}
			return ""
		}
		switch name {
		case "--device":
			addDevice(s, next())
		case "--restart":
			policy, retries, ok := restartPolicy(next())
			if ok && policy != "" {
				s.Restart = policy
				if retries > 0 {
					warn("unraid.restart_unlimited")
				}
			}
		case "-m", "--memory":
			if size, err := byteSize(next()); err == nil {
				s.Resources.MemoryMB = int(size >> 20)
			}
		case "--memory-reservation":
			if size, err := byteSize(next()); err == nil {
				s.Resources.MemoryReservationMB = int(size >> 20)
			}
		case "--cpus":
			if n, err := strconv.ParseFloat(next(), 64); err == nil && n > 0 {
				s.Resources.CPUs = n
			}
		case "--pids-limit":
			if n, err := strconv.Atoi(next()); err == nil && n > 0 {
				s.Resources.Pids = n
			}
		case "--shm-size":
			if size, err := byteSize(next()); err == nil {
				s.Resources.ShmSizeMB = int(size >> 20)
			}
		case "--cap-add":
			c := strings.TrimPrefix(strings.ToUpper(next()), "CAP_")
			if capPattern.MatchString(c) && !slices.Contains(s.CapAdd, c) {
				s.CapAdd = append(s.CapAdd, c)
			}
		case "-h", "--hostname":
			s.Hostname = next()
		case "-u", "--user":
			s.User = next()
		case "-w", "--workdir":
			s.WorkingDir = next()
		case "-e", "--env":
			k, v, _ := strings.Cut(next(), "=")
			if envNamePattern.MatchString(k) {
				env[k] = v
			}
		case "-l", "--label":
			k, v, _ := strings.Cut(next(), "=")
			if k != "" {
				if s.ContainerLabels == nil {
					s.ContainerLabels = map[string]string{}
				}
				s.ContainerLabels[k] = v
			}
		case "--ip":
			s.Network.IPv4 = next()
		case "--ip6":
			s.Network.IPv6 = next()
		case "--dns":
			s.Network.DNS = append(s.Network.DNS, next())
		case "--add-host":
			s.Network.ExtraHosts = append(s.Network.ExtraHosts, next())
		case "--privileged":
			s.Privileged = true
			warn("unraid.privileged")
		case "--tmpfs":
			target, _, _ := strings.Cut(next(), ":")
			if target != "" {
				s.Volumes = append(s.Volumes, AppVolume{Type: VolumeTmpfs, Path: path.Clean(target)})
			}
		case "--health-cmd":
			if s.HealthCheck == nil {
				s.HealthCheck = &AppHealthCheck{}
			}
			s.HealthCheck.Shell = next()
		case "--health-interval", "--health-timeout", "--health-start-period":
			d, err := composeDuration(next())
			if err != nil {
				continue
			}
			if s.HealthCheck == nil {
				s.HealthCheck = &AppHealthCheck{}
			}
			switch name {
			case "--health-interval":
				s.HealthCheck.IntervalSeconds = int(d.Seconds())
			case "--health-timeout":
				s.HealthCheck.TimeoutSeconds = int(d.Seconds())
			default:
				s.HealthCheck.StartPeriodSeconds = int(d.Seconds())
			}
		case "--health-retries":
			if n, err := strconv.Atoi(next()); err == nil {
				if s.HealthCheck == nil {
					s.HealthCheck = &AppHealthCheck{}
				}
				s.HealthCheck.Retries = n
			}
		case "--no-healthcheck":
			s.HealthCheck = &AppHealthCheck{Disabled: true}
		case "--gpus", "--runtime":
			if v := next(); name == "--gpus" || v == "nvidia" {
				warn("unraid.nvidia", "flag", name, "value", v)
			} else {
				warn("unraid.flag_value_left_out", "flag", name, "value", v)
			}
		case "--rm", "-t", "-i", "-it", "--tty", "--interactive":
			// They only matter to a container run by hand.
		default:
			// What apps here have no setting for is left out, with the
			// value of a flag that takes one, as capabilities.DockerRunFlags
			// says, which a migration's plan reads too.
			if capabilities.DockerRunFlags[name].Value {
				warn("unraid.flag_value_left_out", "flag", name, "value", next())
			} else {
				warn("unraid.flag_left_out", "flag", name)
			}
		}
	}
	return nil
}

// sortedNames lists the keys of a mapping in order.
func sortedNames(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
