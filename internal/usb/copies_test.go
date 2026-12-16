package usb

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

func TestCopies(t *testing.T) {
	m, s := newStick(t)
	if have, err := s.Copies(t.Context()); err != nil || len(have) != 0 {
		t.Errorf("a new stick has the copies %+v (%v)", have, err)
	}
	if err := s.TakeCopy(t.Context(), m.sys.Files, "/srv/copy"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("took a copy that isn't there: %v", err)
	}
	day := time.Date(2026, 12, 15, 20, 3, 15, 0, time.UTC)
	put := func(content string, made time.Time) error {
		m.write("/srv/made", content)
		return s.PutCopy(t.Context(), m.sys.Files, "/srv/made", made)
	}
	if err := put("the panel's database", day); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("put a copy anyone can read on the stick: %v", err)
	}
	for i, content := range []string{"first", "second", "third"} {
		if err := put(ageHeader+content, day.AddDate(0, 0, i)); err != nil {
			t.Fatal(err)
		}
	}
	have, err := s.Copies(t.Context())
	want := []PanelCopy{
		{Name: "panel-20261217T200315.age", Time: day.AddDate(0, 0, 2), SizeBytes: int64(len(ageHeader + "third"))},
		{Name: "panel-20261216T200315.age", Time: day.AddDate(0, 0, 1), SizeBytes: int64(len(ageHeader + "second"))},
	}
	if err != nil || !slices.Equal(have, want) {
		t.Errorf("the stick has the copies %+v (%v)", have, err)
	}
	if err := s.TakeCopy(t.Context(), m.sys.Files, "/srv/copy"); err != nil || m.read("/srv/copy") != ageHeader+"third" {
		t.Errorf("the newest copy is %q (%v)", m.read("/srv/copy"), err)
	}

	// The settings the stick starts with are apart from them.
	if name, _, err := s.Settings(t.Context()); err != nil || name != "" {
		t.Errorf("took a copy for settings: %q (%v)", name, err)
	}
	if err := s.PutSettings(t.Context(), Named(1, []byte("x")), []byte("x")); err != nil {
		t.Fatal(err)
	}
	if have, err := s.Copies(t.Context()); err != nil || len(have) != 2 {
		t.Errorf("after new settings the stick has the copies %+v (%v)", have, err)
	}

	// The system's next image has to fit beside them.
	m.room(imageRoom)
	if err := put(ageHeader+"too much", day.AddDate(0, 0, 3)); err == nil || !strings.Contains(err.Error(), "the next system image needs") {
		t.Errorf("filled the stick up: %v", err)
	}
}

// owners notes who files are given to, which only root can do.
type owners struct {
	system.Files
	to map[string]string
}

func (o owners) Chown(_ context.Context, p string, to system.Owner) error {
	o.to[p] = to.User + ":" + to.Group
	return nil
}

func TestTakeSettings(t *testing.T) {
	m := newServer(t, nil)
	m.withStick()
	begin(t, m, "1.2.3+20261215", 0)
	m.write("/etc/hostname", "new\n")
	m.write("/etc/machine-id", "of the new server\n")
	m.write(system.ConfigFile, "# where the new panel answers\n")
	m.write(panelCert, "the new panel's\n")
	given := owners{m.sys.Files, map[string]string{}}
	m.sys.Files = given
	login := "anna:x:4000:4000::/home/anna:/bin/bash\n"
	cfg, err := Config{Admin: "anna", Pool: btrfsPool()}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	packed, err := Pack([]Entry{
		{Path: accountsDir + "/passwd", Mode: 0o600, Data: []byte(login)},
		{Path: accountsDir + "/shadow", Mode: 0o600, Data: []byte("anna:$y$secret:20000:0:99999:7:::\n")},
		{Path: accountsDir + "/group", Mode: 0o600, Data: []byte("anna:x:4000:\nsudo:x:27:anna\n")},
		{Path: ConfigFile, Mode: 0o644, Data: cfg},
		{Path: "/etc/hostname", Mode: 0o644, Data: []byte("nas\n")},
		{Path: "/etc/machine-id", Mode: 0o444, Data: []byte("of the old server\n")},
		{Path: system.ConfigFile, Mode: 0o644, Data: []byte("[panel]\nlisten = \":9443\"\n")},
		{Path: panelCert, Mode: 0o600, Data: []byte("the old panel's\n")}, {Path: panelKey, Mode: 0o600, Data: []byte("the old panel's\n")},
		{Path: "/etc/ssh/ssh_host_ed25519_key", Mode: 0o600, Data: []byte("its key\n")},
		{Path: "/home/anna", Mode: os.ModeDir | 0o700}, {Path: "/home/anna/.ssh", Mode: os.ModeDir | 0o700},
		{Path: "/home/anna/.ssh/authorized_keys", Mode: 0o600, Data: []byte("ssh-ed25519 AAAA anna\n")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := TakeSettings(t.Context(), m.sys, packed, func(s string) { t.Log(s) }); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]string{
		"/etc/hostname": "nas\n", "/etc/machine-id": "of the new server\n", "/etc/ssh/ssh_host_ed25519_key": "its key\n", "/home/anna/.ssh/authorized_keys": "ssh-ed25519 AAAA anna\n",
		system.ConfigFile: "# where the new panel answers\n", panelCert: "the new panel's\n",
	} {
		if got := m.read(p); got != want {
			t.Errorf("%s is %q, not %q", p, got, want)
		}
	}
	if !strings.Contains(m.read("/etc/passwd"), login) || !strings.Contains(m.read("/etc/shadow"), "anna:$y$secret:") || !strings.Contains(m.read("/etc/group"), "sudo:x:27:anna") {
		t.Errorf("the login isn't there:\n%s%s%s", m.read("/etc/passwd"), m.read("/etc/shadow"), m.read("/etc/group"))
	}
	for p, mode := range map[string]os.FileMode{"/home/anna": 0o700, "/home/anna/.ssh": 0o700, "/home/anna/.ssh/authorized_keys": 0o600} {
		if info, err := os.Stat(m.path(p)); err != nil || info.Mode().Perm() != mode || given.to[p] != "anna:anna" {
			t.Errorf("%s is %v of %s (%v)", p, info, given.to[p], err)
		}
	}
	now, err := ReadConfig(t.Context(), m.sys.Files)
	if err != nil || now.Admin != "anna" || now.Pool != nil {
		t.Errorf("the server's own settings are %+v (%v)", now, err)
	}

	// Who has data stays who they are.
	ready := newServer(t, &Config{Admin: "sam", Pool: btrfsPool()})
	ready.withStick()
	ready.plug("")
	begin(t, ready, "1.2.3+20261215", time.Second)
	if err := TakeSettings(t.Context(), ready.sys, packed, func(string) {}); !errors.Is(err, ErrNotNew) {
		t.Errorf("a server with data took another's settings: %v", err)
	}
}
