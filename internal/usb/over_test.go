package usb

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A start that is cut off says that the server waits, so that nothing takes
// it for a new one.
func TestStartCutOff(t *testing.T) {
	m := newServer(t, &Config{Admin: "admin", Pool: btrfsPool()})
	m.plug("")
	var midway State
	m.reply = func(line string) (string, error) {
		if strings.HasPrefix(line, progBtrfs+" device ready") {
			st, ok, err := ReadState(t.Context(), m.sys.Files)
			if err != nil || !ok {
				t.Errorf("a start under way says nothing: %v", err)
			}
			midway = st
		}
		return "", nil
	}
	if st := begin(t, m, "1.2.3+20261215", time.Second); st.Phase != PhaseReady || st.Problem != "" {
		t.Errorf("the start ended as %+v", st)
	}
	if midway.Phase != PhaseWaiting || midway.Problem == "" {
		t.Errorf("cut off, the server would be %+v", midway)
	}
}

// A server that waits shows the certificate browsers know the panel by, and
// the panel can read it whatever number its user has in this image.
func TestStartKeepsThePanelsCertificate(t *testing.T) {
	m := newServer(t, &Config{Admin: "admin", Pool: btrfsPool()})
	m.write("/etc/passwd", m.read("/etc/passwd")+fmt.Sprintf("racksail:x:%d:%d::/var/lib/racksail:/usr/sbin/nologin\n", os.Getuid(), os.Getgid()))
	m.write("/etc/group", m.read("/etc/group")+fmt.Sprintf("racksail:x:%d:\n", os.Getgid()))
	m.write(panelCert, "a certificate")
	m.write(panelKey, "its key")
	var said []string
	if _, err := Start(t.Context(), m.sys, testCmdline, 0, func(s string) { said = append(said, s) }); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(m.path(panelCertDir))
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the folder of the panel's certificate has the mode %v (%v)", info.Mode(), err)
	}
	if slices.ContainsFunc(said, func(s string) bool { return strings.Contains(s, "certificate") }) {
		t.Errorf("the start says %q", said)
	}
}

// A pool whose disks take longer than others is waited for a while more
// when the server can't do without them.
func TestStartWaitsForSlowDisks(t *testing.T) {
	m := newServer(t, &Config{Pool: btrfsPool()})
	disk := m.dataDisk()
	go func() {
		time.Sleep(250 * time.Millisecond)
		if err := os.MkdirAll(m.path(system.DiskByUUIDDir), 0o755); err != nil {
			t.Error(err)
		}
		if err := os.Rename(disk, m.path(poolDevice)); err != nil {
			t.Error(err)
		}
	}()
	if st := begin(t, m, "1.2.3+20261215", 200*time.Millisecond); st.Phase != PhaseReady {
		t.Errorf("the server didn't wait for its pool: %+v", st)
	}
}

// Started over, a server forgets its pool and stays who it was.
func TestStartOver(t *testing.T) {
	m := newServer(t, &Config{Admin: "admin", Pool: btrfsPool()})
	m.withStick()
	m.write("/etc/hostname", "nas\n")
	begin(t, m, "1.2.3+20261215", 0)
	if err := StartOver(t.Context(), m.sys); err != nil {
		t.Fatal(err)
	}
	entries, cfg := m.onStick()
	if cfg.Pool != nil || cfg.Admin != "admin" {
		t.Errorf("the stick says the server is %+v", cfg)
	}
	has := func(p string) bool { return slices.ContainsFunc(entries, func(e Entry) bool { return e.Path == p }) }
	if !has("/etc/hostname") || !has(accountsDir+"/shadow") {
		t.Errorf("the stick lacks the server's name or login: %+v", entries)
	}
	if cfg, err := ReadConfig(t.Context(), m.sys.Files); err != nil || cfg.Pool != nil {
		t.Errorf("the server still has %+v (%v)", cfg, err)
	}

	// With the stick pulled out, the server goes on waiting.
	m = newServer(t, &Config{Admin: "admin", Pool: btrfsPool()})
	begin(t, m, "1.2.3+20261215", 0)
	if err := StartOver(t.Context(), m.sys); !errors.Is(err, ErrNoStick) {
		t.Errorf("without its stick: %v", err)
	}
	if cfg, err := ReadConfig(t.Context(), m.sys.Files); err != nil || cfg.Pool == nil {
		t.Errorf("the server forgot its pool though the stick didn't: %+v (%v)", cfg, err)
	}

	// A server that has its data, or never had any, has nothing to forget.
	m = newServer(t, &Config{Admin: "admin", Pool: btrfsPool()})
	m.withStick()
	m.plug("")
	begin(t, m, "1.2.3+20261215", time.Second)
	if err := StartOver(t.Context(), m.sys); !errors.Is(err, ErrNotWaiting) {
		t.Errorf("a server with its data started over: %v", err)
	}
	if entries, _ := m.onStick(); len(entries) != 0 {
		t.Errorf("the stick was written: %+v", entries)
	}
}

// Settings that are all damaged don't make a new server, unless that is
// what someone wants.
func TestStartWithDamagedSettings(t *testing.T) {
	m := newServer(t, nil)
	m.withStick()
	m.write(damagedFile, "")
	st, err := Start(t.Context(), m.sys, testCmdline, 0, func(string) {})
	if !errors.Is(err, errSettings) || st.Phase != PhaseWaiting || st.Problem == "" || st.Pool != nil {
		t.Errorf("started as %+v (%v)", st, err)
	}
	if err := StartOver(t.Context(), m.sys); err != nil {
		t.Fatal(err)
	}
	if entries, cfg := m.onStick(); len(entries) == 0 || cfg.Pool != nil {
		t.Errorf("the stick has %+v of %+v", entries, cfg)
	}
}
