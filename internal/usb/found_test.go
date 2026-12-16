package usb

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// takenIn is where the storage module has a pool it took in.
const takenIn = system.DataDisksDir + "/tank"

// oldPool is a pool with the data of a server called nas, as its stick left
// it: the server ran with the version of Racksail given last.
func oldPool(t *testing.T, m *machine, racksail string) {
	t.Helper()
	data := takenIn + "/" + DataFolder
	was := btrfsPool()
	was.Disks = []PoolDisk{{Serial: "WD-0"}, {Serial: "WD-1"}}
	cfg, err := Config{Admin: "anna", Pool: was}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	for number, name := range map[int]string{11: "nas-of-before", 12: "nas"} {
		packed, err := Pack([]Entry{
			{Path: "/etc/hostname", Mode: 0o644, Data: []byte(name + "\n")},
			{Path: accountsDir + "/passwd", Mode: 0o600, Data: []byte("anna:x:4000:4000::/home/anna:/bin/bash\n")},
			{Path: ConfigFile, Mode: 0o644, Data: cfg},
		})
		if err != nil {
			t.Fatal(err)
		}
		m.write(data+"/settings/"+Named(number, packed), string(packed))
	}
	m.write(data+"/var-lib-racksail/state.db", "two years of work")
	last := time.Date(2026, 12, 12, 20, 15, 0, 0, time.UTC)
	if err := os.Chtimes(m.path(data+"/var-lib-racksail/state.db"), last, last); err != nil {
		t.Fatal(err)
	}
	m.write(data+"/versions.json", `{"works": "`+racksail+`+20261201", "database": "`+racksail+`"}`)
}

func TestBringBack(t *testing.T) {
	m := newServer(t, nil)
	m.withStick()
	begin(t, m, "1.2.3+20261215", 0)
	if err := SetAdmin(t.Context(), m.sys.Files, "temporary"); err != nil {
		t.Fatal(err)
	}
	pool := btrfsPool()
	if found, err := FindServer(t.Context(), m.sys, *pool, takenIn); err != nil || found != nil {
		t.Errorf("a pool without a server's data has that of %+v (%v)", found, err)
	}
	oldPool(t, m, "1.2.2")
	found, err := FindServer(t.Context(), m.sys, *pool, takenIn)
	if err != nil {
		t.Fatal(err)
	}
	want := FoundServer{Name: "nas", Racksail: "1.2.2", LastUsed: time.Date(2026, 12, 12, 20, 15, 0, 0, time.UTC)}
	if found == nil || *found != want {
		t.Errorf("the pool has the data of %+v, not %+v", found, want)
	}
	m.ran = nil
	// Someone took the pool in under another name than the server has for it.
	renamed := *pool
	renamed.Name, renamed.Options = "old-nas", nil
	if err := BringBack(t.Context(), m.sys, renamed, takenIn); err != nil {
		t.Fatal(err)
	}
	// Nothing may write what this server has to the stick after that.
	if !slices.Contains(m.ran, "/usr/bin/systemctl stop -- "+keepPath+" "+keepTimer+" "+KeepUnit) {
		t.Errorf("the settings of the new server may still go to the stick: %v", m.ran)
	}
	entries, cfg := m.onStick()
	if cfg.Admin != "anna" || cfg.Pool == nil || !reflect.DeepEqual(*cfg.Pool, *pool) {
		t.Errorf("the stick has the settings of %+v, whose pool is %+v", cfg, cfg.Pool)
	}
	var paths []string
	for _, e := range entries {
		paths = append(paths, e.Path+" "+strings.TrimSpace(string(e.Data)))
	}
	if !slices.Contains(paths, "/etc/hostname nas") || !slices.ContainsFunc(paths, func(p string) bool { return strings.HasPrefix(p, accountsDir+"/passwd anna:") }) {
		t.Errorf("the stick has %q", paths)
	}
	s, err := Open(m.sys, testUUID)
	if err != nil {
		t.Fatal(err)
	}
	if name, _, err := s.Settings(t.Context()); err != nil || !strings.HasPrefix(name, "000013-") {
		t.Errorf("the stick's settings are %q (%v), not newer than the pool's", name, err)
	}

	// The next start is the old server's.
	old := m.path(takenIn)
	m = newServer(t, &cfg)
	m.plug(old)
	if st := begin(t, m, "1.2.3+20261215", time.Second); st.Phase != PhaseReady {
		t.Errorf("the next start is %+v", st)
	}
	if got := m.read(DataDir + "/var-lib-racksail/state.db"); got != "two years of work" {
		t.Errorf("the panel has the database %q", got)
	}
	// A server that has its data doesn't become another.
	if err := BringBack(t.Context(), m.sys, *pool, takenIn); !errors.Is(err, ErrNotNew) {
		t.Errorf("a server with its data becomes another: %v", err)
	}
}

func TestBringBackRefuses(t *testing.T) {
	for name, tt := range map[string]struct {
		racksail string
		prepare  func(t *testing.T, m *machine)
		found    FoundServer
		want     error
	}{
		"a newer Racksail's data": {"1.3.0", func(*testing.T, *machine) {}, FoundServer{Name: "nas", Racksail: "1.3.0", Newer: true}, ErrNewer},
		"no settings": {"1.2.2", func(t *testing.T, m *machine) {
			if err := os.RemoveAll(m.path(takenIn + "/" + DataFolder + "/settings")); err != nil {
				t.Fatal(err)
			}
		}, FoundServer{Damaged: true}, system.ErrInvalid},
		"no stick": {"1.2.2", func(t *testing.T, m *machine) {
			if err := os.Remove(m.path(testDevice)); err != nil {
				if err := os.RemoveAll(m.path(testDevice)); err != nil {
					t.Fatal(err)
				}
			}
		}, FoundServer{Name: "nas", Racksail: "1.2.2"}, ErrNoStick},
	} {
		t.Run(name, func(t *testing.T) {
			m := newServer(t, nil)
			m.withStick()
			begin(t, m, "1.2.3+20261215", 0)
			oldPool(t, m, tt.racksail)
			tt.prepare(t, m)
			found, err := FindServer(t.Context(), m.sys, *btrfsPool(), takenIn)
			if err != nil || found == nil {
				t.Fatalf("found %+v (%v)", found, err)
			}
			if found.LastUsed = (time.Time{}); *found != tt.found {
				t.Errorf("found %+v, not %+v", *found, tt.found)
			}
			m.ran = nil
			if err := BringBack(t.Context(), m.sys, *btrfsPool(), takenIn); !errors.Is(err, tt.want) {
				t.Errorf("bringing it back says %v", err)
			}
			// The server goes on keeping its own settings.
			stopped := slices.ContainsFunc(m.ran, func(l string) bool { return strings.HasPrefix(l, "/usr/bin/systemctl stop") })
			if started := slices.Contains(m.ran, "/usr/bin/systemctl start -- "+keepPath+" "+keepTimer); started != stopped {
				t.Errorf("the units that keep the settings were stopped %v and started %v", stopped, started)
			}
		})
	}
}

// A data folder on ZFS is a dataset that is mounted only to look at it.
func TestFindServerOnZFS(t *testing.T) {
	m := newServer(t, nil)
	m.withStick()
	begin(t, m, "1.2.3+20261215", 0)
	pool := &Pool{Name: "tank", Type: PoolZFS, FSType: "zfs", UUID: "12345678901234567890"}
	m.reply = func(line string) (string, error) {
		if strings.HasPrefix(line, progZfs+" list") {
			return "", errors.New("dataset does not exist")
		}
		return "", nil
	}
	if found, err := FindServer(t.Context(), m.sys, *pool, takenIn); err != nil || found != nil {
		t.Errorf("a pool without a server's data has that of %+v (%v)", found, err)
	}
	oldPool(t, m, "1.2.2")
	m.reply = nil
	if err := os.MkdirAll(m.path(pool.Name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(m.path(takenIn+"/"+DataFolder), m.path(pool.Name+zfsData)); err != nil {
		t.Fatal(err)
	}
	m.ran = nil
	found, err := FindServer(t.Context(), m.sys, *pool, takenIn)
	if err != nil || found == nil || found.Name != "nas" {
		t.Errorf("found %+v (%v)", found, err)
	}
	if want := "/usr/bin/mount -t zfs -o ro -- " + pool.Name + zfsData + " " + next.data; !slices.Contains(m.ran, want) {
		t.Errorf("ran %v", m.ran)
	}
	if _, err := os.Stat(m.path(pool.Name + zfsData + "/settings")); err != nil {
		t.Errorf("the dataset stays mounted (%v)", err)
	}
	// This stick can't open the pool at its next start.
	if err := BringBack(t.Context(), m.sys, *pool, takenIn); !errors.Is(err, ErrNoZFS) {
		t.Errorf("a stick without ZFS takes a server on ZFS: %v", err)
	}
}

// Someone may want to start new on a pool that has an old server's data.
func TestMoveBesideAnotherServer(t *testing.T) {
	for name, fail := range map[string]bool{"works": false, "fails": true} {
		t.Run(name, func(t *testing.T) {
			m := newServer(t, nil)
			m.withStick()
			begin(t, m, "1.2.3+20261215", 0)
			m.plug("")
			m.write(poolDevice+"/"+DataFolder+"/var-lib-racksail/state.db", "two years of work")
			m.write("/var/lib/racksail/state.db", "a new start")
			if err := WritePlan(t.Context(), m.sys.Files, Plan{Pool: *btrfsPool(), Instead: true}); err != nil {
				t.Fatal(err)
			}
			if fail {
				m.fail = func(line string) error {
					if strings.HasPrefix(line, progCp) {
						return errors.New("no space left")
					}
					return nil
				}
			}
			if err := Move(t.Context(), m.sys, func(string) {}); (err != nil) != fail {
				t.Fatalf("moving says %v", err)
			}
			now, aside := "a new start", 1
			if fail {
				now, aside = "two years of work", 0
			}
			if got := m.read(poolDevice + "/" + DataFolder + "/var-lib-racksail/state.db"); got != now {
				t.Errorf("the pool has the database %q", got)
			}
			old, err := filepath.Glob(m.path(poolDevice+"/"+DataFolder) + "-*/var-lib-racksail/state.db")
			if err != nil || len(old) != aside {
				t.Errorf("the other server's data is at %v (%v)", old, err)
			}
		})
	}
}
