package installer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/packaging/motd"
)

var update = flag.Bool("update", false, "rewrite golden files")

func TestParseAnswers(t *testing.T) {
	a, err := ParseAnswers([]byte(`
format: 1
mode: install
hostname: web1.example.test
network: {mode: static, address: 203.0.113.10/24, gateway: 203.0.113.1, dns: [9.9.9.9]}
disks: {layout: mirror, devices: [/dev/sda, /dev/sdb], confirmWipe: true}
account: {username: admin, sshKeys: ["ssh-ed25519 AAAAC3Nza admin@example"]}
`))
	if err != nil {
		t.Fatal(err)
	}
	if a.Mode != ModeInstall || a.Network.Gateway != "203.0.113.1" || len(a.Disks.Devices) != 2 {
		t.Errorf("answers = %+v", a)
	}
	bad := map[string]string{
		"gateway off network":  "format: 1\nmode: install\nnetwork: {mode: static, address: 203.0.113.10/24, gateway: 198.51.100.1}\ndisks: {layout: single, devices: [/dev/sda], confirmWipe: true}\naccount: {username: admin, githubKeys: someone}\n",
		"mirror with one disk": "format: 1\nmode: install\nnetwork: {mode: dhcp}\ndisks: {layout: mirror, devices: [/dev/sda], confirmWipe: true}\naccount: {username: admin, githubKeys: someone}\n",
		"no wipe confirmation": "format: 1\nmode: install\nnetwork: {mode: dhcp}\ndisks: {layout: single, devices: [/dev/sda]}\naccount: {username: admin, githubKeys: someone}\n",
		"no admin credentials": "format: 1\nmode: install\nnetwork: {mode: dhcp}\ndisks: {layout: single, devices: [/dev/sda], confirmWipe: true}\naccount: {username: admin}\n",
		"plain password":       "format: 1\nmode: install\nnetwork: {mode: dhcp}\ndisks: {layout: single, devices: [/dev/sda], confirmWipe: true}\naccount: {username: admin, passwordHash: hunter2}\n",
		"restore without repo": "format: 1\nmode: restore\nnetwork: {mode: dhcp}\ndisks: {layout: single, devices: [/dev/sda]}\naccount: {username: admin, githubKeys: someone}\n",
		"unknown key":          "format: 1\nmode: convert\nhostnmae: x\n",
	}
	for name, doc := range bad {
		if _, err := ParseAnswers([]byte(doc)); err == nil {
			t.Errorf("%s: should fail", name)
		}
	}
	if _, err := ParseAnswers([]byte("format: 1\nmode: convert\n")); err != nil {
		t.Errorf("converting only needs the mode: %v", err)
	}
}

func TestUnitsGolden(t *testing.T) {
	units, err := Units("/usr/local/bin/racksail")
	if err != nil {
		t.Fatal(err)
	}
	var all bytes.Buffer
	for _, name := range UnitNames() {
		all.WriteString("### " + name + "\n")
		all.Write(units[name])
		all.WriteString("\n")
	}
	golden := filepath.Join("testdata", "units.golden")
	if *update {
		if err := os.WriteFile(golden, all.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("%v (run go test -update)", err)
	}
	if !bytes.Equal(all.Bytes(), want) {
		t.Errorf("units differ from %s:\n%s", golden, all.String())
	}
	if _, err := Units("racksail"); err == nil {
		t.Error("a relative binary path must be refused")
	}
}

func TestConvertOnTheSimulatedServer(t *testing.T) {
	ctx := context.Background()
	m := sim.New(sim.Options{Hostname: "old", MemoryBytes: 4 << 30})
	client := agent.NewLocal(m.Backend(), nil)
	b := m.Backend()
	// A server set up with its own time zone moves to UTC.
	if _, err := b.Exec.Run(ctx, system.Command{Path: "/usr/bin/timedatectl", Args: []string{"set-timezone", "America/New_York"}}); err != nil {
		t.Fatal(err)
	}
	// The server's /etc/hosts, as Debian's installer wrote it.
	debianHosts := "127.0.0.1\tlocalhost\n127.0.1.1\told.example.org\told\n\n# The following lines are desirable for IPv6 capable hosts\n::1     localhost ip6-localhost ip6-loopback\nff02::1 ip6-allnodes\nff02::2 ip6-allrouters\n"
	if err := b.Files.WriteFile(ctx, system.HostsFile, []byte(debianHosts), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	steps, err := ConvertSteps(&Answers{Format: 1, Mode: ModeConvert, Hostname: "web1.example.test"}, "/usr/bin/racksail")
	if err != nil {
		t.Fatal(err)
	}
	var titles []string
	if err := Convert(ctx, client, steps, func(i int, s Step) { titles = append(titles, s.Title) }); err != nil {
		t.Fatal(err)
	}
	if len(titles) != 8 {
		t.Errorf("steps = %v", titles)
	}
	// The kernel, the network and the clock get Racksail's defaults, with a
	// connection tracking table sized to the memory.
	for k, want := range map[string]string{
		"net.ipv4.tcp_congestion_control": "bbr",
		"net.core.default_qdisc":          "fq",
		"net.netfilter.nf_conntrack_max":  "262144",
	} {
		if got, err := b.Sysctl.Get(ctx, k); err != nil || got != want {
			t.Errorf("%s = %q, %v; want %q", k, got, err, want)
		}
	}
	if conf, err := b.Files.ReadFile(ctx, system.KernelSysctlFile, 0); err != nil || !bytes.Contains(conf, []byte("net.ipv4.tcp_congestion_control = bbr")) {
		t.Errorf("%s = %q, %v", system.KernelSysctlFile, conf, err)
	}
	for _, p := range []string{system.ModulesLoadFile, system.ZramGeneratorFile, system.TimesyncdDropIn} {
		if _, err := b.Files.Stat(ctx, p); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	if st, _ := b.Units.Status(ctx, "systemd-zram-setup@zram0.service"); !st.Active() {
		t.Errorf("zram swap isn't on: %+v", st)
	}
	if facts, _ := b.Facts.Facts(ctx); facts.Timezone != "UTC" {
		t.Errorf("time zone = %q", facts.Timezone)
	}
	if st, _ := b.Units.Status(ctx, "systemd-timesyncd.service"); !st.Active() || st.UnitFileState != "enabled" {
		t.Errorf("timesyncd = %+v", st)
	}
	// The server's screen and SSH logins show Racksail's status.
	if script, err := b.Files.ReadFile(ctx, motd.Path, 0); err != nil || !bytes.Equal(script, motd.Script) {
		t.Errorf("%s = %q, %v", motd.Path, script, err)
	}
	if dropIn, err := b.Files.ReadFile(ctx, motd.ConsoleDropInPath, 0); err != nil || !bytes.Contains(dropIn, []byte("ExecStart=-/usr/bin/racksail console")) {
		t.Errorf("%s = %q, %v", motd.ConsoleDropInPath, dropIn, err)
	}
	if h, _ := b.Network.Hostname(ctx); h != "web1" {
		t.Errorf("hostname = %q", h)
	}
	// The full name is set in /etc/hosts, in place of the old one, and the
	// rest of the file stays as it was.
	hosts, err := b.Files.ReadFile(ctx, system.HostsFile, 0)
	if want := strings.Replace(debianHosts, "127.0.1.1\told.example.org\told", "127.0.1.1\tweb1.example.test web1\t"+system.HostsMarker, 1); err != nil || string(hosts) != want {
		t.Errorf("/etc/hosts = %q, %v, want %q", hosts, err, want)
	}
	if facts, err := agent.GetFacts.Call(ctx, client, agent.Empty{}, agent.CallOptions{}); err != nil || facts.FQDN != "web1.example.test" {
		t.Errorf("the fully qualified name = %q, %v", facts.FQDN, err)
	}
	unit, err := b.Units.ReadUnit(ctx, PanelUnit)
	if err != nil || !strings.Contains(string(unit), "User=racksail") {
		t.Errorf("panel unit = %q, %v", unit, err)
	}
	st, _ := b.Units.Status(ctx, PanelUnit)
	if !st.Active() || st.UnitFileState != "enabled" {
		t.Errorf("panel = %+v", st)
	}
	if st, _ := b.Units.Status(ctx, EdgeSocket); !st.Active() || st.SubState != "listening" || st.UnitFileState != "enabled" {
		t.Errorf("the edge's socket waits for the panel: %+v", st)
	}
	if st, _ := b.Units.Status(ctx, PanelSocket); !st.Active() || st.SubState != "listening" || st.UnitFileState != "enabled" {
		t.Errorf("the panel's socket waits for the edge: %+v", st)
	}
	if st, _ := b.Units.Status(ctx, EdgeUnit); st.Active() {
		t.Errorf("the edge itself only starts when it gets routes: %+v", st)
	}
	if _, err := b.Files.Stat(ctx, "/opt/racksail/runtimes"); err != nil {
		t.Errorf("directories: %v", err)
	}
	// Converting twice changes nothing.
	m.ResetCalls()
	if err := Convert(ctx, client, steps, nil); err != nil {
		t.Fatal(err)
	}
	for _, c := range m.Calls() {
		if c.Op == "write" || c.Op == "mkdir" || c.Op == "create_user" || c.Op == "install" || c.Op == "restart" || c.Area == "sysctl" && c.Op == "set" {
			t.Errorf("a second conversion changed something: %v", c)
		}
	}
	if _, err := ConvertSteps(&Answers{Mode: ModeInstall}, "/usr/bin/racksail"); err == nil {
		t.Error("ConvertSteps only plans conversions")
	}
}

// Converting sets the answers' fully qualified name along with the host
// name, and a name without a domain leaves /etc/hosts as it is.
func TestConvertNamesTheServer(t *testing.T) {
	for name, want := range map[string]agent.HostnameInput{
		"web1":                        {Name: "web1"},
		"web1.example.test":           {Name: "web1", FQDN: "web1.example.test"},
		"racksail-cloud.example.test": {Name: "racksail-cloud", FQDN: "racksail-cloud.example.test"},
	} {
		steps, err := ConvertSteps(&Answers{Format: 1, Mode: ModeConvert, Hostname: name}, "/usr/bin/racksail")
		if err != nil {
			t.Fatal(err)
		}
		var got []agent.HostnameInput
		for _, s := range steps {
			for _, op := range s.Ops {
				if in, ok := op.Input.(agent.HostnameInput); ok && op.Op == agent.SetHostname.Name() {
					got = append(got, in)
				}
			}
		}
		if len(got) != 1 || got[0] != want {
			t.Errorf("%s: the names set = %+v, want %+v", name, got, want)
		}
	}
}

// The panel can't create the socket add-ons call it on, so a server
// starts racksail-addons.socket at boot, as it does the panel's other
// one, and converting starts it before the panel, which takes it from
// systemd. The simulated server already runs both, so the plan is read.
func TestServersStartTheAddonsSocketBeforeThePanel(t *testing.T) {
	steps, err := ConvertSteps(&Answers{Format: 1, Mode: ModeConvert}, "/usr/bin/racksail")
	if err != nil {
		t.Fatal(err)
	}
	var enabled, started []string
	for _, s := range steps {
		for _, op := range s.Ops {
			switch in := op.Input.(type) {
			case agent.UnitsInput:
				if op.Op == agent.EnableUnits.Name() {
					enabled = append(enabled, in.Names...)
				}
			case agent.UnitInput:
				if op.Op == agent.StartUnit.Name() {
					started = append(started, in.Name)
				}
			}
		}
	}
	for what, units := range map[string][]string{"converting": enabled, "installing": enabledUnits} {
		if !slices.Contains(units, AddonsSocket) || !slices.Contains(units, PanelSocket) {
			t.Errorf("%s enables %v, not both of the panel's sockets", what, units)
		}
	}
	if i := slices.Index(started, AddonsSocket); i < 0 || i > slices.Index(started, PanelUnit) {
		t.Errorf("converting starts %v, not %s before the panel", started, AddonsSocket)
	}
}

// ubuntu answers GetFacts as an Ubuntu machine would.
type ubuntu struct{ agent.Client }

func (u ubuntu) Call(ctx context.Context, op string, input json.RawMessage, opts agent.CallOptions) (json.RawMessage, error) {
	if op == agent.GetFacts.Name() {
		return json.Marshal(system.MachineFacts{OS: system.OSRelease{ID: "ubuntu", VersionID: "24.04"}})
	}
	return u.Client.Call(ctx, op, input, opts)
}

func TestConvertRefusesOtherSystems(t *testing.T) {
	client := ubuntu{agent.NewLocal(sim.New(sim.Options{}).Backend(), nil)}
	if err := Convert(context.Background(), client, nil, nil); !errors.Is(err, ErrNotDebian13) {
		t.Errorf("err = %v", err)
	}
}

const cryptHash = "$6$saltstring$svn8UoSVapNtMuq1ukKS4tPQd8iKwSMHWjl/O817G3uBnIFNjnQJuesI68u4OTLiBFdcbYEdFCoEOfaS35inz1"

func TestAdminHandover(t *testing.T) {
	for name, acct := range map[string]Account{
		"nobody":         {},
		"no credentials": {Username: "admin"},
	} {
		if _, ok, err := AdminHandover(&Answers{Account: acct}); ok || err != nil {
			t.Errorf("%s: handed over = %v, %v", name, ok, err)
		}
	}
	step, ok, err := AdminHandover(&Answers{Account: Account{Username: "admin", PasswordHash: cryptHash, SSHKeys: []string{"ssh-ed25519 AAAA admin@laptop"}}})
	if err != nil || !ok || step.Op != agent.WriteFile.Name() {
		t.Fatalf("handover = %+v, %v, %v", step, ok, err)
	}
	in, ok := step.Input.(agent.WriteFileInput)
	if !ok {
		t.Fatalf("the step writes %T", step.Input)
	}
	// Only the panel's user may read the account it's handed.
	if in.Path != system.StateDir+"/"+BootstrapFile || in.Mode != 0o600 || in.Owner.User != "racksail" {
		t.Errorf("written as %s %o %+v", in.Path, in.Mode, in.Owner)
	}
	var got handover
	if err := json.Unmarshal(in.Content, &got); err != nil {
		t.Fatal(err)
	}
	if got.Username != "admin" || got.PasswordHash != cryptHash || len(got.SSHKeys) != 1 {
		t.Errorf("handed over %+v", got)
	}
}

func TestConvertHandsTheAdminToThePanel(t *testing.T) {
	ctx := context.Background()
	m := sim.New(sim.Options{Hostname: "old"})
	answers := &Answers{Format: 1, Mode: ModeConvert, Account: Account{Username: "admin", PasswordHash: cryptHash}}
	steps, err := ConvertSteps(answers, "/usr/bin/racksail")
	if err != nil {
		t.Fatal(err)
	}
	var titles []string
	for _, s := range steps {
		titles = append(titles, s.Title)
	}
	if !strings.Contains(strings.Join(titles, "|"), "Hand the admin's account to the panel|Install Racksail's services") {
		t.Errorf("steps = %v", titles)
	}
	if err := Convert(ctx, agent.NewLocal(m.Backend(), nil), steps, nil); err != nil {
		t.Fatal(err)
	}
	files := m.Backend().Files
	path := system.StateDir + "/" + BootstrapFile
	data, err := files.ReadFile(ctx, path, 0)
	if err != nil {
		t.Fatal(err)
	}
	var got handover
	if err := json.Unmarshal(data, &got); err != nil || got.Username != "admin" || got.PasswordHash != cryptHash {
		t.Errorf("the panel was handed %s, %v", data, err)
	}
	if fi, err := files.Stat(ctx, path); err != nil || fi.Mode.Perm() != 0o600 || fi.Owner != "racksail" {
		t.Errorf("the handover file = %+v, %v", fi, err)
	}
}
