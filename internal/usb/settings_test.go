package usb

import (
	"archive/tar"
	"bytes"
	"errors"
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

func TestCollect(t *testing.T) {
	m := newMachine(t)
	uid := m.read("/etc/passwd")
	m.write("/etc/passwd", uid+"admin:x:1000:1000:Admin:/home/admin:/bin/bash\nanna:x:1001:1001::/home/anna:/bin/bash\n")
	m.write("/etc/shadow", "root:*:20000:0:99999:7:::\nadmin:$6$salt$hash:20000:0:99999:7:::\nanna:$6$salt$other:20000:0:99999:7:::\n")
	m.write("/etc/group", m.read("/etc/group")+"sudo:x:27:admin,anna\nadmin:x:1000:\n")
	m.write("/etc/hostname", "nas\n")
	m.write("/etc/machine-id", "0123456789abcdef0123456789abcdef\n")
	m.write("/etc/ssh/ssh_host_ed25519_key", "a key")
	m.write("/etc/ssh/sshd_config", "the image's own")
	m.write("/etc/systemd/network/90-racksail-installer-uplink.network", "[Network]\nDHCP=yes\n")
	m.write(DefaultNetworkFile, "the image's own")
	m.write("/etc/fstab", "not a setting")
	m.write("/home/admin/.ssh/authorized_keys", "ssh-ed25519 AAAA admin\n")
	m.write("/home/admin/notes.txt", "not a setting")
	if err := os.Symlink("/usr/share/zoneinfo/Europe/Madrid", m.path("/etc/localtime")); err != nil {
		t.Fatal(err)
	}
	cfg, err := Config{Admin: "admin"}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	m.write(ConfigFile, string(cfg))
	// What the last start put there is read off the accounts anew.
	m.write(accountsDir+"/passwd", "old:x:1005:1005::/home/old:/bin/bash\n")

	got, err := Collect(t.Context(), m.sys.Files)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, e := range got {
		paths = append(paths, e.Path)
		if strings.Contains(string(e.Data), "anna") {
			t.Errorf("%s has someone else's entry", e.Path)
		}
		if e.Path == "/etc/localtime" && (e.Mode&fs.ModeSymlink == 0 || e.Target != "/usr/share/zoneinfo/Europe/Madrid") {
			t.Errorf("the time zone is %+v", e)
		}
	}
	want := []string{
		"/etc/hostname", "/etc/localtime", "/etc/machine-id",
		"/etc/racksail-usb/accounts/group", "/etc/racksail-usb/accounts/passwd", "/etc/racksail-usb/accounts/shadow", "/etc/racksail-usb/server.json",
		"/etc/ssh/ssh_host_ed25519_key", "/etc/systemd/network/90-racksail-installer-uplink.network",
		"/home/admin", "/home/admin/.ssh", "/home/admin/.ssh/authorized_keys",
	}
	if !slices.Equal(paths, want) {
		t.Errorf("collected %v, want %v", paths, want)
	}

	packed, err := Pack(got)
	if err != nil {
		t.Fatal(err)
	}
	again, err := Pack(got)
	if err != nil || !bytes.Equal(packed, again) {
		t.Errorf("the same settings make another archive (%v)", err)
	}
	back, conf, err := Unpack(packed)
	if err != nil {
		t.Fatal(err)
	}
	if conf.Admin != "admin" || len(back) != len(got) {
		t.Errorf("read back %+v and %d entries", conf, len(back))
	}
	for i := range back {
		if back[i].Path != got[i].Path || back[i].Mode != got[i].Mode || back[i].Target != got[i].Target || !bytes.Equal(back[i].Data, got[i].Data) {
			t.Errorf("%s came back as %+v", got[i].Path, back[i])
		}
	}
}

// Settings may come from a file someone gives the panel, so nothing in them
// may land outside the settings.
func TestUnpackRefusesOthers(t *testing.T) {
	archive := func(h tar.Header, data string) []byte {
		var b bytes.Buffer
		w := tar.NewWriter(&b)
		h.Size = int64(len(data))
		if err := errors.Join(w.WriteHeader(&h), func() error { _, err := w.Write([]byte(data)); return err }(), w.Close()); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	for name, data := range map[string][]byte{
		"another file":          archive(tar.Header{Name: "etc/cron.d/job", Typeflag: tar.TypeReg, Mode: 0o644}, "* * * * * root id"),
		"a path that goes up":   archive(tar.Header{Name: "etc/ssh/../../usr/bin/id", Typeflag: tar.TypeReg, Mode: 0o755}, "x"),
		"another user's home":   archive(tar.Header{Name: "home/anna/.ssh/authorized_keys", Typeflag: tar.TypeReg, Mode: 0o600}, "ssh-ed25519 AAAA"),
		"a device":              archive(tar.Header{Name: "etc/hostname", Typeflag: tar.TypeChar, Mode: 0o600}, ""),
		"a pool that isn't one": archive(tar.Header{Name: strings.TrimPrefix(ConfigFile, "/"), Typeflag: tar.TypeReg, Mode: 0o600}, `{"pool":{"name":"tank","type":"btrfs","fsType":"btrfs","uuid":"$(id)"}}`),
		"no archive":            []byte("settings"),
	} {
		if _, _, err := Unpack(data); err == nil {
			t.Errorf("%s was taken for settings", name)
		}
	}
}

func TestPoolValidate(t *testing.T) {
	const uuid = "0c3f5a6e-1111-4222-8333-444455556666"
	for name, tt := range map[string]struct {
		pool Pool
		ok   bool
	}{
		"Btrfs":               {Pool{Name: "tank", Type: PoolBtrfs, FSType: "btrfs", UUID: uuid, Options: []string{"compress=zstd:1"}}, true},
		"a mirror":            {Pool{Name: "tank", Type: PoolMD, FSType: "xfs", UUID: uuid, Array: "9d2e9a1c:7a1b5c3d:0e1f2a3b:4c5d6e7f"}, true},
		"ZFS":                 {Pool{Name: "tank", Type: PoolZFS, FSType: "zfs", UUID: "1234567890123456789"}, true},
		"ZFS by a UUID":       {Pool{Name: "tank", Type: PoolZFS, FSType: "zfs", UUID: uuid}, false},
		"a parity pool":       {Pool{Name: "tank", Type: "parity", FSType: "xfs", UUID: uuid}, false},
		"a name that goes up": {Pool{Name: "../etc", Type: PoolBtrfs, FSType: "btrfs", UUID: uuid}, false},
		"an odd option":       {Pool{Name: "tank", Type: PoolBtrfs, FSType: "btrfs", UUID: uuid, Options: []string{"x,suid"}}, false},
	} {
		if err := tt.pool.Validate(); (err == nil) != tt.ok || err != nil && !errors.Is(err, system.ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
