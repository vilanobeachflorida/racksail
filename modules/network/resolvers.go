package network

import (
	"context"
	"fmt"
	"net/netip"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
)

// An interface another networkd file configures by hand often names its
// DNS servers there too. Once Racksail's file wins, those would be gone, so
// taking the interface over takes them over with its addresses and routes.

// LinkResolversInput names the interfaces to read.
type LinkResolversInput struct {
	Interfaces []string `json:"interfaces" maxItems:"64" doc:"The interfaces whose DNS servers and search domains to read" example:"[\"enp1s0\"]"`
}

// Validate implements agent.Input.
func (in LinkResolversInput) Validate() error {
	if len(in.Interfaces) > 64 {
		return fmt.Errorf("name at most 64 interfaces")
	}
	for _, name := range in.Interfaces {
		if !sysctlInterface.MatchString(name) {
			return fmt.Errorf("%q isn't an interface's name", name)
		}
	}
	return nil
}

// LinkResolvers are the DNS servers and search domains a networkd file
// gives an interface.
type LinkResolvers struct {
	Interface string   `json:"interface" doc:"The interface"`
	File      string   `json:"file" doc:"The systemd-networkd file that configures it"`
	DNS       []string `json:"dns,omitempty" doc:"The DNS servers the file names"`
	Domains   []string `json:"domains,omitempty" doc:"The search and routing domains the file names"`
}

// LinkResolversResult lists what the files of the interfaces asked for
// name; an interface no file of someone else's configures isn't listed.
type LinkResolversResult struct {
	Links []LinkResolvers `json:"links,omitempty" doc:"Each interface's DNS servers and domains"`
}

// ReadLinkResolvers reads the DNS servers and domains the networkd files
// of other people's give interfaces, for taking those interfaces over.
var ReadLinkResolvers = agent.Register(agent.Def[LinkResolversInput, LinkResolversResult]{
	Name:    "network.LinkResolvers",
	Summary: "Read the DNS servers networkd files give interfaces",
	Description: "Reads the [Network] section of the systemd-networkd file that configures each interface named, when it isn't one of " +
		"Racksail's, and answers with the DNS servers and domains it names, which taking the interface over keeps.",
	ReadOnly: true,
	Run: func(ctx context.Context, env *agent.Env, in LinkResolversInput) (LinkResolversResult, error) {
		ifaces, err := env.System.Network.Interfaces(ctx)
		if err != nil {
			return LinkResolversResult{}, err
		}
		var out LinkResolversResult
		for _, ifc := range ifaces {
			if !slices.Contains(in.Interfaces, ifc.Name) || ifc.NetworkFile == "" {
				continue
			}
			dir, base := path.Split(ifc.NetworkFile)
			if !slices.Contains(networkdDirs, path.Clean(dir)) || !networkFileName.MatchString(base) || strings.HasPrefix(base, "50-racksail") {
				continue
			}
			data, err := env.System.Files.ReadFile(ctx, ifc.NetworkFile, 1<<20)
			if err != nil {
				continue
			}
			dns, domains := ParseResolvers(data)
			if len(dns)+len(domains) > 0 {
				out.Links = append(out.Links, LinkResolvers{Interface: ifc.Name, File: ifc.NetworkFile, DNS: dns, Domains: domains})
			}
		}
		return out, nil
	},
})

// ParseResolvers reads the DNS= and Domains= settings of a .network file's
// [Network] section as networkd does: each line adds its values, and an
// empty one forgets those before it. Only plain addresses are DNS servers
// here; a server named with a port, an interface or a name for TLS is left
// out, since an interface Racksail configures names addresses alone.
func ParseResolvers(data []byte) (dns, domains []string) {
	section := ""
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = line
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || section != "[Network]" {
			continue
		}
		values := strings.Fields(value)
		switch strings.TrimSpace(key) {
		case "DNS":
			if len(values) == 0 {
				dns = nil
			}
			for _, v := range values {
				if a, err := netip.ParseAddr(v); err == nil && a.Zone() == "" && !slices.Contains(dns, a.String()) {
					dns = append(dns, a.String())
				}
			}
		case "Domains":
			if len(values) == 0 {
				domains = nil
			}
			for _, v := range values {
				if validDomain(strings.TrimPrefix(v, "~")) && !slices.Contains(domains, v) {
					domains = append(domains, v)
				}
			}
		}
	}
	return dns, domains
}
