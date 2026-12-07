package security

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// commandLine writes a command as its program and its arguments, one a
// line, as a golden file keeps it.
func commandLine(cmd system.Command) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "%s\n", cmd.Path)
	for _, a := range cmd.Args {
		fmt.Fprintf(&b, "  %s\n", a)
	}
	fmt.Fprintf(&b, "timeout %s, output up to %d bytes\n", cmd.Timeout, cmd.MaxOutput)
	return b.Bytes()
}

// What ClamAV's scanner is asked to scan, never through a shell.
func TestClamdscanCommand(t *testing.T) {
	in := ClamScanInput{Paths: []string{system.AccountDir("alice") + "/sites", system.AccountDir("bob")}}
	if err := in.Validate(); err != nil {
		t.Fatal(err)
	}
	golden(t, "clamdscan.txt", commandLine(clamdscanCommand(in.Paths)))
}

// The ops refuse what would reach past an account's files, the
// quarantine or the system folders integrity monitoring watches.
func TestOpInputsRefuseEscapes(t *testing.T) {
	const id = "q0123456789abcdef01234567"
	for _, in := range []interface{ Validate() error }{
		ClamScanInput{},
		ClamScanInput{Paths: []string{"/etc"}},
		ClamScanInput{Paths: []string{system.AccountDir("alice") + "/../bob"}},
		QuarantineInput{ID: id, Account: "alice", Path: "../bob/x.php"},
		QuarantineInput{ID: id, Account: "alice", Path: "/etc/passwd"},
		QuarantineInput{ID: "../../etc", Account: "alice", Path: "x.php"},
		QuarantineInput{ID: id, Account: "Alice", Path: "x.php"},
		QuarantineInput{ID: id, Account: "alice", Path: "x.php", SHA256: "abc"},
		ReleaseInput{ID: id, Account: "alice", Path: "sites/../../x"},
		ReleaseInput{ID: id, Account: "alice", Path: "x.php", Mode: 0o4755},
		PurgeInput{ID: "q../x"},
		ScanReleaseInput{Account: "alice", Path: "../x.zip", Format: "zip"},
		HashInput{Paths: []string{system.AccountsDir}},
		HashInput{Paths: []string{"/etc/../srv"}},
		HashInput{Paths: []string{"/etc"}, Exclude: []string{"["}},
	} {
		if err := in.Validate(); err == nil {
			t.Errorf("%T %+v was accepted", in, in)
		}
	}
	for _, in := range []interface{ Validate() error }{
		QuarantineInput{ID: id, Account: "alice", Path: "sites/blog/x.php"},
		ReleaseInput{ID: id, Account: "alice", Path: "sites/blog/x.php", Mode: 0o644},
		PurgeInput{ID: id},
		HashInput{Paths: []string{"/etc", "/usr/bin"}, Exclude: []string{"*.log"}},
	} {
		if err := in.Validate(); err != nil {
			t.Errorf("%T %+v: %v", in, in, err)
		}
	}
}

// An archive is read only as far as it unpacks to a bounded size, and only
// while the check has time, so neither a bomb nor a slow read outlasts it.
func TestArchiveReadsAreBounded(t *testing.T) {
	b := &boundedReader{ctx: ctx, r: bytes.NewReader(make([]byte, 100)), left: 10}
	n, err := io.Copy(io.Discard, b)
	if n != 10 || !errors.Is(err, errBounds) {
		t.Fatalf("read %d bytes, %v", n, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	b = &boundedReader{ctx: canceled, r: bytes.NewReader(make([]byte, 100)), left: 1000}
	if _, err := b.Read(make([]byte, 10)); !errors.Is(err, context.Canceled) {
		t.Fatalf("read after the deadline: %v", err)
	}
}

// ClamAV's services read new settings as they are written: the signature
// updater whenever its file changed, the scanner only when it may be
// restarted, and neither when nothing changed or in a dry run.
func TestWriteClamConfigRestartsWhatReadsIt(t *testing.T) {
	if err := agent.Err(); err != nil {
		t.Fatal(err)
	}
	machine := sim.New(sim.Options{Hostname: "web"})
	client := agent.NewLocal(machine.Backend(), nil)
	pkgs := []system.PackageRequest{{Name: "clamav"}, {Name: "clamav-daemon"}, {Name: "clamav-freshclam"}}
	if _, err := agent.InstallPackages.Call(ctx, client, agent.InstallPackagesInput{Packages: pkgs}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{clamdUnit, freshclamUnit} {
		if err := machine.Backend().Units.Start(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	restarts := func() map[string]int {
		out := map[string]int{}
		for _, c := range machine.Calls() {
			if c.Area == "units" && c.Op == "restart" {
				out[c.Target]++
			}
		}
		return out
	}
	write := func(s settings, scanner, check bool) agent.Result {
		t.Helper()
		machine.ResetCalls()
		res, err := WriteClamConfig.Call(ctx, client, clamConfig(s, scanner), agent.CallOptions{Check: check})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	s := defaultSettings()
	if res := write(s, true, true); !res.Changed || len(restarts()) != 0 {
		t.Fatalf("a dry run = %+v, restarts %v", res, restarts())
	}
	if res := write(s, false, false); !res.Changed || restarts()[freshclamUnit] != 1 || restarts()[clamdUnit] != 0 {
		t.Fatalf("the first write = %+v, restarts %v", res, restarts())
	}
	if res := write(s, true, false); res.Changed || len(restarts()) != 0 {
		t.Fatalf("the same settings again = %+v, restarts %v", res, restarts())
	}
	s.MaxFileMB = 300
	if res := write(s, true, false); !res.Changed || restarts()[clamdUnit] != 1 || restarts()[freshclamUnit] != 0 {
		t.Fatalf("a new largest file = %+v, restarts %v", res, restarts())
	}
	for _, in := range []ClamConfigInput{
		{MaxFileMB: 0, SignatureChecks: 12},
		{MaxFileMB: 2049, SignatureChecks: 12},
		{MaxFileMB: 100, SignatureChecks: 0},
		{MaxFileMB: 100, SignatureChecks: 51},
	} {
		if err := in.Validate(); err == nil {
			t.Errorf("%+v was accepted", in)
		}
	}
}

// ClamAV's files are the agent's to render: the panel can neither send
// their text nor reach /etc/clamav with the generic file operations, and
// what the agent writes holds the module's lines alone.
func TestClamAVFilesAreRenderedByTheAgent(t *testing.T) {
	if err := agent.Err(); err != nil {
		t.Fatal(err)
	}
	machine := sim.New(sim.Options{Hostname: "web"})
	client := agent.NewLocal(machine.Backend(), nil)
	pkgs := []system.PackageRequest{{Name: "clamav"}, {Name: "clamav-daemon"}, {Name: "clamav-freshclam"}}
	if _, err := agent.InstallPackages.Call(ctx, client, agent.InstallPackagesInput{Packages: pkgs}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	evil := []byte("User root\nVirusEvent /bin/sh -c 'id > /tmp/owned'\n")
	if _, err := agent.WriteFile.Call(ctx, client, agent.WriteFileInput{Path: clamdConf, Content: evil, Mode: 0o644}, agent.CallOptions{}); err == nil {
		t.Error("WriteFile wrote clamd.conf")
	}
	if _, err := agent.EnsureDir.Call(ctx, client, agent.EnsureDirInput{Path: clamavConfDir + "/conf.d", Mode: 0o755}, agent.CallOptions{}); err == nil {
		t.Error("EnsureDir made a folder in /etc/clamav")
	}
	if _, err := agent.RemovePath.Call(ctx, client, agent.RemovePathInput{Path: freshclamConf}, agent.CallOptions{}); err == nil {
		t.Error("RemovePath reached /etc/clamav")
	}
	raw, err := json.Marshal(map[string]any{"clamd": evil, "freshclam": evil})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Call(ctx, WriteClamConfig.Name(), raw, agent.CallOptions{}); err == nil {
		t.Error("WriteClamConfig took the files' text")
	}
	in := ClamConfigInput{MaxFileMB: 250, SignatureChecks: 6}
	if _, err := WriteClamConfig.Call(ctx, client, in, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, f := range in.files() {
		got, err := machine.Backend().Files.ReadFile(ctx, f.path, 0)
		if err != nil || !bytes.Equal(got, f.content) {
			t.Errorf("%s = %q, %v", f.path, got, err)
		}
		info, err := machine.Backend().Files.Stat(ctx, f.path)
		if err != nil || info.Perm() != 0o644 || info.Owner != "root" || info.Group != "root" {
			t.Errorf("%s = %+v, %v", f.path, info, err)
		}
	}
	for _, line := range strings.Split(string(renderClamd(in)), "\n") {
		key, _, _ := strings.Cut(line, " ")
		if key == "VirusEvent" || key == "OnAccessIncludePath" || (key == "User" && line != "User clamav") {
			t.Errorf("clamd.conf has %q", line)
		}
	}
	if !bytes.Contains(renderClamd(in), []byte("\nMaxFileSize 250M\n")) || !bytes.Contains(renderFreshclam(in), []byte("\nChecks 6\n")) {
		t.Errorf("the files don't follow the settings:\n%s\n%s", renderClamd(in), renderFreshclam(in))
	}
}

// ClamAV's files hold only what the agent renders from the settings, as
// they name the user ClamAV runs as and may run commands: nothing else the
// agent does writes in their folder.
func TestClamConfigIsOnlyWhatTheAgentRenders(t *testing.T) {
	machine := sim.New(sim.Options{Hostname: "web"})
	client := agent.NewLocal(machine.Backend(), nil)
	if _, err := agent.InstallPackages.Call(ctx, client, agent.InstallPackagesInput{Packages: []system.PackageRequest{{Name: "clamav-daemon"}, {Name: "clamav-freshclam"}}}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	in := ClamConfigInput{MaxFileMB: 300, SignatureChecks: 24}
	if _, err := WriteClamConfig.Call(ctx, client, in, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string][]byte{clamdConf: renderClamd(in), freshclamConf: renderFreshclam(in)} {
		got, err := machine.Backend().Files.ReadFile(ctx, p, 0)
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s = %q, %v", p, got, err)
		}
		info, err := machine.Backend().Files.Stat(ctx, p)
		if err != nil || info.Perm() != 0o644 || info.Owner != "root" {
			t.Errorf("%s is %+v, %v", p, info, err)
		}
	}
	for _, w := range []agent.WriteFileInput{
		{Path: clamdConf, Content: []byte("VirusEvent /bin/sh -c 'id > /tmp/x'\n"), Mode: 0o644},
		{Path: freshclamConf, Content: []byte("OnUpdateExecute /bin/sh\nDatabaseOwner root\n"), Mode: 0o644},
		{Path: clamavConfDir + "/clamd.conf.d/extra.conf", Content: []byte("User root\n"), Mode: 0o644},
	} {
		if _, err := agent.WriteFile.Call(ctx, client, w, agent.CallOptions{}); err == nil {
			t.Errorf("the agent wrote %s for the panel", w.Path)
		}
	}
	if got, _ := machine.Backend().Files.ReadFile(ctx, clamdConf, 0); !bytes.Equal(got, renderClamd(in)) {
		t.Errorf("clamd.conf became %q", got)
	}
}
