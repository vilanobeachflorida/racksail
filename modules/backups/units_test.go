package backups

import (
	"context"
	"errors"
	"io/fs"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// Retention keeps the newest of each period for as many periods as it
// says, as restic's forget does, and never empties a set.
func TestKeepOf(t *testing.T) {
	start := time.Date(2026, 10, 1, 2, 0, 0, 0, time.UTC)
	var list []dated
	for i := range 40 {
		list = append(list, dated{ID: start.AddDate(0, 0, i).Format("01-02"), Time: start.AddDate(0, 0, i)})
	}
	kept := keepOf(list, Retention{Daily: 3, Weekly: 2, Monthly: 2})
	var ids []string
	for id := range kept {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	// The newest three days, whose newest are also the newest of the last
	// two weeks, and the newest of October.
	if want := []string{"10-31", "11-07", "11-08", "11-09"}; !slices.Equal(ids, want) {
		t.Errorf("kept %v, want %v", ids, want)
	}
	if kept := keepOf(list, Retention{}); len(kept) != 1 || !kept["11-09"] {
		t.Errorf("a retention that keeps nothing in particular kept %v", kept)
	}
	if kept := keepOf(list[:2], Retention{Last: 5}); len(kept) != 2 {
		t.Errorf("keeping more than there are kept %v", kept)
	}
}

// Work is spread out: each ID has a moment of its own, the same every
// day, within the hour or the backup window.
func TestScheduleSpreads(t *testing.T) {
	s := defaultSettings()
	created := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	moments := map[time.Duration]bool{}
	for _, id := range []string{"bkpol_a", "bkpol_b", "bkpol_c", "bkpol_d"} {
		first := nextDue(FrequencyDaily, id, time.Time{}, created, s)
		if !first.After(created) {
			t.Errorf("%s first runs at %v, before it was made", id, first)
		}
		offset := first.Sub(first.Truncate(24 * time.Hour))
		if offset < time.Hour || offset >= 6*time.Hour {
			t.Errorf("%s runs at %v, outside the window", id, offset)
		}
		moments[offset] = true
		if next := nextDue(FrequencyDaily, id, first, created, s); next.Sub(first) != 24*time.Hour {
			t.Errorf("%s runs again %v later", id, next.Sub(first))
		}
		hourly := nextDue(FrequencyHourly, id, first, created, s)
		if d := hourly.Sub(first); d <= 0 || d > time.Hour {
			t.Errorf("%s's hourly backup comes %v after", id, d)
		}
		weekly := nextDue(FrequencyWeekly, id, time.Time{}, created, s)
		if again := nextDue(FrequencyWeekly, id, weekly, created, s); again.Sub(weekly) != 7*24*time.Hour {
			t.Errorf("%s's weekly backup comes again %v later", id, again.Sub(weekly))
		}
		check := monthlyDue(id, time.Time{}, created, s)
		if again := monthlyDue(id, check, created, s); again.Month() == check.Month() || again.Day() != check.Day() {
			t.Errorf("%s's monthly check comes on %v, then %v", id, check, again)
		}
	}
	if len(moments) < 3 {
		t.Errorf("four policies start at only %d moments", len(moments))
	}
	if at := nextEvery("bksched_a", 60, time.Time{}, created); !at.Equal(created) {
		t.Errorf("a schedule that never ran is due at %v", at)
	}
	last := created.Add(-10 * time.Minute)
	if at := nextEvery("bksched_a", 15, last, created); at.Sub(last) <= 0 || at.Sub(last) > 15*time.Minute {
		t.Errorf("every 15 minutes is due %v after the last", at.Sub(last))
	}
}

// The backup key is written in groups with a checksum, read back however
// it was typed, and gives the same fingerprint and age recipient each time.
func TestBackupKey(t *testing.T) {
	key, err := newBackupKey()
	if err != nil {
		t.Fatal(err)
	}
	groups := strings.Split(key, "-")
	if len(groups) != keyGroups {
		t.Fatalf("the key has %d groups: %s", len(groups), key)
	}
	typed := strings.ToLower(strings.Join(groups, " "))
	typed = strings.NewReplacer("0", "o", "1", "l").Replace(typed)
	if got, ok := normalizeKey(typed); !ok || got != key {
		t.Errorf("typed back as %q: %q %v", typed, got, ok)
	}
	wrong := []byte(strings.ReplaceAll(key, "-", ""))
	wrong[3] = map[bool]byte{true: 'A', false: 'B'}[wrong[3] != 'A']
	if _, ok := normalizeKey(string(wrong)); ok {
		t.Error("a key with a wrong character passed its checksum")
	}
	if _, ok := normalizeKey(key[:len(key)-5]); ok {
		t.Error("a key missing its last group was taken")
	}
	// The kind's description, which the API reference carries, says the
	// same: the whole key is typed back.
	if d := Key.Info().Description; !strings.Contains(d, "types the whole key back") {
		t.Errorf("the backup key's kind describes the ceremony as %q", d)
	}
	if fp := keyFingerprint(key); len(fp) != 9 || fp[4] != '-' || fp != keyFingerprint(key) {
		t.Errorf("fingerprint = %q", fp)
	}
	recipient, err := keyRecipient(key)
	if err != nil {
		t.Fatal(err)
	}
	again, _ := keyRecipient(key)
	if again != recipient || !strings.HasPrefix(recipient, "age1") {
		t.Errorf("recipient = %q, then %q", recipient, again)
	}
	// What is encrypted to the recipient opens with the key's identity.
	sealed, err := encryptSecrets(capabilities.ArchiveSecretsFile{Format: capabilities.ArchiveFormat, Secrets: []capabilities.ArchiveSecret{{Item: "db", Name: "password", Value: "s3cret"}}}, []string{recipient})
	if err != nil {
		t.Fatal(err)
	}
	id, err := keyIdentity(key)
	if err != nil {
		t.Fatal(err)
	}
	opened, err := decryptSecrets(sealed, id)
	if err != nil || len(opened.Secrets) != 1 || opened.Secrets[0].Value != "s3cret" {
		t.Errorf("opened %+v, %v", opened, err)
	}
	other, err := newBackupKey()
	if err != nil {
		t.Fatal(err)
	}
	if id, err = keyIdentity(other); err != nil {
		t.Fatal(err)
	}
	if _, err := decryptSecrets(sealed, id); err == nil {
		t.Error("another key's identity opened the secrets")
	}
}

// Each ceremony is one person's, waits half an hour, and ends once its
// key is typed back, but not when it is only checked.
func TestCeremonies(t *testing.T) {
	c := newCeremonies()
	now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	id, cer, err := c.begin("user:ann", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.take(id, "user:bob", cer.Key, now); !ErrCeremonyGone.Is(err) {
		t.Errorf("someone else took Ann's key: %v", err)
	}
	if _, err := c.check(id, "user:ann", "not the key", now); !ErrCeremonyTyped.Is(err) {
		t.Errorf("a wrong key: %v", err)
	}
	if key, err := c.check(id, "user:ann", strings.ToLower(cer.Key), now); err != nil || key != cer.Key {
		t.Errorf("checking = %q, %v", key, err)
	}
	if _, err := c.take(id, "user:ann", cer.Key, now.Add(ceremonyTTL+time.Second)); !ErrCeremonyGone.Is(err) {
		t.Errorf("a ceremony past its time: %v", err)
	}
	id, cer, _ = c.begin("user:ann", now)
	if key, err := c.take(id, "user:ann", cer.Key, now); err != nil || key != cer.Key {
		t.Fatalf("taking = %q, %v", key, err)
	}
	if _, err := c.take(id, "user:ann", cer.Key, now); !ErrCeremonyGone.Is(err) {
		t.Errorf("a ceremony was taken twice: %v", err)
	}
	// Beginning again ends the ceremony a person had.
	first, _, _ := c.begin("user:ann", now)
	second, cer2, _ := c.begin("user:ann", now)
	if _, err := c.check(first, "user:ann", cer2.Key, now); !ErrCeremonyGone.Is(err) {
		t.Errorf("an earlier ceremony stayed: %v", err)
	}
	if _, err := c.check(second, "user:ann", cer2.Key, now); err != nil {
		t.Error(err)
	}
}

// What restic prints is read as it prints it: its JSON lines, with the
// errors it went on past.
func TestResticOutput(t *testing.T) {
	sum, problems, err := parseBackup([]byte(`{"message_type":"status","percent_done":0.5}
{"message_type":"error","error":{"message":"permission denied"},"during":"archival","item":"/srv/racksail/accounts/acme/secret"}
{"message_type":"summary","files_new":3,"data_added":1024,"data_added_packed":512,"total_files_processed":10,"total_bytes_processed":4096,"snapshot_id":"9f2c4e1a00112233"}
`), nil)
	if err != nil || sum.SnapshotID != "9f2c4e1a00112233" || sum.DataAddedPacked != 512 || len(problems) != 1 || !strings.Contains(problems[0], "permission denied") {
		t.Errorf("backup = %+v %v %v", sum, problems, err)
	}
	if _, _, err := parseBackup([]byte(`{"message_type":"status"}`), nil); err == nil {
		t.Error("a backup without a summary was taken as done")
	}
	if r, err := parseRestore([]byte(`{"message_type":"summary","total_files":2,"files_restored":2,"total_bytes":10,"bytes_restored":10}`)); err != nil || r.FilesRestored != 2 {
		t.Errorf("restore = %+v %v", r, err)
	}
	entries, truncated, err := parseLs([]byte(`{"time":"2026-10-26T02:00:00Z","struct_type":"snapshot","id":"9f2c"}
{"name":"shop","type":"dir","path":"/srv/racksail/accounts/acme/sites/shop","struct_type":"node"}
{"name":"index.php","type":"file","path":"/srv/racksail/accounts/acme/sites/shop/index.php","size":12,"struct_type":"node"}
{"name":"wp-config.php","type":"file","path":"/srv/racksail/accounts/acme/sites/shop/wp-config.php","size":40,"struct_type":"node"}
`), 2)
	if err != nil || len(entries) != 2 || !truncated || entries[1].Name != "index.php" {
		t.Errorf("ls = %+v %v %v", entries, truncated, err)
	}
	kept, removed, err := parseForget([]byte(`[{"tags":["racksail"],"keep":[{"id":"aa"}],"remove":[{"id":"bb"},{"id":"cc"}]},{"remove":[{"id":"dd"}]}]`))
	if err != nil || len(kept) != 1 || kept[0].ID != "aa" || !slices.Equal(removed, []string{"bb", "cc", "dd"}) {
		t.Errorf("forget = %v %v %v", kept, removed, err)
	}
	keys := parseKeyscan([]byte("# backup.example.com:22 SSH-2.0-OpenSSH_9.6\nbackup.example.com ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl\nbackup.example.com ssh-rsa not-base64!\n"))
	if len(keys) != 1 || keys[0].Type != "ssh-ed25519" || !strings.HasPrefix(keys[0].Fingerprint, "SHA256:") {
		t.Errorf("keyscan = %+v", keys)
	}
	if got := lastLine([]byte("Fatal: unable to open config file\nFinished with result: exit-code\n")); got != "Fatal: unable to open config file" {
		t.Errorf("last line = %q", got)
	}
}

// Only locations restic reaches as Racksail means it to are taken, and
// nothing that would change how restic runs.
func TestRepoValidation(t *testing.T) {
	good := Repo{Name: "offsite", Location: "/mnt/racksail/usb1/backups", Password: strings.Repeat("k", 20)}
	for _, r := range []Repo{
		good,
		{Name: "s3", Location: "s3:https://s3.amazonaws.com/acme/web1", Password: good.Password, Env: map[string]string{"AWS_ACCESS_KEY_ID": "AK"}},
		{Name: "b2", Location: "b2:acme-backups:web1", Password: good.Password},
		{Name: "rest", Location: "rest:https://backup.example.com:8000/web1", Password: good.Password},
		sftpRepo,
	} {
		if err := r.Validate(); err != nil {
			t.Errorf("%s: %v", r.Location, err)
		}
	}
	for _, r := range []Repo{
		{Name: "root", Location: "/mnt/racksail", Password: good.Password},
		{Name: "etc", Location: "/etc/racksail", Password: good.Password},
		{Name: "dots", Location: "/mnt/racksail/usb1/../../etc", Password: good.Password},
		{Name: "plain", Location: "rest:http://backup.example.com/web1", Password: good.Password},
		{Name: "creds", Location: "s3:https://key:secret@s3.amazonaws.com/acme", Password: good.Password},
		{Name: "env", Location: good.Location, Password: good.Password, Env: map[string]string{"RESTIC_CACHE_DIR": "/tmp"}},
		{Name: "short", Location: good.Location, Password: "short"},
		{Name: "sftp", Location: "sftp:racksail@backup.example.com:/backups", Password: good.Password},
		{Name: "Bad Name", Location: good.Location, Password: good.Password},
		{Name: "limit", Location: good.Location, Password: good.Password, UploadKiB: -1},
	} {
		if err := r.Validate(); err == nil {
			t.Errorf("%s (%s) was taken", r.Name, r.Location)
		}
	}
	if err := (BackupInput{Repo: good, Paths: []string{"/etc/shadow"}, Tags: []string{"racksail"}, Host: "web1"}).Validate(); err == nil {
		t.Error("a backup of a path Racksail doesn't read was taken")
	}
	if err := (BackupInput{Repo: good, Paths: []string{"/srv/racksail/accounts/acme"}, Tags: []string{"racksail"}, Host: "web1"}).Validate(); err != nil {
		t.Error(err)
	}
	bind := BackupInput{Repo: good, Paths: []string{"/srv/racksail/accounts/acme"}, Tags: []string{"racksail"}, Host: "web1",
		Binds: []agent.Snapshot{{Source: "/srv/racksail", Path: "/.snapshots/racksail/chg_01/srv-0a1b2c3d"}}}
	if err := bind.Validate(); err == nil {
		t.Error("a snapshot a change set took was shown in place of its subvolume")
	}
	if err := (RestoreInput{Repo: good, Snapshot: "9f2c4e1a", Target: "/srv/racksail/accounts/acme"}).Validate(); err == nil {
		t.Error("a restore straight into an account's directory was taken; restores go through the staging")
	}
	if err := (PlaceInput{From: StagingDir + "/restore-1/srv/racksail/accounts/acme", To: WorkDir + "/cache"}).Validate(); err == nil {
		t.Error("restored data was placed in the backups' own directories")
	}
}

// A run's credentials, and the environment file systemd reads as root to
// start restic, are in a directory of root's alone, made so again whatever
// was there, which no general file operation reaches, and they go when the
// run ends.
func TestRunsKeepTheirCredentialsOutOfReach(t *testing.T) {
	m := newMachine()
	files := m.Backend().Files
	for _, dir := range []string{system.RuntimesDir + "/restic", resticDir()} {
		if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	// A directory someone else made where the runs keep their files.
	if err := files.Mkdir(ctx, RunDir, 0o777, system.Owner{User: "racksail", Group: "racksail"}); err != nil {
		t.Fatal(err)
	}
	local := agent.NewLocal(m.Backend(), quiet)
	var envFile string
	var dir, env system.FileInfo
	var held []byte
	m.SetProgram("/usr/bin/systemd-run", func(ctx context.Context, _ *sim.Machine, cmd system.Command) (system.Output, error) {
		for _, arg := range cmd.Args {
			if v, ok := strings.CutPrefix(arg, "--property=EnvironmentFile="); ok {
				envFile = v
			}
		}
		var err error
		if dir, err = files.Stat(ctx, RunDir); err != nil {
			return system.Output{}, err
		}
		if env, err = files.Stat(ctx, envFile); err != nil {
			return system.Output{}, err
		}
		if held, err = files.ReadFile(ctx, envFile, 0); err != nil {
			return system.Output{}, err
		}
		return system.Output{Stdout: []byte("[]")}, nil
	})
	repo := Repo{Name: "usb", Location: "/mnt/racksail/usb1/backups", Password: strings.Repeat("k", 20)}
	if _, err := ListSnapshots.Call(ctx, local, SnapshotsInput{Repo: repo}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(envFile, RunDir+"/") || !strings.Contains(string(held), "RESTIC_PASSWORD=") {
		t.Fatalf("restic ran with the environment file %q holding %q", envFile, held)
	}
	if dir.Owner != "root" || dir.Group != "root" || dir.Mode != fs.ModeDir|0o700 {
		t.Errorf("the runs kept their files in %+v", dir)
	}
	if env.Owner != "root" || env.Mode.Perm() != 0o600 {
		t.Errorf("the run's environment file is %+v", env)
	}
	if _, err := files.Stat(ctx, path.Dir(envFile)); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("the run's files outlived it: %v", err)
	}
	for name, call := range map[string]func() error{
		"writing the environment file": func() error {
			_, err := agent.WriteFile.Call(ctx, local, agent.WriteFileInput{Path: envFile, Content: []byte("RESTIC_PASSWORD_COMMAND=/bin/sh\n"), Mode: 0o600}, agent.CallOptions{})
			return err
		},
		"reading the environment file": func() error {
			_, err := agent.ReadFile.Call(ctx, local, agent.ReadFileInput{Path: envFile}, agent.CallOptions{})
			return err
		},
		"opening the runs' directory": func() error {
			_, err := agent.EnsureDir.Call(ctx, local, agent.EnsureDirInput{Path: RunDir, Mode: 0o777}, agent.CallOptions{})
			return err
		},
		"making a run's directory": func() error {
			_, err := agent.EnsureDir.Call(ctx, local, agent.EnsureDirInput{Path: path.Dir(envFile), Mode: 0o700}, agent.CallOptions{})
			return err
		},
		"linking a run's directory": func() error {
			_, err := agent.EnsureSymlink.Call(ctx, local, agent.EnsureSymlinkInput{Path: path.Dir(envFile), Target: system.StateDir}, agent.CallOptions{})
			return err
		},
	} {
		if err := call(); !errors.Is(err, agent.ErrInvalidInput) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if res, err := RemoveRunFiles.Call(ctx, local, agent.Empty{}, agent.CallOptions{}); err != nil || !res.Changed {
		t.Errorf("removing what the runs keep = %+v, %v", res, err)
	}
	if _, err := files.Stat(ctx, RunDir); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("what the runs keep is still there: %v", err)
	}
}
