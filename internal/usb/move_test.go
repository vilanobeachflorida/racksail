package usb

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// withStick plugs the stick a server runs from in, with one image on it.
func (m *machine) withStick() {
	m.t.Helper()
	from, _ := newStick(m.t)
	if err := os.MkdirAll(filepath.Dir(m.path(testDevice)), 0o755); err != nil {
		m.t.Fatal(err)
	}
	if err := os.Rename(from.path(testDevice), m.path(testDevice)); err != nil {
		m.t.Fatal(err)
	}
	was := lockAt
	lockAt = filepath.Join(m.t.TempDir(), "stick.lock")
	m.t.Cleanup(func() { lockAt = was })
}

// onStick returns the settings the stick has.
func (m *machine) onStick() ([]Entry, Config) {
	m.t.Helper()
	s, err := Open(m.sys, testUUID)
	if err != nil {
		m.t.Fatal(err)
	}
	name, packed, err := s.Settings(m.t.Context())
	if err != nil {
		m.t.Fatal(err)
	}
	if name == "" {
		return nil, Config{}
	}
	entries, cfg, err := Unpack(packed)
	if err != nil {
		m.t.Fatal(err)
	}
	return entries, cfg
}

// plugEmpty plugs an empty pool in.
func (m *machine) plugEmpty(uuid string) {
	m.t.Helper()
	if err := os.MkdirAll(m.path(system.DiskByUUIDDir+"/"+uuid), 0o755); err != nil {
		m.t.Fatal(err)
	}
}

func TestMoveNewServer(t *testing.T) {
	m := newServer(t, nil)
	m.withStick()
	begin(t, m, "1.2.3+20261215", 0)
	m.plugEmpty(testPool)
	m.write("/etc/hostname", "nas\n")
	m.write("/var/lib/racksail/state.db", "the admin's account")
	m.write("/etc/passwd", m.read("/etc/passwd")+"admin:x:4000:4000:Admin:/home/admin:/bin/bash\n")
	if err := SetAdmin(t.Context(), m.sys.Files, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := WritePlan(t.Context(), m.sys.Files, Plan{Pool: *btrfsPool()}); err != nil {
		t.Fatal(err)
	}
	if err := Move(t.Context(), m.sys, func(string) {}); err != nil {
		t.Fatal(err)
	}
	data := poolDevice + "/" + DataFolder
	if got := m.read(data + "/var-lib-racksail/state.db"); got != "the admin's account" {
		t.Errorf("the pool has the database %q", got)
	}
	if !strings.Contains(m.read(data+"/accounts/passwd"), "admin:x:4000:") {
		t.Error("the pool lacks the administrator")
	}
	entries, cfg := m.onStick()
	if cfg.Pool == nil || cfg.Pool.UUID != testPool || cfg.Admin != "admin" {
		t.Errorf("the stick says the data is at %+v", cfg)
	}
	if !slices.ContainsFunc(entries, func(e Entry) bool { return e.Path == "/etc/hostname" && string(e.Data) == "nas\n" }) {
		t.Error("the stick lacks the server's name")
	}

	// The next start finds it there.
	pool := m.path(poolDevice)
	m = newServer(t, &Config{Admin: "admin", Pool: btrfsPool()})
	m.plug(pool)
	if st := begin(t, m, "1.2.3+20261215", time.Second); st.Phase != PhaseReady || st.MoveProblem != "" {
		t.Errorf("the next start is %+v", st)
	}
	if got := m.read(PoolDir + "/" + DataFolder + "/var-lib-racksail/state.db"); got != "the admin's account" {
		t.Errorf("the server started with the database %q", got)
	}
}

func TestMoveToAnotherPool(t *testing.T) {
	const other = "11111111-2222-4333-8444-555566667777"
	m := newServer(t, &Config{Admin: "admin", Pool: btrfsPool()})
	m.withStick()
	m.plug("")
	begin(t, m, "1.2.3+20261215", time.Second)
	m.plugEmpty(other)
	old := PoolDir + "/" + DataFolder
	m.write(old+"/var-lib-racksail/state.db", "two years of work")
	missed := testSettings(t, "changed while the stick was away")
	m.write(old+"/settings/"+Named(41, missed), string(missed))
	to := Plan{Pool: Pool{Name: "fast", Type: PoolSingle, FSType: "xfs", UUID: other}}
	if err := WritePlan(t.Context(), m.sys.Files, to); err != nil {
		t.Fatal(err)
	}
	if err := Move(t.Context(), m.sys, func(string) {}); err != nil {
		t.Fatal(err)
	}
	if got := m.read(system.DiskByUUIDDir + "/" + other + "/" + DataFolder + "/var-lib-racksail/state.db"); got != "two years of work" {
		t.Errorf("the new pool has the database %q", got)
	}
	_, cfg := m.onStick()
	if cfg.Pool == nil || cfg.Pool.Name != "fast" || cfg.Admin != "admin" {
		t.Errorf("the stick says the data is at %+v", cfg)
	}
	s, err := Open(m.sys, testUUID)
	if err != nil {
		t.Fatal(err)
	}
	if name, _, err := s.Settings(t.Context()); err != nil || !strings.HasPrefix(name, "000042-") {
		t.Errorf("the stick's settings are %q (%v), older than the old pool's", name, err)
	}
	// The old data stays, under a name nothing looks for.
	if _, err := os.Stat(m.path(old)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the old pool still has the server's data under its name (%v)", err)
	}
	aside, err := filepath.Glob(m.path(old) + "-*/var-lib-racksail/state.db")
	if err != nil || len(aside) != 1 {
		t.Errorf("the old pool keeps %v (%v)", aside, err)
	}
}

// withSubvolumes is a Btrfs file system with these subvolumes on it.
type withSubvolumes struct {
	system.Btrfs
	paths []string
}

func (b withSubvolumes) Subvolumes(context.Context, string) ([]system.Subvolume, error) {
	var out []system.Subvolume
	for _, p := range b.paths {
		out = append(out, system.Subvolume{Path: p})
	}
	return out, nil
}

// An account's quota goes by the subvolume its files are in, so that has to
// be one on another pool too.
func TestMoveKeepsSubvolumes(t *testing.T) {
	const other = "11111111-2222-4333-8444-555566667777"
	for _, fsType := range []string{"btrfs", "xfs"} {
		m := newServer(t, &Config{Admin: "admin", Pool: btrfsPool()})
		m.withStick()
		m.plug("")
		begin(t, m, "1.2.3+20261215", time.Second)
		m.plugEmpty(other)
		m.sys.Btrfs = withSubvolumes{m.sys.Btrfs, []string{
			"/var/lib", "/var/lib/racksail", "/srv", "/srv/racksail/accounts/shop", "/srv/racksail/accounts/shop/disks", "/.snapshots", "/.snapshots/before-update", "/mnt/racksail/tank/photos",
		}}
		old := PoolDir + "/" + DataFolder
		m.write(old+"/srv/racksail/accounts/shop/index.html", "a shop")
		m.write(old+"/srv/racksail/accounts/shop/disks/vm.raw", "a disk")
		m.write(old+"/snapshots/before-update/index.html", "a shop of before")
		m.reply = func(line string) (string, error) {
			if line == "/usr/bin/lsattr -d -- "+DataDir+"/srv/racksail/accounts/shop/disks" {
				return "---------------C------ " + DataDir + "/srv/racksail/accounts/shop/disks\n", nil
			}
			return "---------------------- /somewhere/Called C\n", nil
		}
		if err := WritePlan(t.Context(), m.sys.Files, Plan{Pool: Pool{Name: "fast", Type: PoolSingle, FSType: fsType, UUID: other}}); err != nil {
			t.Fatal(err)
		}
		m.ran = nil
		if err := Move(t.Context(), m.sys, func(s string) { t.Log(s) }); err != nil {
			t.Fatal(err)
		}
		made := slices.DeleteFunc(slices.Clone(m.ran), func(l string) bool {
			return !strings.HasPrefix(l, progBtrfs+" subvolume create -- "+next.data+"/srv/") && !strings.HasPrefix(l, "/usr/bin/chattr") || strings.HasSuffix(l, "-db")
		})
		var want []string
		if fsType == "btrfs" {
			want = []string{
				progBtrfs + " subvolume create -- " + next.data + "/srv/racksail/accounts/shop",
				progBtrfs + " subvolume create -- " + next.data + "/srv/racksail/accounts/shop/disks",
				"/usr/bin/chattr +C -- " + next.data + "/srv/racksail/accounts/shop/disks",
			}
		}
		if !slices.Equal(made, want) {
			t.Errorf("a pool with %s gets the subvolumes %q, not %q", fsType, made, want)
		}
		data := system.DiskByUUIDDir + "/" + other + "/" + DataFolder
		if got := m.read(data+"/srv/racksail/accounts/shop/index.html") + m.read(data+"/srv/racksail/accounts/shop/disks/vm.raw"); got != "a shopa disk" {
			t.Errorf("the new pool has %q", got)
		}
		if got := m.list(data + "/snapshots"); len(got) > 0 {
			t.Errorf("the new pool has snapshots copied in full: %v", got)
		}
	}
}

// Whatever goes wrong, the server has to be able to go on as it was.
func TestMoveFails(t *testing.T) {
	for name, tt := range map[string]struct {
		prepare func(m *machine)
		want    string
	}{
		"a pool with another server": {func(m *machine) { m.plug("") }, ErrOtherServer.Error()},
		"no pool":                    {func(*machine) {}, errMissing.Error()},
		"the stick pulled out": {func(m *machine) {
			m.plugEmpty(testPool)
			if err := os.RemoveAll(m.path(testDevice)); err != nil {
				m.t.Fatal(err)
			}
		}, ErrNoStick.Error()},
		"a copy that breaks off": {func(m *machine) {
			m.plugEmpty(testPool)
			m.fail = func(line string) error {
				if strings.HasPrefix(line, progCp) && strings.Contains(line, "/srv") {
					return errors.New("no space left on device")
				}
				return nil
			}
		}, "no space left on device"},
	} {
		t.Run(name, func(t *testing.T) {
			m := newServer(t, nil)
			m.write("/srv/racksail/README", "the image's")
			m.withStick()
			begin(t, m, "1.2.3+20261215", 0)
			tt.prepare(m)
			was := m.files(system.DiskByUUIDDir)
			if err := WritePlan(t.Context(), m.sys.Files, Plan{Pool: *btrfsPool()}); err != nil {
				t.Fatal(err)
			}
			wait := PoolWait
			PoolWait = 0
			defer func() { PoolWait = wait }()
			err := Move(t.Context(), m.sys, func(string) {})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("failed with %v, want %s", err, tt.want)
			}
			st, _, err := ReadState(t.Context(), m.sys.Files)
			if err != nil || st.Phase != PhaseNew || !strings.Contains(st.MoveProblem, tt.want) {
				t.Errorf("the panel reads %+v (%v)", st, err)
			}
			if got := m.files(system.DiskByUUIDDir); !slices.Equal(got, was) {
				t.Errorf("the disks were left with\n%s\nand had\n%s", strings.Join(got, "\n"), strings.Join(was, "\n"))
			}
			if _, err := os.Stat(m.path(ConfigFile)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the server still says its data is on the pool (%v)", err)
			}
			if len(m.mounted) != 0 {
				t.Errorf("left %v mounted", m.mounted)
			}
		})
	}
}
