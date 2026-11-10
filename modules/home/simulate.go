package home

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// The simulated server knows the module's software: NUT's upsc reads the
// UPSes ups.conf lists as on line power, networkd makes and removes the
// WireGuard interfaces its .netdev files describe, wg reports their peers,
// Headscale keeps its users, keys and devices in a file of its state, and
// lm-sensors reads the sensors of a small server. A simulated server has
// no network: the address echo services answer with its own addresses.

func init() {
	sim.RegisterPackage("nut", sim.PackageInfo{
		Version: "2.8.1-5", DownloadBytes: 1 << 20, InstalledBytes: 4 << 20,
		Units: []string{nutServerUnit, nutMonitorUnit, nutDriverTarget}, Users: []sim.PackageUser{{Name: nutGroup, Home: "/var/lib/nut"}},
	})
	sim.RegisterProgram(progUpsc, simUpsc)
	sim.RegisterProgram(progUpsmon, simUpsmon)
	sim.RegisterProgram(progUpsdrvctl, simDone)
	sim.RegisterProgram(progNetworkctl, simNetworkctl)
	sim.RegisterProgram(progWG, simWG)
	sim.RegisterProgram(progSensors, simSensors)
	sim.RegisterProgram(headscaleBinary(), simHeadscale)
	sim.RegisterDownload(addressServices[4][0], []byte("203.0.113.10\n"))
	sim.RegisterDownload(addressServices[6][0], []byte("2001:db8::10\n"))
}

func simExit(code int, format string, args ...any) (system.Output, error) {
	return system.Output{ExitCode: code, Stderr: []byte(fmt.Sprintf(format, args...) + "\n")}, nil
}

func simDone(context.Context, *sim.Machine, system.Command) (system.Output, error) {
	return system.Output{}, nil
}

// simInstalled reports whether a package is installed on the machine.
func simInstalled(ctx context.Context, m *sim.Machine, name string) bool {
	pkgs, err := m.Backend().Packages.Installed(ctx, name)
	return err == nil && len(pkgs) > 0
}

// simUPSNames are the UPSes ups.conf lists.
func simUPSNames(ctx context.Context, m *sim.Machine) []string {
	data, err := m.Backend().Files.ReadFile(ctx, nutDir+"/"+upsConf, 1<<20)
	if err != nil {
		return nil
	}
	var names []string
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			names = append(names, strings.Trim(line, "[]"))
		}
	}
	return names
}

// simUpsc answers for a UPS on line power, fully charged.
func simUpsc(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	if !simInstalled(ctx, m, "nut") {
		return system.Output{}, fmt.Errorf("%s: %w", cmd.Path, system.ErrNotFound)
	}
	if len(cmd.Args) != 1 {
		return simExit(1, "Error: give the UPS as name@host")
	}
	name, host, _ := strings.Cut(cmd.Args[0], "@")
	if host == "localhost" && !slices.Contains(simUPSNames(ctx, m), name) {
		return simExit(1, "Error: Unknown UPS")
	}
	out := "battery.charge: 100\nbattery.runtime: 2460\nbattery.voltage: 27.0\ndevice.mfr: American Power Conversion\n" +
		"device.model: Back-UPS RS 1500G\ndevice.serial: 4B1920P12345\ninput.voltage: 230.0\noutput.voltage: 230.0\n" +
		"ups.load: 18\nups.realpower.nominal: 865\nups.status: OL\n"
	return system.Output{Stdout: []byte(out)}, nil
}

func simUpsmon(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	if !slices.Equal(cmd.Args, []string{"-c", "fsd"}) {
		return simExit(1, "upsmon: unknown command")
	}
	return system.Output{}, nil
}

// simNetDevs are the WireGuard interfaces networkd's files describe, with
// their peers' public keys.
func simNetDevs(ctx context.Context, m *sim.Machine) map[string][]string {
	files := m.Backend().Files
	out := map[string][]string{}
	entries, err := files.ReadDir(ctx, system.NetworkdDir)
	if err != nil {
		return out
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Path, ".netdev") {
			continue
		}
		data, err := files.ReadFile(ctx, e.Path, 1<<20)
		if err != nil {
			continue
		}
		u, err := system.ParseUnitFile(data)
		if err != nil {
			continue
		}
		name, kind := "", ""
		var peers []string
		for _, s := range u.Sections {
			for _, en := range s.Entries {
				switch {
				case s.Name == "NetDev" && en.Key == "Name":
					name = en.Value
				case s.Name == "NetDev" && en.Key == "Kind":
					kind = en.Value
				case s.Name == "WireGuardPeer" && en.Key == "PublicKey":
					peers = append(peers, en.Value)
				}
			}
		}
		if kind == "wireguard" && name != "" {
			out[name] = peers
		}
	}
	return out
}

// simNetworkctl makes and removes the simulated WireGuard interfaces, as
// /sys/class/net shows them.
func simNetworkctl(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	files := m.Backend().Files
	if len(cmd.Args) == 0 {
		return simExit(1, "networkctl: no command")
	}
	link := func(name string) string { return "/sys/class/net/" + name }
	switch cmd.Args[0] {
	case "reload":
		devs := simNetDevs(ctx, m)
		for _, dir := range []string{"/sys", "/sys/class", "/sys/class/net"} {
			if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
				return system.Output{}, err
			}
		}
		for name := range devs {
			if err := files.Mkdir(ctx, link(name), 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
				return system.Output{}, err
			}
		}
		return system.Output{}, nil
	case "delete":
		if len(cmd.Args) != 2 {
			return simExit(1, "networkctl: delete takes an interface")
		}
		if _, err := files.Stat(ctx, link(cmd.Args[1])); errors.Is(err, system.ErrNotFound) {
			return simExit(1, "Failed to resolve interface %q: No such device", cmd.Args[1])
		}
		return system.Output{}, files.RemoveAll(ctx, link(cmd.Args[1]))
	case "reconfigure":
		if len(cmd.Args) != 2 {
			return simExit(1, "networkctl: reconfigure takes an interface")
		}
		if _, err := files.Stat(ctx, link(cmd.Args[1])); err != nil {
			return simExit(1, "Failed to resolve interface %q: No such device", cmd.Args[1])
		}
		return system.Output{}, nil
	}
	return simExit(1, "networkctl: unknown command %s", cmd.Args[0])
}

// simWG answers wg show <interface> dump from the interface's key and
// netdev: its peers have never connected.
func simWG(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	if !simInstalled(ctx, m, "wireguard-tools") {
		return system.Output{}, fmt.Errorf("%s: %w", cmd.Path, system.ErrNotFound)
	}
	if len(cmd.Args) != 3 || cmd.Args[0] != "show" || cmd.Args[2] != "dump" {
		return simExit(1, "Usage: wg show <interface> dump")
	}
	iface := cmd.Args[1]
	peers, ok := simNetDevs(ctx, m)[iface]
	if _, err := m.Backend().Files.Stat(ctx, "/sys/class/net/"+iface); !ok || err != nil {
		return simExit(1, "Unable to access interface: No such device")
	}
	key, _, err := readServerKey(ctx, m.Backend().Files, iface)
	if err != nil {
		return system.Output{}, err
	}
	pub, err := key.PublicKey()
	if err != nil {
		return system.Output{}, err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s\t%s\t%d\toff\n", key, pub, defaultVPNPort)
	for _, p := range peers {
		fmt.Fprintf(&b, "%s\t(none)\t(none)\t(none)\t0\t0\t0\toff\n", p)
	}
	return system.Output{Stdout: []byte(b.String())}, nil
}

// simSensors answers sensors -j for a small server: a CPU with two cores,
// an NVMe drive and a board with two fans.
func simSensors(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	if !simInstalled(ctx, m, "lm-sensors") {
		return system.Output{}, fmt.Errorf("%s: %w", cmd.Path, system.ErrNotFound)
	}
	out := `{
  "coretemp-isa-0000": {"Adapter": "ISA adapter",
    "Package id 0": {"temp1_input": 48.0, "temp1_max": 80.0, "temp1_crit": 100.0, "temp1_crit_alarm": 0.0},
    "Core 0": {"temp2_input": 46.0, "temp2_max": 80.0, "temp2_crit": 100.0, "temp2_crit_alarm": 0.0},
    "Core 1": {"temp3_input": 47.0, "temp3_max": 80.0, "temp3_crit": 100.0, "temp3_crit_alarm": 0.0}},
  "nvme-pci-0100": {"Adapter": "PCI adapter",
    "Composite": {"temp1_input": 39.9, "temp1_max": 84.8, "temp1_min": -5.2, "temp1_crit": 84.8, "temp1_alarm": 0.0}},
  "nct6798-isa-0290": {"Adapter": "ISA adapter",
    "CPU fan": {"fan2_input": 1180.0, "fan2_min": 300.0, "fan2_alarm": 0.0},
    "Case fan": {"fan1_input": 820.0, "fan1_min": 0.0, "fan1_alarm": 0.0},
    "Vcore": {"in0_input": 0.92, "in0_min": 0.0, "in0_max": 1.74, "in0_alarm": 0.0}}
}
`
	return system.Output{Stdout: []byte(out)}, nil
}

// simHeadscaleState is what the simulated Headscale keeps.
type simHeadscaleState struct {
	NextUser uint64   `json:"nextUser"`
	NextKey  uint64   `json:"nextKey"`
	Users    []hsUser `json:"users"`
	Keys     []hsKey  `json:"keys"`
	Nodes    []hsNode `json:"nodes"`
}

const simHeadscaleFile = headscaleState + "/simulated.json"

func loadHeadscale(ctx context.Context, m *sim.Machine) (*simHeadscaleState, error) {
	st := &simHeadscaleState{NextUser: 1, NextKey: 1}
	data, err := m.Backend().Files.ReadFile(ctx, simHeadscaleFile, 4<<20)
	if errors.Is(err, system.ErrNotFound) {
		return st, nil
	}
	if err != nil {
		return nil, err
	}
	return st, json.Unmarshal(data, st)
}

func (st *simHeadscaleState) save(ctx context.Context, m *sim.Machine) error {
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return m.Backend().Files.WriteFile(ctx, simHeadscaleFile, data, 0o600, system.Owner{User: headscaleUser, Group: headscaleUser})
}

// simHeadscale answers Headscale's command for the users, keys and devices
// it keeps, as the real one prints them with --output json.
func simHeadscale(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	fail := func(format string, args ...any) (system.Output, error) {
		raw, _ := json.Marshal(map[string]string{"error": fmt.Sprintf(format, args...)})
		return system.Output{ExitCode: 1, Stderr: raw}, nil
	}
	args := cmd.Args
	if len(args) < 2 || args[0] != "--config" || args[1] != headscaleConfig {
		return fail("loading configuration: no config file")
	}
	st, err := m.Backend().Units.Status(ctx, headscaleUnit)
	if err != nil || !st.Active() {
		return fail("connecting to headscale: the socket isn't there")
	}
	args = args[2:]
	flags := map[string]string{}
	var words []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		// A flag may carry its value after an equals sign, as cobra reads it.
		if name, value, ok := strings.Cut(a, "="); ok && strings.HasPrefix(name, "--") {
			flags[name] = value
			continue
		}
		switch a {
		case "--reusable", "--ephemeral", "--force":
			flags[a] = "true"
		case "--output", "--user", "--expiration", "--tags", "--id", "--identifier", "--display-name", "--email", "--routes":
			if i+1 < len(args) {
				flags[a] = args[i+1]
				i++
			}
		default:
			words = append(words, a)
		}
	}
	if flags["--output"] != "json" {
		return fail("simulated headscale only prints JSON")
	}
	state, err := loadHeadscale(ctx, m)
	if err != nil {
		return system.Output{}, err
	}
	now := &hsTime{Seconds: time.Now().Unix()}
	print := func(v any) (system.Output, error) {
		raw, err := json.MarshalIndent(v, "", "\t")
		return system.Output{Stdout: raw}, err
	}
	saved := func(v any) (system.Output, error) {
		if err := state.save(ctx, m); err != nil {
			return system.Output{}, err
		}
		return print(v)
	}
	userByID := func(id string) (int, bool) {
		n, err := strconv.ParseUint(id, 10, 64)
		if err != nil {
			return -1, false
		}
		i := slices.IndexFunc(state.Users, func(u hsUser) bool { return u.ID == n })
		return i, i >= 0
	}
	switch strings.Join(words, " ") {
	case "users list":
		return print(state.Users)
	case "nodes list":
		nodes := state.Nodes
		if u := flags["--user"]; u != "" {
			nodes = slices.DeleteFunc(slices.Clone(nodes), func(n hsNode) bool { return n.User == nil || n.User.Name != u })
		}
		return print(nodes)
	case "preauthkeys list":
		// Headscale lists a key by its prefix, never the secret after it.
		listed := slices.Clone(state.Keys)
		for i, k := range listed {
			if rest, ok := strings.CutPrefix(k.Key, keyScheme); ok && len(rest) > keyPrefixLength {
				listed[i].Key = keyScheme + rest[:keyPrefixLength] + "-***"
			}
		}
		return print(listed)
	case "users destroy":
		i, ok := userByID(flags["--identifier"])
		if !ok {
			return fail("user not found")
		}
		if slices.ContainsFunc(state.Nodes, func(n hsNode) bool { return n.User != nil && n.User.ID == state.Users[i].ID }) {
			return fail("user has nodes")
		}
		state.Users = slices.Delete(state.Users, i, i+1)
		return saved(map[string]string{"Result": "User destroyed"})
	case "preauthkeys create":
		i, ok := userByID(flags["--user"])
		if !ok {
			return fail("user not found")
		}
		hours, err := time.ParseDuration(flags["--expiration"])
		if err != nil {
			return fail("invalid expiration")
		}
		user := state.Users[i]
		secret := sha256.Sum256(fmt.Appendf(nil, "%d-%d", state.NextKey, time.Now().UnixNano()))
		k := hsKey{
			User: &user, ID: state.NextKey, Key: fmt.Sprintf("%ssim%09d-%x", keyScheme, state.NextKey, secret),
			Reusable: flags["--reusable"] == "true", Ephemeral: flags["--ephemeral"] == "true",
			Expiration: &hsTime{Seconds: time.Now().Add(hours).Unix()}, CreatedAt: now,
		}
		if t := flags["--tags"]; t != "" {
			k.ACLTags = strings.Split(t, ",")
		}
		state.NextKey++
		state.Keys = append(state.Keys, k)
		return saved(k)
	case "preauthkeys expire":
		id, _ := strconv.ParseUint(flags["--id"], 10, 64)
		i := slices.IndexFunc(state.Keys, func(k hsKey) bool { return k.ID == id })
		if i < 0 {
			return fail("key not found")
		}
		state.Keys[i].Expiration = now
		return saved(map[string]string{})
	case "nodes delete":
		id, _ := strconv.ParseUint(flags["--identifier"], 10, 64)
		i := slices.IndexFunc(state.Nodes, func(n hsNode) bool { return n.ID == id })
		if i < 0 {
			return fail("node not found")
		}
		state.Nodes = slices.Delete(state.Nodes, i, i+1)
		return saved(map[string]string{"Result": "Node deleted"})
	case "nodes approve-routes":
		id, _ := strconv.ParseUint(flags["--identifier"], 10, 64)
		i := slices.IndexFunc(state.Nodes, func(n hsNode) bool { return n.ID == id })
		if i < 0 {
			return fail("node not found")
		}
		state.Nodes[i].ApprovedRoutes = nil
		if r := flags["--routes"]; r != "" {
			state.Nodes[i].ApprovedRoutes = strings.Split(r, ",")
		}
		return saved(state.Nodes[i])
	}
	if len(words) == 3 && words[0] == "users" && words[1] == "create" {
		name := words[2]
		if slices.ContainsFunc(state.Users, func(u hsUser) bool { return u.Name == name }) {
			return fail("user already exists")
		}
		u := hsUser{ID: state.NextUser, Name: name, DisplayName: flags["--display-name"], Email: flags["--email"], CreatedAt: now}
		state.NextUser++
		state.Users = append(state.Users, u)
		return saved(u)
	}
	return fail("unknown command %q", path.Join(words...))
}

// simJoinNode joins a device to the simulated Headscale of a machine,
// signed in with one of a user's keys, as tailscale up would.
func simJoinNode(ctx context.Context, m *sim.Machine, user, hostname string, routes ...string) (uint64, error) {
	state, err := loadHeadscale(ctx, m)
	if err != nil {
		return 0, err
	}
	i := slices.IndexFunc(state.Users, func(u hsUser) bool { return u.Name == user })
	if i < 0 {
		return 0, fmt.Errorf("headscale has no user %s", user)
	}
	owner := state.Users[i]
	id := uint64(len(state.Nodes) + 1)
	for slices.ContainsFunc(state.Nodes, func(n hsNode) bool { return n.ID == id }) {
		id++
	}
	state.Nodes = append(state.Nodes, hsNode{
		ID: id, Name: hostname, GivenName: hostname, User: &owner, Online: true,
		IPAddresses: []string{fmt.Sprintf("100.64.0.%d", id), fmt.Sprintf("fd7a:115c:a1e0::%d", id)},
		LastSeen:    &hsTime{Seconds: time.Now().Unix()}, CreatedAt: &hsTime{Seconds: time.Now().Unix()},
		AvailableRoutes: routes,
	})
	return id, state.save(ctx, m)
}
