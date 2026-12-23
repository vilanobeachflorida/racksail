package backups

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

var update = flag.Bool("update", false, "rewrite golden files")

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	p := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(p, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("%v (run go test -update to create it)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from the golden file:\n--- got\n%s\n--- want\n%s", name, got, want)
	}
}

// command renders a run of restic as the agent runs it, one argument a
// line, so a golden file shows every property of the unit, of whichever
// release.
func command(c system.Command) []byte {
	var b strings.Builder
	b.WriteString(c.Path + "\n")
	for _, a := range c.Args {
		b.WriteString("  " + a + "\n")
	}
	b.WriteString("timeout " + c.Timeout.String() + "\n")
	return modulestest.AnyRelease([]byte(b.String()), "restic", resticRelease.Version)
}

var sftpRepo = Repo{
	Name: "offsite", Location: "sftp:racksail@backup.example.com:/backups/web1", Password: "7G2K-QW9D-ABCD-EFGH-JKMN-PQRS-TVWX-YZ01-2345",
	SSH: &SSHAccess{
		Host: "backup.example.com", Port: 2222, User: "racksail",
		PrivateKey: "-----BEGIN OPENSSH PRIVATE KEY-----\nAAAA\n-----END OPENSSH PRIVATE KEY-----", HostKey: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl",
	},
	UploadKiB: 5120, Compression: "max",
}

// A backup runs restic in a transient unit of the backups' slice at the
// lowest priority, sandboxed to write only its cache and the repository,
// reading read-only snapshots in the place of their subvolumes, with the
// SFTP server's key pinned and the upload limited.
func TestBackupUnit(t *testing.T) {
	u := unitRun{
		Unit: "racksail-backup-backup-offsite-0a1b2c3d", Description: "Back up to offsite", Repo: sftpRepo,
		Args:     []string{"backup", "--quiet", "--host=web1.example.com", "--tag=racksail", "--tag=policy:bkpol_1", "--", "/srv/racksail/accounts/acme"},
		Binds:    []agent.Snapshot{{Source: "/srv/racksail", Path: "/.snapshots/racksail/bkrun_01_acme/srv-0a1b2c3d"}},
		Priority: priorityIdle,
	}
	golden(t, "backup-unit.golden", command(u.Command()))
}

// A snapshot shown in the place of the subvolume that a repository is in
// too would leave the run a copy of the repository nothing can be written
// to. The run is shown the repository in its own directory then, and finds
// it there; one elsewhere is where it always is.
func TestBackupUnitBesideItsRepository(t *testing.T) {
	const dir = RunDir + "/racksail-backup-backup-disk-0a1b2c3d"
	u := unitRun{
		Unit: "racksail-backup-backup-disk-0a1b2c3d", Repo: Repo{Name: "disk", Location: LocalRepositories + "/disk", Password: sftpRepo.Password},
		Args: []string{"backup", "--", "/srv/racksail/media"},
		Binds: []agent.Snapshot{
			{Source: "/srv/racksail/media/films", Path: "/.snapshots/racksail/bkrun_01_server/srv-racksail-media-films-0a1b2c3d"},
			{Source: "/srv/racksail", Path: "/.snapshots/racksail/bkrun_01_server/srv-racksail-0a1b2c3d"},
		},
	}
	unit := string(command(u.Command()))
	for _, want := range []string{
		"\n  --property=BindPaths=/srv/racksail/backups/disk:" + dir + "/repository\n",
		"\n  --property=ReadWritePaths=" + CacheDir + "\n",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("the unit has no %q:\n%s", want, unit)
		}
	}
	if got := u.repository(); got != dir+"/repository" {
		t.Errorf("the run finds its repository at %s", got)
	}
	// Beside the subvolumes shown, it is where it is.
	u.Binds = u.Binds[:1]
	unit = string(command(u.Command()))
	if want := "\n  --property=ReadWritePaths=" + CacheDir + " /srv/racksail/backups/disk\n"; !strings.Contains(unit, want) || strings.Contains(unit, "BindPaths=/srv/racksail/backups") {
		t.Errorf("the unit has no %q:\n%s", want, unit)
	}
	if got := u.repository(); got != LocalRepositories+"/disk" {
		t.Errorf("the run finds its repository at %s", got)
	}
	// One reached over the network is no directory, whatever is shown.
	u.Repo, u.Binds = sftpRepo, []agent.Snapshot{{Source: "/srv/racksail", Path: "/.snapshots/racksail/bkrun_01_server/srv-racksail-0a1b2c3d"}}
	if got := u.repository(); got != sftpRepo.Location {
		t.Errorf("the run finds its repository at %s", got)
	}
}

// A restore someone waits for runs above the backups' priority, with the
// directory it restores into writable, and ends after its timeout.
func TestRestoreUnit(t *testing.T) {
	local := Repo{Name: "usb", Location: "/mnt/racksail/usb1/backups", Password: sftpRepo.Password, DownloadKiB: 10240}
	u := unitRun{
		Unit: "racksail-backup-restore-usb-0a1b2c3d", Description: "Restore from usb", Repo: local,
		Args:     []string{"restore", "9f2c4e1a", "--target=" + StagingDir + "/restore-01", "--verify", "--include=/srv/racksail/accounts/acme/sites/shop"},
		Writable: []string{StagingDir + "/restore-01"}, Priority: priorityRestore, Timeout: 6 * time.Hour,
	}
	golden(t, "restore-unit.golden", command(u.Command()))
}

// A restore to another disk finds the directory it restores into in its own,
// and restic starts only once that is seen to be the one that was made for
// it. What tells it isn't in what the unit runs, which everyone can read.
func TestRestoreUnitOnAnotherDisk(t *testing.T) {
	const mark = system.TreeTempPrefix + "0a1b2c3d4e5f60718293a4b5c6d7e8f9"
	in := RestoreInput{Repo: sftpRepo, Snapshot: "9f2c4e1a", Include: []string{"/mnt/racksail/films/media"}, Target: "/mnt/racksail/films/" + system.RestoreDir + "/restore-01", Foreground: true}
	u := in.run(mark, "--verify")
	u.Args[2] = strings.Replace(u.Args[2], u.Unit, "racksail-backup-restore-offsite-0a1b2c3d", 1)
	u.Unit, u.Timeout = "racksail-backup-restore-offsite-0a1b2c3d", longestJob
	unit := command(u.Command())
	golden(t, "restore-data-unit.golden", unit)
	if strings.Contains(string(unit), mark) {
		t.Error("the unit says what the directory is known by")
	}
}

// The environment restic runs with holds the repository, the key and the
// credentials the destination names, each quoted so systemd takes it as
// it is.
func TestEnvFile(t *testing.T) {
	r := Repo{
		Name: "wasabi", Location: "s3:https://s3.wasabisys.com/acme-backups/web1", Password: "7G2K-QW9D-ABCD-EFGH-JKMN-PQRS-TVWX-YZ01-2345",
		Env: map[string]string{"AWS_ACCESS_KEY_ID": "AKIAEXAMPLE", "AWS_SECRET_ACCESS_KEY": "it's$ecret"},
	}
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	if _, err := r.envFile(); err == nil {
		t.Error("a value with a quote and a dollar sign was written")
	}
	r.Env["AWS_SECRET_ACCESS_KEY"] = "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY"
	r.Env["RESTIC_REST_PASSWORD"] = "o'brien"
	out, err := r.envFile()
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "env.golden", out)
	if got := sftpRepo.SSH.knownHosts(); got != "[backup.example.com]:2222 "+sftpRepo.SSH.HostKey+"\n" {
		t.Errorf("known_hosts = %q", got)
	}
}

// Forgetting keeps each account's backups by the retention its plan or
// the policy gives it, in groups restic keeps apart by server and tags.
func TestForgetArgs(t *testing.T) {
	var b bytes.Buffer
	for _, g := range []struct {
		group ForgetGroup
		prune bool
	}{
		{ForgetGroup{Tags: []string{"racksail", "policy:bkpol_1"}, Keep: Retention{Daily: 7, Weekly: 4, Monthly: 6}}, false},
		{ForgetGroup{Tags: []string{"racksail", "policy:bkpol_1"}, Scopes: []string{"acct_1", "acct_2"}, Keep: Retention{Weekly: 2}}, true},
		{ForgetGroup{Tags: []string{"racksail", "policy:bkpol_1"}, Scopes: []string{"server"}}, false},
	} {
		b.WriteString(strings.Join(forgetArgs(g.group, g.prune), " ") + "\n")
	}
	golden(t, "forget.golden", b.Bytes())
}
