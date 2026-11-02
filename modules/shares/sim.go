package shares

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// What Samba's and the NFS server's programs do on a simulated server:
// testparm reads the configuration it is given, pdbedit and smbpasswd keep
// accounts in a file of the simulated machine, and smbcontrol and exportfs
// succeed while their services run. Shares can be tried, and tested, end
// to end that way.

// simPassdb is where the simulated password database is kept.
const simPassdb = "/var/lib/samba/private/passdb.tdb"

func init() {
	// Avahi and wsdd as Debian 13 ships them: Avahi's daemon runs as a user
	// of its own and reads the services in /etc/avahi/services, and wsdd's
	// package starts a wsdd of its own, which the module keeps stopped.
	sim.RegisterPackage("avahi-daemon", sim.PackageInfo{
		Version: "0.8-16", DownloadBytes: 90 << 10, InstalledBytes: 1 << 20,
		Units: []string{avahiUnit, avahiSocketUnit},
		Users: []sim.PackageUser{{Name: "avahi", Home: "/run/avahi-daemon"}},
		Dirs:  []string{"/etc/avahi", avahiServices},
	})
	sim.RegisterPackage("wsdd", sim.PackageInfo{
		Version: "2:0.8-2", DownloadBytes: 40 << 10, InstalledBytes: 150 << 10,
		Units: []string{debianWSDDUnit},
	})
	sim.RegisterProgram(testparmPath, simTestparm)
	sim.RegisterProgram(smbcontrolPath, simServiceControl("samba", smbdUnit))
	sim.RegisterProgram(exportfsPath, simServiceControl("nfs-kernel-server", nfsUnit))
	sim.RegisterProgram(pdbeditPath, simPdbedit)
	sim.RegisterProgram(smbpasswdPath, simSmbpasswd)
	sim.RegisterProgram(apacheBinary, simApache)
}

// simApache checks a configuration as apache2 -t -f does: it loads only
// what it can read, and needs somewhere to listen.
func simApache(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	if out, ok, err := simInstalled(ctx, m, "apache2", "apache2"); !ok || err != nil {
		return out, err
	}
	if len(cmd.Args) != 3 || cmd.Args[0] != "-t" || cmd.Args[1] != "-f" {
		return system.Output{ExitCode: 1, Stderr: []byte("usage: apache2 -t -f <config file>\n")}, nil
	}
	data, err := m.Backend().Files.ReadFile(ctx, cmd.Args[2], maxConfig)
	if err != nil {
		return system.Output{ExitCode: 1, Stderr: []byte("AH00526: Syntax error: could not open configuration file " + cmd.Args[2] + "\n")}, nil
	}
	opened := 0
	listens := false
	for i, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "Listen "):
			listens = true
		case strings.HasPrefix(line, "</"):
			opened--
		case strings.HasPrefix(line, "<"):
			opened++
		}
		if opened < 0 {
			return system.Output{ExitCode: 1, Stderr: []byte(fmt.Sprintf("AH00526: Syntax error on line %d: a section closes that never opened\n", i+1))}, nil
		}
	}
	if !listens || opened != 0 {
		return system.Output{ExitCode: 1, Stderr: []byte("AH00526: Syntax error: the configuration has no Listen or leaves a section open\n")}, nil
	}
	return system.Output{Stderr: []byte("Syntax OK\n")}, nil
}

// simInstalled fails like a missing program when its package isn't
// installed.
func simInstalled(ctx context.Context, m *sim.Machine, pkg, program string) (system.Output, bool, error) {
	installed, err := m.Backend().Packages.Installed(ctx, pkg)
	if err != nil {
		return system.Output{}, false, err
	}
	if len(installed) == 0 {
		return system.Output{ExitCode: 127, Stderr: []byte(program + ": command not found\n")}, false, nil
	}
	return system.Output{}, true, nil
}

func simTestparm(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	if out, ok, err := simInstalled(ctx, m, "samba", "testparm"); !ok || err != nil {
		return out, err
	}
	if len(cmd.Args) != 2 || cmd.Args[0] != "-s" {
		return system.Output{ExitCode: 1, Stderr: []byte("usage: testparm -s <config file>\n")}, nil
	}
	data, err := m.Backend().Files.ReadFile(ctx, cmd.Args[1], maxConfig)
	if err != nil {
		return system.Output{ExitCode: 1, Stderr: []byte("Can't load " + cmd.Args[1] + " - run testparm to debug it\n")}, nil
	}
	sections := 0
	for i, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "", strings.HasPrefix(line, "#"), strings.HasPrefix(line, ";"):
		case strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]"):
			sections++
		case strings.Contains(line, "="):
			if sections == 0 {
				return system.Output{ExitCode: 1, Stderr: []byte(fmt.Sprintf("Error loading services: line %d is outside any section\n", i+1))}, nil
			}
		default:
			return system.Output{ExitCode: 1, Stderr: []byte(fmt.Sprintf("Error loading services: line %d isn't a setting\n", i+1))}, nil
		}
	}
	return system.Output{Stdout: data, Stderr: []byte("Loaded services file OK.\n")}, nil
}

// simServiceControl answers for smbcontrol and exportfs: they reach their
// service, which must run.
func simServiceControl(pkg, unit string) sim.Program {
	return func(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
		if out, ok, err := simInstalled(ctx, m, pkg, cmd.Path); !ok || err != nil {
			return out, err
		}
		st, err := m.Backend().Units.Status(ctx, unit)
		if err != nil || !st.Active() {
			return system.Output{ExitCode: 1, Stderr: []byte(unit + " isn't running\n")}, nil
		}
		return system.Output{}, nil
	}
}

// simAccount is an account in the simulated password database: its line
// is the user, its flags and its password, where the flags are U, or D
// for one turned off, then L while a lockout holds it, then how many
// wrong passwords it was given when there were some, such as UL10.
type simAccount struct {
	user, password string
	disabled       bool
	locked         bool
	wrong          int
}

func (a simAccount) flags() string {
	f := "U"
	if a.disabled {
		f = "D"
	}
	if a.locked {
		f += "L"
	}
	if a.wrong > 0 {
		f += strconv.Itoa(a.wrong)
	}
	return f
}

// accountFlags are an account's flags as pdbedit lists them.
func (a simAccount) accountFlags() string {
	f := "U"
	if a.disabled {
		f = "DU"
	}
	if a.locked {
		f += "L"
	}
	return "[" + f + strings.Repeat(" ", 11-len(f)) + "]"
}

func simReadPassdb(ctx context.Context, m *sim.Machine) ([]simAccount, error) {
	data, err := m.Backend().Files.ReadFile(ctx, simPassdb, maxConfig)
	if errors.Is(err, system.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var accts []simAccount
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		f := strings.SplitN(line, ":", 3)
		if len(f) != 3 {
			continue
		}
		letters := strings.TrimRight(f[1], "0123456789")
		wrong, _ := strconv.Atoi(f[1][len(letters):])
		accts = append(accts, simAccount{user: f[0], disabled: strings.Contains(letters, "D"), locked: strings.Contains(letters, "L"), wrong: wrong, password: f[2]})
	}
	return accts, nil
}

func simWritePassdb(ctx context.Context, m *sim.Machine, accts []simAccount) error {
	var b strings.Builder
	for _, a := range accts {
		fmt.Fprintf(&b, "%s:%s:%s\n", a.user, a.flags(), a.password)
	}
	files := m.Backend().Files
	for _, dir := range []string{"/var/lib/samba", "/var/lib/samba/private"} {
		if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) && !errors.Is(err, fs.ErrExist) {
			return err
		}
	}
	return files.WriteFile(ctx, simPassdb, []byte(b.String()), 0o600, system.Owner{})
}

// simPolicies is where the simulated account policies are kept, one
// name=value a line.
const simPolicies = "/var/lib/samba/account_policy.tdb"

// simPolicyDefaults are Samba's account policies as it starts them.
var simPolicyDefaults = map[string]int{
	"min password length": 5, "password history": 0, "user must logon to change password": 0,
	"maximum password age": -1, "minimum password age": 0, "lockout duration": 30, "reset count minutes": 30,
	"bad lockout attempt": 0, "disconnect time": -1, "refuse machine password change": 0,
}

func simReadPolicies(ctx context.Context, m *sim.Machine) (map[string]int, error) {
	out := maps.Clone(simPolicyDefaults)
	data, err := m.Backend().Files.ReadFile(ctx, simPolicies, maxConfig)
	if errors.Is(err, system.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		if name, value, ok := strings.Cut(line, "="); ok {
			if n, err := strconv.Atoi(value); err == nil {
				out[name] = n
			}
		}
	}
	return out, nil
}

// simPolicy answers pdbedit -P, which reads an account policy, and with
// -C sets it.
func simPolicy(ctx context.Context, m *sim.Machine, args []string) (system.Output, error) {
	i := slices.Index(args, "-P")
	if i < 0 || i+1 >= len(args) {
		return system.Output{ExitCode: 1, Stderr: []byte("pdbedit: -P needs a policy's name\n")}, nil
	}
	name := args[i+1]
	policies, err := simReadPolicies(ctx, m)
	if err != nil {
		return system.Output{}, err
	}
	value, ok := policies[name]
	if !ok {
		return system.Output{ExitCode: 255, Stderr: []byte("No account policy by that name\n")}, nil
	}
	out := fmt.Sprintf("account policy %q description: as Samba describes it\n", name)
	j := slices.Index(args, "-C")
	if j < 0 {
		return system.Output{Stdout: []byte(out + fmt.Sprintf("account policy %q value is: %d\n", name, value))}, nil
	}
	if j+1 >= len(args) {
		return system.Output{ExitCode: 1, Stderr: []byte("pdbedit: -C needs a value\n")}, nil
	}
	next, err := strconv.Atoi(args[j+1])
	if err != nil {
		return system.Output{ExitCode: 255, Stderr: []byte("Unable to set policy \"" + name + "\"\n")}, nil
	}
	policies[name] = next
	var b strings.Builder
	for _, k := range slices.Sorted(maps.Keys(policies)) {
		fmt.Fprintf(&b, "%s=%d\n", k, policies[k])
	}
	files := m.Backend().Files
	if err := files.Mkdir(ctx, "/var/lib/samba", 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) && !errors.Is(err, fs.ErrExist) {
		return system.Output{}, err
	}
	if err := files.WriteFile(ctx, simPolicies, []byte(b.String()), 0o600, system.Owner{}); err != nil {
		return system.Output{}, err
	}
	out += fmt.Sprintf("account policy %q value was: %d\naccount policy %q value is now: %d\n", name, value, name, next)
	return system.Output{Stdout: []byte(out)}, nil
}

// simPassword reads a password typed twice on standard input.
func simPassword(stdin []byte) (string, bool) {
	lines := strings.Split(string(stdin), "\n")
	if len(lines) < 2 || lines[0] == "" || lines[0] != lines[1] {
		return "", false
	}
	return lines[0], true
}

func simPdbedit(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	if out, ok, err := simInstalled(ctx, m, "samba", "pdbedit"); !ok || err != nil {
		return out, err
	}
	args := cmd.Args
	if slices.Contains(args, "-P") {
		return simPolicy(ctx, m, args)
	}
	accts, err := simReadPassdb(ctx, m)
	if err != nil {
		return system.Output{}, err
	}
	user := ""
	if i := slices.Index(args, "-u"); i >= 0 && i+1 < len(args) {
		user = args[i+1]
	}
	i := slices.IndexFunc(accts, func(a simAccount) bool { return a.user == user })
	switch {
	case slices.Contains(args, "-L") && slices.Contains(args, "-v"):
		if i < 0 {
			return system.Output{ExitCode: 255, Stderr: []byte("Username not found!\n")}, nil
		}
		a := accts[i]
		out := fmt.Sprintf("Unix username:        %s\nNT username:          \nAccount Flags:        %s\nUser SID:             S-1-5-21-1-2-3-3000\n"+
			"Password last set:    Mon, 26 Oct 2026 10:00:00 UTC\nLast bad password   : 0\nBad password count  : %d\n"+
			"Logon hours         : FFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFF\n", user, a.accountFlags(), a.wrong)
		return system.Output{Stdout: []byte(out)}, nil
	case slices.Contains(args, "-L"):
		if i < 0 {
			return system.Output{ExitCode: 255, Stderr: []byte("Username not found!\n")}, nil
		}
		return system.Output{Stdout: []byte(user + ":1000:XXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXX:0123456789ABCDEF0123456789ABCDEF:" + accts[i].accountFlags() + ":LCT-00000000:\n")}, nil
	case slices.Contains(args, "-z") || slices.Contains(args, "-c"):
		if i < 0 {
			return system.Output{ExitCode: 255, Stderr: []byte("Username not found!\n")}, nil
		}
		if slices.Contains(args, "-z") {
			accts[i].wrong = 0
		}
		if j := slices.Index(args, "-c"); j >= 0 {
			if j+1 >= len(args) || !strings.HasPrefix(args[j+1], "[") || strings.Trim(args[j+1], "[]NDHLX ") != "" {
				return system.Output{ExitCode: 255, Stderr: []byte("Can only set [NDHLX] flags\n")}, nil
			}
			accts[i].disabled = strings.Contains(args[j+1], "D")
			accts[i].locked = strings.Contains(args[j+1], "L")
		}
		return system.Output{}, simWritePassdb(ctx, m, accts)
	case slices.Contains(args, "-a"):
		if _, err := m.Backend().Users.LookupUser(ctx, user); err != nil {
			return system.Output{ExitCode: 255, Stderr: []byte("Failed to add entry for user " + user + ".\n")}, nil
		}
		if i >= 0 {
			return system.Output{ExitCode: 255, Stderr: []byte("Unable to add user " + user + ". It already exists.\n")}, nil
		}
		pw, ok := simPassword(cmd.Stdin)
		if !ok {
			return system.Output{ExitCode: 255, Stderr: []byte("Mismatch - password unchanged.\n")}, nil
		}
		return system.Output{}, simWritePassdb(ctx, m, append(accts, simAccount{user: user, password: pw}))
	case slices.Contains(args, "-x"):
		if i < 0 {
			return system.Output{ExitCode: 255, Stderr: []byte("Failed to find entry for user " + user + ".\n")}, nil
		}
		return system.Output{}, simWritePassdb(ctx, m, slices.Delete(accts, i, i+1))
	}
	return system.Output{ExitCode: 1, Stderr: []byte("pdbedit: the simulator knows -L, -a, -x, -z, -c and -P\n")}, nil
}

func simSmbpasswd(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	if out, ok, err := simInstalled(ctx, m, "samba", "smbpasswd"); !ok || err != nil {
		return out, err
	}
	if len(cmd.Args) != 2 {
		return system.Output{ExitCode: 1, Stderr: []byte("smbpasswd: the simulator knows -s, -d and -e with a user\n")}, nil
	}
	accts, err := simReadPassdb(ctx, m)
	if err != nil {
		return system.Output{}, err
	}
	user := cmd.Args[1]
	i := slices.IndexFunc(accts, func(a simAccount) bool { return a.user == user })
	if i < 0 {
		return system.Output{ExitCode: 1, Stderr: []byte("Failed to find entry for user " + user + ".\n")}, nil
	}
	switch cmd.Args[0] {
	case "-s":
		pw, ok := simPassword(cmd.Stdin)
		if !ok {
			return system.Output{ExitCode: 1, Stderr: []byte("Mismatch - password unchanged.\n")}, nil
		}
		accts[i].password = pw
	case "-d":
		accts[i].disabled = true
	case "-e":
		accts[i].disabled = false
	default:
		return system.Output{ExitCode: 1, Stderr: []byte("smbpasswd: the simulator knows -s, -d and -e\n")}, nil
	}
	return system.Output{}, simWritePassdb(ctx, m, accts)
}
