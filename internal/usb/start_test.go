package usb

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

const (
	testPool    = "0c3f5a6e-1111-4222-8333-444455556666"
	poolDevice  = "/dev/disk/by-uuid/" + testPool
	testCmdline = "BOOT_IMAGE=/images/1.2.3+20261215/vmlinuz boot=racksail racksail.stick=" + testUUID + " racksail.image=1.2.3+20261215 panic=30"
)

// newServer is a server as the boot script leaves it: the image's files,
// and what the stick's settings put over them.
func newServer(t *testing.T, cfg *Config) *machine {
	t.Helper()
	m := newMachine(t)
	me := strings.TrimSpace(m.read("/etc/passwd"))
	group := strings.TrimSpace(m.read("/etc/group"))
	m.write("/etc/passwd", me+"\nnut:x:107:110::/var/lib/nut:/usr/sbin/nologin\n")
	m.write("/etc/group", group+"\nsudo:x:27:\nshadow:x:"+fmt.Sprint(os.Getgid())+":\nnut:x:110:\n")
	m.write("/etc/shadow", "root:!*:20000:0:99999:7:::\nnut:!:20000::::::\n")
	m.write("/etc/racksail/racksail.toml", "# the image's\n")
	m.write("/var/lib/dpkg/status", "Package: samba\n")
	m.write("/var/lib/samba/private/secrets", "the image's")
	m.write("/var/lib/apt/extended_states", "the image's")
	m.write("/var/lib/racksail/README", "the image's")
	m.write("/proc/meminfo", "MemTotal:        8000000 kB\n")
	m.write("/etc/sysctl.d/README", "")
	if err := os.MkdirAll(m.path("/usr/bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if cfg != nil {
		data, err := cfg.Encode()
		if err != nil {
			t.Fatal(err)
		}
		m.write(ConfigFile, string(data))
		m.write(accountsDir+"/passwd", "admin:x:4000:4000:Admin:/home/admin:/bin/bash\n")
		m.write(accountsDir+"/shadow", "admin:$6$salt$hash:20000:0:99999:7:::\n")
		m.write(accountsDir+"/group", "sudo:x:27:admin\nadmin:x:4000:\n")
	}
	return m
}

func btrfsPool() *Pool {
	return &Pool{Name: "tank", Type: PoolBtrfs, FSType: "btrfs", UUID: testPool, Options: []string{"compress=zstd:1"}, Disks: []PoolDisk{{Serial: "WD-1"}, {Serial: "WD-2"}}}
}

// plug puts a pool's contents in a machine, as a disk that was in another.
func (m *machine) plug(from string) {
	m.t.Helper()
	if err := os.MkdirAll(filepath.Dir(m.path(poolDevice)), 0o755); err != nil {
		m.t.Fatal(err)
	}
	if from == "" {
		from = m.dataDisk()
	}
	if err := os.Rename(from, m.path(poolDevice)); err != nil {
		m.t.Fatal(err)
	}
}

// dataDisk is a pool a server's data was moved to.
func (m *machine) dataDisk() string {
	dir := m.t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, DataFolder), 0o700); err != nil {
		m.t.Fatal(err)
	}
	return dir
}

// started leaves what the boot script does when the stick starts its only
// image.
func (m *machine) started(i Image) {
	m.t.Helper()
	choice, err := Choice{Image: i.Version}.Render()
	if err != nil {
		m.t.Fatal(err)
	}
	trial, err := Trial{}.Render()
	if err != nil {
		m.t.Fatal(err)
	}
	m.write(startedLayers, string(i.LayersList()))
	m.write(startedChoice, string(choice))
	m.write(startedTrial, string(trial))
}

func begin(t *testing.T, m *machine, image string, wait time.Duration) State {
	t.Helper()
	var said []string
	cmdline := strings.ReplaceAll(testCmdline, "1.2.3+20261215", image)
	st, err := Start(t.Context(), m.sys, cmdline, wait, func(s string) { said = append(said, s) })
	if err != nil {
		t.Fatalf("starting: %v (it said %q)", err, said)
	}
	saved, ok, err := ReadState(t.Context(), m.sys.Files)
	if err != nil || !ok || saved.Phase != st.Phase || saved.Image != image {
		t.Errorf("the panel reads %+v, %v, %v", saved, ok, err)
	}
	return st
}

func TestStartNew(t *testing.T) {
	m := newServer(t, nil)
	if st := begin(t, m, "1.2.3+20261215", 0); st.Phase != PhaseNew || st.Stick != testUUID {
		t.Errorf("a stick without settings starts as %+v", st)
	}
	// What would be written to a pool that isn't mounted has nowhere to go.
	if want := []string{"/usr/bin/mount -t tmpfs -o size=64k,mode=0755,nosuid,nodev -- racksail-pools /mnt/racksail"}; !slices.Equal(m.ran, want) {
		t.Errorf("a new server ran %v", m.ran)
	}
	if !strings.Contains(m.read(system.KernelSysctlFile), "nf_conntrack_max = 499968") {
		t.Errorf("the kernel's settings don't fit 8 GB:\n%s", m.read(system.KernelSysctlFile))
	}
	// Only a server that started from a stick does any of this.
	if _, err := Start(t.Context(), m.sys, "BOOT_IMAGE=/vmlinuz root=UUID=1 ro quiet", 0, func(string) {}); err == nil {
		t.Error("an installed server was started as one that runs from a stick")
	}
}

func TestStartWithPool(t *testing.T) {
	m := newServer(t, &Config{Admin: "admin", Pool: btrfsPool()})
	m.plug("")
	if st := begin(t, m, "1.2.3+20261215", time.Second); st.Phase != PhaseReady || st.Degraded {
		t.Errorf("started as %+v", st)
	}
	if !slices.ContainsFunc(m.ran, func(l string) bool {
		return l == "/usr/bin/mount -t btrfs -o noatime,compress=zstd:1 -- "+poolDevice+" "+PoolDir
	}) {
		t.Errorf("the pool was mounted otherwise:\n%s", strings.Join(m.ran, "\n"))
	}
	data := PoolDir + "/" + DataFolder
	// The first start with a pool copies what the image has there.
	if got := m.read(data + "/var-lib/samba/private/secrets"); got != "the image's" {
		t.Errorf("Samba's folder on the pool holds %q", got)
	}
	// What describes the image's packages and what has a folder of its own
	// stays out.
	for _, p := range []string{"/var-lib/dpkg/status", "/var-lib/racksail/README"} {
		if _, err := os.Stat(m.path(data + p)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s is on the pool (%v)", p, err)
		}
	}
	if got := m.read(data + "/var-lib-racksail/README"); got != "the image's" {
		t.Errorf("Racksail's folder on the pool holds %q", got)
	}
	if !strings.Contains(m.read("/etc/passwd"), "\nadmin:x:4000:4000:") && !strings.HasPrefix(m.read("/etc/passwd"), "admin:x:4000:4000:") {
		t.Errorf("the administrator can't sign in:\n%s", m.read("/etc/passwd"))
	}
	if !strings.Contains(m.read(data+"/accounts/shadow"), "admin:$6$salt$hash:") {
		t.Error("the pool doesn't keep the accounts")
	}
	// Each folder is mounted, those in others after them, and the image's
	// own go back on top.
	var binds []string
	for _, l := range m.ran {
		if rest, ok := strings.CutPrefix(l, "/usr/bin/mount -t none -o bind -- "); ok {
			binds = append(binds, rest)
		}
	}
	order := []string{
		PoolDir + "/.racksail " + DataDir, "/ " + rootDir, DataDir + "/var-lib /var/lib", DataDir + "/var-lib-racksail /var/lib/racksail",
		DataDir + "/etc-racksail /etc/racksail", rootDir + "/var/lib/dpkg /var/lib/dpkg",
	}
	at := -1
	for _, want := range order {
		i := slices.Index(binds, want)
		if i <= at {
			t.Errorf("%q isn't mounted in its turn:\n%s", want, strings.Join(binds, "\n"))
		}
		at = i
	}

	// The server changes its data and gives a number to a new user, and is
	// then started with a newer image, which has other files and users.
	disk := m.path(PoolDir)
	m.write(data+"/var-lib/samba/private/secrets", "the server's")
	accounts := m.read("/etc/passwd") + "redis:x:108:111::/var/lib/redis:/usr/sbin/nologin\n"
	m.write(data+"/accounts/passwd", accounts)
	m.write(data+"/accounts/group", m.read("/etc/group")+"redis:x:111:\n")

	m = newServer(t, &Config{Admin: "admin", Pool: btrfsPool()})
	m.write("/etc/passwd", m.read("/etc/passwd")+"fresh:x:108:111::/var/lib/fresh:/usr/sbin/nologin\n")
	m.write("/etc/group", m.read("/etc/group")+"fresh:x:111:\n")
	m.write("/var/lib/fresh/state", "new in this image")
	m.write("/var/lib/samba/private/other", "new in this image")
	m.reply = func(line string) (string, error) {
		if strings.HasPrefix(line, progFind) {
			if line != `/usr/bin/find / -xdev ( -uid 108 -o -gid 111 ) -printf %U %G %m %y %p\0` {
				t.Errorf("looked for files with %s", line)
			}
			return "", nil
		}
		return "", nil
	}
	m.plug(disk)
	if st := begin(t, m, "1.3.0+20270110", time.Second); st.Phase != PhaseReady {
		t.Errorf("started as %+v", st)
	}
	if got := m.read(data + "/var-lib/samba/private/secrets"); got != "the server's" {
		t.Errorf("a new image put %q over the server's data", got)
	}
	for _, p := range []string{"/var-lib/fresh/state", "/var-lib/samba/private/other"} {
		if got := m.read(data + p); got != "new in this image" {
			t.Errorf("%s is %q", p, got)
		}
	}
	if got := m.read("/etc/passwd"); !strings.Contains(got, "redis:x:108:111:") || !strings.Contains(got, "fresh:x:999:999:") {
		t.Errorf("the users are:\n%s", got)
	}
	if got := m.read(data + "/image"); got != "1.3.0+20270110\n" {
		t.Errorf("the pool has seen the image %q", got)
	}
}

// The kernel takes a program's special bits away as it changes hands. It
// gets them back, or no site could hand Postfix a message after an update
// whose image has another number for the group postdrop.
func TestProgramsKeepTheirSpecialBits(t *testing.T) {
	m := newMachine(t)
	for _, p := range []string{"/usr/sbin/postdrop", "/usr/share/doc/postfix/README", "/var/spool/postfix/maildrop/x"} {
		m.write(p, "the image's")
	}
	m.reply = func(line string) (string, error) {
		if strings.HasPrefix(line, progFind) {
			return "0 108 2555 f /usr/sbin/postdrop\x000 108 644 f /usr/share/doc/postfix/README\x000 108 2730 d /var/spool/postfix/maildrop\x00", nil
		}
		return "", nil
	}
	// The person running the tests is in root's place.
	n, err := giveFiles(t.Context(), m.sys, Moved{Groups: map[int]string{108: "root"}})
	if err != nil || n != 3 {
		t.Errorf("%d files changed hands, %v", n, err)
	}
	if got := m.ran[1:]; !slices.Equal(got, []string{"/usr/bin/chmod -- 2555 /usr/sbin/postdrop"}) {
		t.Errorf("then ran %q", got)
	}
}

func TestStartWithoutPool(t *testing.T) {
	m := newServer(t, &Config{Admin: "admin", Pool: btrfsPool()})
	st := begin(t, m, "1.2.3+20261215", 0)
	if st.Phase != PhaseWaiting || st.Problem != "" || st.Pool == nil || len(st.Pool.Disks) != 2 {
		t.Errorf("without its pool the server starts as %+v", st)
	}
	// The administrator signs in to see what is wrong.
	if got := m.read("/etc/passwd"); !strings.Contains(got, "admin:x:4000:4000:") || !strings.Contains(got, "nut:x:107:") {
		t.Errorf("the users are:\n%s", got)
	}
	// Nothing it does now is worth keeping, and the stick stays as it is.
	m.ran = nil
	if err := Keep(t.Context(), m.sys); err != nil || len(m.ran) != 0 {
		t.Errorf("a server without its data kept something: %v, %v", m.ran, err)
	}
}

// A pool whose data folder is gone isn't filled as a new server's would be.
func TestStartWithEmptyPool(t *testing.T) {
	m := newServer(t, &Config{Admin: "admin", Pool: btrfsPool()})
	disk := t.TempDir()
	m.plug(disk)
	st, err := Start(t.Context(), m.sys, testCmdline, 0, func(string) {})
	if !errors.Is(err, errNoData) || st.Phase != PhaseWaiting || st.Problem == "" {
		t.Errorf("started as %+v (%v)", st, err)
	}
	if got := m.list(poolDevice); len(got) != 0 {
		t.Errorf("the pool was left with %v", got)
	}
	if !strings.Contains(m.read("/etc/passwd"), "admin:x:4000:4000:") {
		t.Error("the administrator can't sign in")
	}
}

func TestStartDegraded(t *testing.T) {
	m := newServer(t, &Config{Pool: btrfsPool()})
	m.plug("")
	m.reply = func(line string) (string, error) {
		if strings.HasPrefix(line, progBtrfs+" device ready") {
			return "", errors.New("a disk is missing")
		}
		return "", nil
	}
	if st := begin(t, m, "1.2.3+20261215", 0); st.Phase != PhaseReady || !st.Degraded {
		t.Errorf("a mirror short a disk starts as %+v", st)
	}
	if !slices.ContainsFunc(m.ran, func(l string) bool { return strings.Contains(l, "-o noatime,compress=zstd:1,degraded -- ") }) {
		t.Errorf("the pool was mounted otherwise:\n%s", strings.Join(m.ran, "\n"))
	}
}

// The data pool's array is started under its own name, once its disks are
// there or, after the wait, without the one that is missing.
func TestStartArray(t *testing.T) {
	const array = "9d2e9a1c:7a1b5c3d:0e1f2a3b:4c5d6e7f"
	pool := &Pool{Name: "tank", Type: PoolMD, FSType: "xfs", UUID: testPool, Array: array, Disks: []PoolDisk{{Serial: "A"}, {Serial: "B"}, {Serial: "SPARE"}}}
	for _, tc := range []struct {
		name string
		// looks are the array's disks each time the start looks for them.
		looks    []string
		wait     time.Duration
		degraded bool
		phase    string
	}{
		{name: "all there", looks: []string{"/dev/sda,/dev/sdb,/dev/sdc"}, phase: PhaseReady},
		{name: "one is late", looks: []string{"/dev/sdb,/dev/sdc", "/dev/sda,/dev/sdb,/dev/sdc"}, wait: 5 * time.Second, phase: PhaseReady},
		{name: "one is gone", looks: []string{"/dev/sdb,/dev/sdc"}, degraded: true, phase: PhaseReady},
		{name: "none is there", looks: []string{""}, phase: PhaseWaiting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newServer(t, &Config{Pool: pool})
			m.write("/proc/mdstat", "Personalities : [raid1]\nunused devices: <none>\n")
			disk := m.dataDisk()
			looked := 0
			m.reply = func(line string) (string, error) {
				switch {
				case strings.HasPrefix(line, progMdadm+" --examine --scan"):
					out := "ARRAY /dev/md/other level=raid1 num-devices=2 UUID=00000000:00000000:00000000:00000001 name=nas:other\n   devices=/dev/sdx,/dev/sdy\n"
					if disks := tc.looks[min(looked, len(tc.looks)-1)]; disks != "" {
						out += "ARRAY /dev/md/tank level=raid1 num-devices=2 UUID=" + array + " name=nas:tank\n   devices=" + disks + "\n"
					}
					looked++
					return out, nil
				case strings.HasPrefix(line, progMdadm+" --assemble"):
					have := "[2/2] [UU]"
					if tc.degraded {
						have = "[2/1] [_U]"
					}
					m.write("/proc/mdstat", "Personalities : [raid1]\nmd127 : active raid1 sdb[1] sda[0]\n      976630464 blocks super 1.2 "+have+"\n\nunused devices: <none>\n")
					m.plug(disk)
				case strings.HasPrefix(line, progMdadm+" --detail --export"):
					return "MD_LEVEL=raid1\nMD_DEVICES=2\nMD_UUID=" + array + "\nMD_DEVNAME=tank\n", nil
				}
				return "", nil
			}
			if st := begin(t, m, "1.2.3+20261215", tc.wait); st.Phase != tc.phase || st.Degraded != tc.degraded {
				t.Errorf("started as %+v", st)
			}
			var got, want []string
			for _, l := range m.ran {
				if strings.HasPrefix(l, progMdadm+" --stop") || strings.HasPrefix(l, progMdadm+" --assemble") {
					got = append(got, l)
				}
			}
			// Nobody else's array is touched.
			if disks := tc.looks[len(tc.looks)-1]; disks != "" {
				want = []string{progMdadm + " --assemble /dev/md/tank --uuid=" + array + " --run " + strings.ReplaceAll(disks, ",", " ")}
			}
			if !slices.Equal(got, want) {
				t.Errorf("ran %q, want %q", got, want)
			}
		})
	}
}

func TestOnPool(t *testing.T) {
	for p, want := range map[string]bool{
		"/var/lib/racksail/state.db": true, "/etc/racksail/racksail.toml": true, "/srv/racksail/apps/x": true, "/mnt/racksail/tank/media": true,
		"/etc/samba/smb.conf": false, "/etc/systemd/system/x.service": false, "/var/lib/dpkg/status": false, "/etc/racksail-usb/server.json": false, "/usr/bin/x": false,
	} {
		if got := OnPool(p); got != want {
			t.Errorf("OnPool(%s) = %v", p, got)
		}
	}
}

func TestStartZFS(t *testing.T) {
	const guid = "1234567890123456789"
	m := newServer(t, &Config{Pool: &Pool{Name: "tank", Type: PoolZFS, FSType: "zfs", UUID: guid}})
	m.started(testImage("1.2.3+20261215", "debian").With(Layer{Kind: LayerZFS, SHA256: sum("zfs"), Size: 3}))
	listed := 0
	m.reply = func(line string) (string, error) {
		if line == progZpool+" import -d /dev/disk/by-id" {
			listed++
			state := "DEGRADED"
			if listed > 1 {
				state = "ONLINE"
			}
			return "   pool: tank\n     id: " + guid + "\n  state: " + state + "\n config:\n\n\ttank  " + state + "\n", nil
		}
		return "", nil
	}
	if err := os.MkdirAll(m.path("tank/racksail"), 0o755); err != nil {
		t.Fatal(err)
	}
	st := begin(t, m, "1.2.3+20261215", 5*time.Second)
	if st.Phase != PhaseReady || st.Degraded || listed != 2 {
		t.Errorf("started as %+v after looking %d times, not waiting for the second disk", st, listed)
	}
	for _, want := range []string{progModprobe + " zfs", progZpool + " import -N -f -o cachefile=none -d /dev/disk/by-id -- " + guid,
		progMount + " -t zfs -- tank/racksail " + DataDir} {
		if !slices.Contains(m.ran, want) {
			t.Errorf("%q wasn't run:\n%s", want, strings.Join(m.ran, "\n"))
		}
	}
}
