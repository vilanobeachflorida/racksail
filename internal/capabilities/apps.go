package capabilities

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// What the containers module makes of an app from elsewhere, such as an
// Unraid Docker template a migration brings, kept here because the
// migration's plan says it before the import does it, and modules don't
// import each other: both read these, so the plan's warnings stay what the
// import does.

// RiskyCapabilities are the capabilities that give a container much of
// the server, which an app gets only with that risk accepted, as it runs
// privileged. They are the ones the agent also holds for root's leave.
var RiskyCapabilities = system.RiskyCapabilities

// UnraidLANNetwork matches the networks Unraid gives containers addresses
// on the LAN with, named after the interface they sit on, such as br0 or
// its VLAN br0.20.
var UnraidLANNetwork = lazyregexp.New(`^(br|bond|eth)[0-9]+(\.[0-9]+)?$`)

// UnraidVPNNetwork matches the networks Unraid's WireGuard sends
// containers' traffic through one of its tunnels with, named after the
// tunnel, such as wg0. The tunnel stays with the old server, so an app on
// one comes over stopped rather than sending that traffic out through
// this server's own connection.
var UnraidVPNNetwork = lazyregexp.New(`^wg[0-9]+$`)

// UnraidExtraNetworks are the networks an Unraid template's ExtraNetworks
// joins an app to besides network, its own, read as dockerMan reads them:
// split at commas and spaces. Each comes once, as the template first names
// it. An app here joins one network, so it leaves these behind.
func UnraidExtraNetworks(field, network string) []string {
	var out []string
	for _, n := range strings.FieldsFunc(field, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
		if !strings.EqualFold(n, network) && !slices.ContainsFunc(out, func(e string) bool { return strings.EqualFold(e, n) }) {
			out = append(out, n)
		}
	}
	return out
}

// UnraidTailscale says an Unraid template's TailscaleEnabled joins the app
// to a tailnet with Unraid 7's own hook, which runs Tailscale inside the
// container. The hook stays with the old server.
func UnraidTailscale(enabled string) bool {
	return strings.EqualFold(strings.TrimSpace(enabled), "true")
}

// UnraidWebUI is the web interface an Unraid template's WebUI names, such
// as http://[IP]:[PORT:8096]/web, where dockerMan puts the app's address
// for [IP] and, for [PORT:n], the server's port mapped to the container's
// port n.
type UnraidWebUI struct {
	// Port is the container's port given as [PORT:n] when Mapped, and
	// otherwise the port the app's address is reached at, given as a
	// number or left to the scheme's own.
	Port   uint16
	Mapped bool
	// Scheme is http or https.
	Scheme string
	// Path is where its pages start, such as /web; empty for /.
	Path string
}

var (
	unraidWebPort    = lazyregexp.New(`\[PORT:(\d{1,5})\]`)
	unraidWebAddress = lazyregexp.New(`^(?i:\[IP\])(?::(\d{1,5}))?$`)
)

// ParseUnraidWebUI reads an Unraid template's WebUI. It is false for an
// address that isn't the app's own, such as its project's page.
func ParseUnraidWebUI(s string) (UnraidWebUI, bool) {
	s = strings.TrimSpace(s)
	w := UnraidWebUI{Scheme: "http"}
	switch lower := strings.ToLower(s); {
	case strings.HasPrefix(lower, "https://"):
		w.Scheme, s = "https", s[len("https://"):]
	case strings.HasPrefix(lower, "http://"):
		s = s[len("http://"):]
	}
	address, path, _ := strings.Cut(s, "/")
	if path != "" && len(path) < 512 {
		w.Path = "/" + path
	}
	port := 0
	if m := unraidWebPort.FindStringSubmatch(address); m != nil {
		port, _ = strconv.Atoi(m[1])
		w.Mapped = true
	} else {
		m := unraidWebAddress.FindStringSubmatch(address)
		switch {
		case m == nil:
			return UnraidWebUI{}, false
		case m[1] != "":
			port, _ = strconv.Atoi(m[1])
		case w.Scheme == "https":
			port = 443
		default:
			port = 80
		}
	}
	if port < 1 || port > 65535 {
		return UnraidWebUI{}, false
	}
	w.Port = uint16(port)
	return w, true
}

// ContainerPort is the port the interface listens on inside the
// container. A port given as a number is the one the app's address is
// reached at: for an app on a bridge, whose address is the server's, a
// port of the server, which hostPorts maps to the container's own, false
// when it maps it to none; for one on the server's own network or with an
// address of its own on the LAN, the container's.
func (w UnraidWebUI) ContainerPort(bridged bool, hostPorts map[uint16]uint16) (uint16, bool) {
	if w.Mapped || !bridged {
		return w.Port, true
	}
	port, ok := hostPorts[w.Port]
	return port, ok
}

var appNameCleaner = lazyregexp.New(`[^a-z0-9-]+`)

// ContainerAppName is the name an app here gets of a name from elsewhere,
// such as an Unraid template's: lower case letters, digits and dashes, up
// to 40 of them.
func ContainerAppName(name string) string {
	n := strings.Trim(appNameCleaner.ReplaceAllString(strings.ToLower(strings.TrimSpace(name)), "-"), "-")
	if len(n) > 40 {
		n = strings.Trim(n[:40], "-")
	}
	if n == "" {
		n = "app"
	}
	return n
}

// DockerRunFlag is how an app here takes a flag of docker run, as an
// Unraid template's extra parameters give them.
type DockerRunFlag struct {
	// Value says the flag takes a value, given after it or after an =.
	Value bool
	// Kept says the app keeps what the flag does, with a setting of its
	// own or because nothing here needs it; the others are left out, and
	// the import says so.
	Kept bool
}

// DockerRunFlags are the flags of docker run the containers module knows.
// Any other is left out without a value.
var DockerRunFlags = map[string]DockerRunFlag{
	"--device": {Value: true, Kept: true}, "--restart": {Value: true, Kept: true}, "-m": {Value: true, Kept: true},
	"--memory": {Value: true, Kept: true}, "--memory-reservation": {Value: true, Kept: true}, "--cpus": {Value: true, Kept: true},
	"--pids-limit": {Value: true, Kept: true}, "--shm-size": {Value: true, Kept: true}, "--cap-add": {Value: true, Kept: true},
	"-h": {Value: true, Kept: true}, "--hostname": {Value: true, Kept: true}, "-u": {Value: true, Kept: true},
	"--user": {Value: true, Kept: true}, "-w": {Value: true, Kept: true}, "--workdir": {Value: true, Kept: true},
	"-e": {Value: true, Kept: true}, "--env": {Value: true, Kept: true}, "-l": {Value: true, Kept: true},
	"--label": {Value: true, Kept: true}, "--ip": {Value: true, Kept: true}, "--ip6": {Value: true, Kept: true},
	"--dns": {Value: true, Kept: true}, "--add-host": {Value: true, Kept: true}, "--tmpfs": {Value: true, Kept: true},
	"--health-cmd": {Value: true, Kept: true}, "--health-interval": {Value: true, Kept: true},
	"--health-timeout": {Value: true, Kept: true}, "--health-start-period": {Value: true, Kept: true},
	"--health-retries": {Value: true, Kept: true},
	"--privileged":     {Kept: true}, "--no-healthcheck": {Kept: true}, "--rm": {Kept: true}, "-t": {Kept: true},
	"-i": {Kept: true}, "-it": {Kept: true}, "--tty": {Kept: true}, "--interactive": {Kept: true},
	// An NVIDIA GPU, which apps here don't get: the import says so in
	// words of its own.
	"--gpus": {Value: true}, "--runtime": {Value: true},
	"--log-opt": {Value: true}, "--log-driver": {Value: true}, "--mac-address": {Value: true}, "--security-opt": {Value: true},
	"--ulimit": {Value: true}, "--sysctl": {Value: true}, "--network": {Value: true}, "--net": {Value: true},
	"--memory-swap": {Value: true}, "--cpuset-cpus": {Value: true}, "--cpu-shares": {Value: true},
	"--init": {}, "--read-only": {},
}

// ShellWords splits a line into words as a shell would, such as a
// template's extra parameters: quotes keep spaces in a word, a backslash
// takes the next character as it is, and inside double quotes only before
// ", \, $ and `. It fails for a quote left open.
func ShellWords(s string) ([]string, error) {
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
