package dns

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"net/netip"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Where the local resolver's configuration and the server's resolver
// settings are.
const (
	UnboundConfigFile = "/etc/unbound/unbound.conf.d/racksail.conf"
	ResolvConf        = "/etc/resolv.conf"
	// ResolvConfSaved keeps the server's resolver settings from before the
	// local resolver took over, to put back when it stops. It is in the
	// agent's own state, which the panel can't reach, since what it holds
	// becomes /etc/resolv.conf again, a link included.
	ResolvConfSaved = system.AgentStateDir + "/dns/resolv.conf.before"
	resolvConfMark  = "# Set by Racksail's DNS module"
)

// ResolverConfig is the local resolver's configuration. The agent renders
// Unbound's file from it.
type ResolverConfig struct {
	// Stubs are the server's own zones, which the resolver asks Knot DNS
	// for directly, so the server sees them before the world does.
	Stubs []string `json:"stubs,omitempty" doc:"The server's own zones, which the resolver asks this server's Knot DNS for directly"`
	// Forwarders are resolvers asked instead of the internet's name
	// servers.
	Forwarders []string `json:"forwarders,omitempty" doc:"Resolvers asked instead of the internet's name servers"`
}

// Validate checks the configuration before the agent writes it.
func (c ResolverConfig) Validate() error {
	var errs []error
	for _, z := range c.Stubs {
		if !validZoneName(z) {
			errs = append(errs, fmt.Errorf("%q isn't a zone's name", z))
		}
	}
	for _, f := range c.Forwarders {
		if a, err := netip.ParseAddr(f); err != nil || a.Zone() != "" {
			errs = append(errs, fmt.Errorf("%q isn't an address", f))
		}
	}
	return errors.Join(errs...)
}

// Render writes Unbound's configuration: it answers the server alone, on
// the loopback addresses, validates DNSSEC, and asks Knot DNS on this
// server for its own zones.
func (c ResolverConfig) Render() []byte {
	var b strings.Builder
	w := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }
	w("# Unbound, the server's own resolver, configured by Racksail.\n# Changes made here are replaced.\n\n")
	w("server:\n    interface: 127.0.0.1\n    interface: ::1\n    port: 53\n")
	w("    access-control: 127.0.0.0/8 allow\n    access-control: ::1/128 allow\n")
	w("    do-not-query-localhost: no\n    hide-identity: yes\n    hide-version: yes\n")
	w("    qname-minimisation: yes\n    prefetch: yes\n")
	// The server's own zones are trusted as they are: their DS records
	// may not be at the parent yet.
	for _, z := range c.Stubs {
		w("    domain-insecure: %q\n", z)
	}
	for _, z := range c.Stubs {
		w("\nstub-zone:\n    name: %q\n    stub-addr: %s\n", z, KnotLocal)
	}
	if len(c.Forwarders) > 0 {
		w("\nforward-zone:\n    name: \".\"\n")
		for _, f := range c.Forwarders {
			w("    forward-addr: %s\n", f)
		}
	}
	return []byte(b.String())
}

// renderResolvConf points the server at the local resolver first, keeping
// up to two of the resolvers it had as fallbacks for while the local one
// restarts, and its search domains and options.
func renderResolvConf(before []byte) []byte {
	var fallbacks, rest []string
	sc := bufio.NewScanner(bytes.NewReader(before))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		f := strings.Fields(line)
		switch {
		case len(f) == 0 || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";"):
		case f[0] == "nameserver" && len(f) >= 2:
			a, err := netip.ParseAddr(f[1])
			if err == nil && !a.IsLoopback() && len(fallbacks) < 2 {
				fallbacks = append(fallbacks, a.String())
			}
		case f[0] == "search" || f[0] == "domain" || f[0] == "options":
			rest = append(rest, strings.Join(f, " "))
		}
	}
	var b strings.Builder
	b.WriteString(resolvConfMark + ", which keeps the settings it replaced and puts them\n")
	b.WriteString("# back when the local resolver stops. Changes made here are replaced.\n")
	b.WriteString("nameserver 127.0.0.1\n")
	for _, f := range fallbacks {
		b.WriteString("nameserver " + f + "\n")
	}
	for _, r := range rest {
		b.WriteString(r + "\n")
	}
	return []byte(b.String())
}

// ours reports whether a resolv.conf is the one renderResolvConf wrote.
func ours(conf []byte) bool { return bytes.HasPrefix(conf, []byte(resolvConfMark)) }
