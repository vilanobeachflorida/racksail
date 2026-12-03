package network

import (
	"context"
	"errors"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

func TestHostNames(t *testing.T) {
	for _, tc := range []struct{ hostname, fqdn, host, domain string }{
		{"web1", "web1.example.com", "web1", "example.com"},
		{"web1.example.com", "web1.example.com", "web1", "example.com"},
		{"Web1", "Web1.Example.COM.", "web1", "example.com"},
		{"WEB1.EXAMPLE.COM", "", "web1", "example.com"},
		{"web1", "", "web1", ""},
		{"web1", "web1", "web1", ""},
		{"web1", "other.example.com", "web1", ""},
		{"my_host", "my_host.lan", "my-host", ""},
		{"", "", "server", ""},
		{"-x-", "", "x", ""},
		{strings.Repeat("a", 70), "", strings.Repeat("a", 63), ""},
		{"web1.not a domain", "", "web1", ""},
	} {
		host, domain := hostNames(tc.hostname, tc.fqdn)
		if host != tc.host || domain != tc.domain {
			t.Errorf("hostNames(%q, %q) = %q, %q, want %q, %q", tc.hostname, tc.fqdn, host, domain, tc.host, tc.domain)
		}
		if !domainLabelPattern.MatchString(host) {
			t.Errorf("hostNames(%q) gave %q, which isn't a host name", tc.hostname, host)
		}
	}
}

// A server whose /etc/hostname holds its fully qualified name, or capital
// letters, still gets its firewall and its settings on the first start.
func TestFirstStartWhateverTheHostnameIs(t *testing.T) {
	for _, name := range []string{"web1.example.com", "Web1"} {
		t.Run(name, func(t *testing.T) {
			e, _ := started(t, modulestest.Options{Machine: sim.New(sim.Options{Hostname: name})})
			s := settingsOf(t, e)
			if s.Spec.Hostname != "web1" {
				t.Errorf("settings = %+v", s.Spec)
			}
			if name == "web1.example.com" && s.Spec.Domain != "example.com" {
				t.Errorf("the domain = %q", s.Spec.Domain)
			}
			fw := firewallOf(t, e)
			if len(fw.Status.Open) == 0 {
				t.Errorf("the firewall opens nothing: %+v", fw.Status)
			}
			ruleset, _ := e.Machine.Backend().Firewall.Ruleset(context.Background())
			if !strings.Contains(string(ruleset), "policy drop") {
				t.Errorf("no firewall was applied:\n%s", ruleset)
			}
			waitFor(t, "the address records", func() bool {
				list, _ := listAll(context.Background(), e.Store, Address)
				return len(list) == 2
			})
		})
	}
}

// A server whose name has no domain, as Debian's cloud images come, gets
// its settings applied on the first start, with the host name alone in
// /etc/hosts.
func TestFirstStartWithoutADomain(t *testing.T) {
	e, _ := started(t, modulestest.Options{Machine: sim.New(sim.Options{Hostname: "racksail-cloud", NoDomain: true})})
	if s := settingsOf(t, e); s.Spec.Hostname != "racksail-cloud" || s.Spec.Domain != "" || s.Status.FQDN != "racksail-cloud" {
		t.Errorf("settings = %+v, %+v", s.Spec, s.Status)
	}
	hosts, err := e.Machine.Backend().Files.ReadFile(context.Background(), system.HostsFile, 1<<20)
	if err != nil || !strings.Contains(string(hosts), "127.0.1.1\tracksail-cloud\t"+system.HostsMarker) {
		t.Errorf("/etc/hosts = %q, %v", hosts, err)
	}
}

// A server converted with a fully qualified name in its answers, here one
// of Debian's cloud images, whose name has no domain, gets that name's
// domain in its settings on the first start, with the full name in
// /etc/hosts.
func TestFirstStartAfterConvertingWithAFullName(t *testing.T) {
	ctx := context.Background()
	machine := sim.New(sim.Options{Hostname: "racksail-cloud", NoDomain: true})
	files := machine.Backend().Files
	// /etc/hosts as cloud-init writes it, when it manages the file, for a
	// machine named without a domain.
	cloudHosts := "# Your system has configured 'manage_etc_hosts' as True.\n127.0.1.1 racksail-cloud racksail-cloud\n127.0.0.1 localhost\n\n# The following lines are desirable for IPv6 capable hosts\n::1 localhost ip6-localhost ip6-loopback\nff02::1 ip6-allnodes\nff02::2 ip6-allrouters\n"
	if err := files.WriteFile(ctx, system.HostsFile, []byte(cloudHosts), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	steps, err := installer.ConvertSteps(&installer.Answers{Format: 1, Mode: installer.ModeConvert, Hostname: "racksail-cloud.example.test"}, "/usr/bin/racksail")
	if err != nil {
		t.Fatal(err)
	}
	if err := installer.Convert(ctx, agent.NewLocal(machine.Backend(), nil), steps, nil); err != nil {
		t.Fatal(err)
	}
	e, _ := started(t, modulestest.Options{Machine: machine})
	if s := settingsOf(t, e); s.Spec.Hostname != "racksail-cloud" || s.Spec.Domain != "example.test" || s.Status.FQDN != "racksail-cloud.example.test" {
		t.Errorf("settings = %+v, %+v", s.Spec, s.Status)
	}
	hosts, err := files.ReadFile(ctx, system.HostsFile, 1<<20)
	want := strings.Replace(cloudHosts, "127.0.1.1 racksail-cloud racksail-cloud", "127.0.1.1\tracksail-cloud.example.test racksail-cloud\t"+system.HostsMarker, 1)
	if err != nil || string(hosts) != want {
		t.Errorf("/etc/hosts = %q, %v, want %q", hosts, err, want)
	}
}

// The firewall set up on the first start keeps SSH open on every port sshd
// listens on.
func TestFirstStartOpensSSHWhereItListens(t *testing.T) {
	machine := sim.New(sim.Options{})
	ctx := context.Background()
	files := machine.Backend().Files
	if err := files.Mkdir(ctx, "/etc/ssh", 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
		t.Fatal(err)
	}
	if err := files.Mkdir(ctx, "/etc/ssh/sshd_config.d", 0o755, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := files.WriteFile(ctx, sshdConfig, []byte("Include /etc/ssh/sshd_config.d/*.conf\n#Port 22\nPasswordAuthentication no\n"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := files.WriteFile(ctx, "/etc/ssh/sshd_config.d/50-port.conf", []byte("Port 2222\nListenAddress [::]:2223\n"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	e, _ := started(t, modulestest.Options{Machine: machine})
	fw := firewallOf(t, e)
	if fw.Spec.SSH.Port != 2222 || !slices.Equal(fw.Spec.SSH.Ports, []int{2223}) {
		t.Errorf("the firewall's SSH ports = %d, %v", fw.Spec.SSH.Port, fw.Spec.SSH.Ports)
	}
	waitFor(t, "SSH to be open on both ports", func() bool {
		return slices.ContainsFunc(firewallOf(t, e).Status.Open, func(o OpenPort) bool { return o.Description == "SSH" && o.Ports == "2222, 2223" })
	})
	ruleset, err := machine.Backend().Firewall.Ruleset(ctx)
	if err != nil || !strings.Contains(string(ruleset), "2223") {
		t.Errorf("ruleset = %s, %v", ruleset, err)
	}
}

// A server whose package lists can't be downloaded yet on the first start,
// so nftables can't be installed, gets its firewall once they can be,
// without waiting for the next resync.
func TestFirstStartAppliesTheFirewallOnceItCan(t *testing.T) {
	ctx := context.Background()
	machine := sim.New(sim.Options{NoPackageLists: true})
	for range 100 {
		machine.FailNext("packages.update_index", "", errors.New("Temporary failure resolving 'deb.debian.org'"))
	}
	e, _ := start(t, modulestest.Options{Machine: machine})
	// Whatever applies the firewall on the first start fails: the firewall
	// itself, and the addresses recorded with the settings.
	waitFor(t, "the first applies to fail", func() bool {
		fw, err := singleton(ctx, e.Store, Firewall)
		if err != nil || fw == nil || fw.Status.Phase != store.PhaseFailed {
			return false
		}
		addresses, err := listAll(ctx, e.Store, Address)
		if err != nil || len(addresses) == 0 {
			return false
		}
		for _, a := range addresses {
			if a.Status.Phase != store.PhaseFailed {
				return false
			}
		}
		return true
	})
	for machine.Backend().Packages.UpdateIndex(ctx) != nil {
	}
	waitFor(t, "the firewall to be applied", func() bool {
		return firewallOf(t, e).Status.Phase == store.PhaseReady
	})
	ruleset, _ := machine.Backend().Firewall.Ruleset(ctx)
	if !strings.Contains(string(ruleset), "policy drop") {
		t.Errorf("no firewall was applied:\n%s", ruleset)
	}
}

func TestReadSSHPorts(t *testing.T) {
	files := map[string]string{
		"/etc/ssh/sshd_config": "# defaults\nInclude /etc/ssh/sshd_config.d/*.conf\nInclude extra.conf\n" +
			"Port 2222\nport=2223\nListenAddress 0.0.0.0\nListenAddress [::]:2224\nListenAddress 192.0.2.1:2222\n" +
			"Match User backup\n  Port 9999\n",
		"/etc/ssh/sshd_config.d/10-a.conf": "Port 4444 # the first\n",
		"/etc/ssh/sshd_config.d/20-b.conf": "Include /etc/ssh/sshd_config.d/*.conf\n",
		"/etc/ssh/extra.conf":              "Port 5555\n",
	}
	read := func(p string) ([]byte, error) {
		data, ok := files[p]
		if !ok {
			return nil, system.ErrNotFound
		}
		return []byte(data), nil
	}
	list := func(dir string) ([]string, error) {
		var out []string
		for p := range files {
			if path.Dir(p) == dir {
				out = append(out, path.Base(p))
			}
		}
		return out, nil
	}
	ports, err := ReadSSHPorts(read, list)
	if err != nil {
		t.Fatal(err)
	}
	if want := []int{4444, 5555, 2222, 2223, 2224}; !slices.Equal(ports, want) {
		t.Errorf("ports = %v, want %v", ports, want)
	}
	delete(files, "/etc/ssh/sshd_config")
	if _, err := ReadSSHPorts(read, list); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("without sshd_config: %v", err)
	}
}
