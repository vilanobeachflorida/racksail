package sim

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// clock is a settable time source for tests.
type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func (c *clock) advance(d time.Duration) { c.t = c.t.Add(d) }

func TestFactsDescribeTheHardware(t *testing.T) {
	ctx := context.Background()
	b := New(Options{Hostname: "hw"}).Backend()
	facts, err := b.Facts.Facts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if facts.CPU.VirtualizationType != "vmx" || !facts.CPU.HasFlag("vmx") || !facts.CPU.HasFlag("aes") || facts.CPU.Vendor == "" || facts.TPMVersion != "2" {
		t.Errorf("cpu = %+v, tpm %q", facts.CPU, facts.TPMVersion)
	}
	if len(facts.Disks) != 4 || facts.Disks[0].Transport != "nvme" || !facts.Disks[2].Rotational {
		t.Errorf("disks = %+v", facts.Disks)
	}
	if len(facts.NICs) != 1 || facts.NICs[0].Name != "enp1s0" || facts.NICs[0].SpeedMbps != 1000 {
		t.Errorf("nics = %+v", facts.NICs)
	}
	noVT, _ := New(Options{NoVirtualization: true}).Backend().Facts.Facts(ctx)
	if noVT.CPU.Virtualization || noVT.CPU.HasFlag("vmx") || noVT.KVM {
		t.Errorf("without virtualization = %+v", noVT.CPU)
	}
	arm, _ := New(Options{Arch: "arm64"}).Backend().Facts.Facts(ctx)
	if !arm.CPU.HasFlag("asimd") || arm.CPU.VirtualizationType != "arm64" || arm.Kernel != "6.12.48+deb13-arm64" {
		t.Errorf("arm64 = %+v %s", arm.CPU, arm.Kernel)
	}
}

func TestJournal(t *testing.T) {
	ctx := context.Background()
	c := &clock{t: time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)}
	m := New(Options{Clock: c.now})
	b := m.Backend()
	f := b.Files
	unit := "[Unit]\nDescription=Blog site\n[Service]\nUser=blog\nExecStart=/usr/bin/blog\nLogNamespace=blog\n"
	if err := f.WriteFile(ctx, "/etc/systemd/system/racksail-site-blog.service", []byte(unit), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := b.Units.Start(ctx, "racksail-site-blog.service"); err != nil {
		t.Fatal(err)
	}
	c.advance(5 * time.Minute)
	m.Log("racksail-site-blog.service", system.PriorityError, "database connection refused")
	page, err := b.Journal.Read(ctx, system.JournalQuery{Namespace: "blog", Units: []string{"racksail-site-blog.service"}})
	if err != nil {
		t.Fatal(err)
	}
	var messages []string
	for _, e := range page.Entries {
		messages = append(messages, e.Message)
	}
	if !slices.Contains(messages, "Started Blog site.") || !slices.Contains(messages, "database connection refused") || len(messages) < 5 {
		t.Errorf("messages = %q", messages)
	}
	errs := system.PriorityError
	only, _ := b.Journal.Read(ctx, system.JournalQuery{Namespace: "blog", Priority: &errs})
	if len(only.Entries) != 1 || only.Entries[0].PID == 0 {
		t.Errorf("errors only = %+v", only.Entries)
	}
	// The system journal doesn't show an account's namespace.
	if sys, _ := b.Journal.Read(ctx, system.JournalQuery{Units: []string{"racksail-site-blog.service"}}); len(sys.Entries) != 0 {
		t.Errorf("namespaced entries leaked into the system journal: %+v", sys.Entries)
	}
	newest, _ := b.Journal.Read(ctx, system.JournalQuery{Namespace: "blog", Newest: true, Limit: 1})
	if len(newest.Entries) != 1 || newest.Entries[0].Message != "database connection refused" {
		t.Errorf("newest = %+v", newest.Entries)
	}
	first, _ := b.Journal.Read(ctx, system.JournalQuery{Units: []string{"ssh.service"}, Limit: 1})
	if len(first.Entries) != 1 {
		t.Fatalf("ssh entries = %+v", first.Entries)
	}
	b.Units.Restart(ctx, "ssh.service")
	next, _ := b.Journal.Read(ctx, system.JournalQuery{Units: []string{"ssh.service"}, After: first.Cursor})
	if len(next.Entries) == 0 || next.Entries[0].Message != "Stopping ssh.service..." {
		t.Errorf("after the cursor = %+v", next.Entries)
	}
	if _, err := b.Journal.Read(ctx, system.JournalQuery{After: "bogus"}); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a bad cursor: %v", err)
	}
	m.CrashUnit("racksail-site-blog.service")
	crash, _ := b.Journal.Read(ctx, system.JournalQuery{Namespace: "blog", Newest: true, Limit: 1})
	if !strings.Contains(crash.Entries[0].Message, "Failed with result 'signal'") {
		t.Errorf("crash = %+v", crash.Entries)
	}
}

func TestMetricsGrow(t *testing.T) {
	ctx := context.Background()
	c := &clock{t: time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)}
	m := New(Options{Clock: c.now})
	b := m.Backend()
	first, err := b.Metrics.System(ctx)
	if err != nil {
		t.Fatal(err)
	}
	c.advance(time.Minute)
	second, _ := b.Metrics.System(ctx)
	if second.CPU.Total()-first.CPU.Total() != time.Duration(second.CPUs)*time.Minute {
		t.Errorf("a minute of CPU time across %d CPUs = %v", second.CPUs, second.CPU.Total()-first.CPU.Total())
	}
	busy := second.CPU.Busy() - first.CPU.Busy()
	if busy <= 0 || busy > time.Duration(second.CPUs)*time.Minute {
		t.Errorf("busy = %v", busy)
	}
	if second.Disks[0].WriteBytes <= first.Disks[0].WriteBytes || second.Networks[0].TxBytes <= first.Networks[0].TxBytes {
		t.Error("disk and network counters grow")
	}
	if second.Memory.UsedBytes() <= 0 || second.Memory.AvailableBytes <= 0 || len(second.Filesystems) == 0 {
		t.Errorf("memory = %+v, filesystems = %+v", second.Memory, second.Filesystems)
	}
	if second.Uptime != 72*time.Hour+time.Minute {
		t.Errorf("uptime = %v", second.Uptime)
	}
	units, err := b.Metrics.Units(ctx, "racksail-panel.service", "racksail.slice", "nothing.service")
	if err != nil || len(units) != 2 {
		t.Fatalf("units = %+v, %v", units, err)
	}
	if units[0].MemoryBytes == 0 || units[0].CPUUsage == 0 || units[1].MemoryBytes < units[0].MemoryBytes {
		t.Errorf("panel = %+v, slice = %+v", units[0], units[1])
	}
}

func TestSMART(t *testing.T) {
	ctx := context.Background()
	c := &clock{t: time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)}
	m := New(Options{Clock: c.now})
	disks := m.Backend().Disks
	nvme, err := disks.SMART(ctx, "nvme1n1")
	if err != nil || nvme.Protocol != "NVMe" || !nvme.Healthy || nvme.AvailableSpare != 100 {
		t.Errorf("nvme = %+v, %v", nvme, err)
	}
	if err := disks.SelfTest(ctx, "sda", false); err != nil {
		t.Fatal(err)
	}
	if err := disks.SelfTest(ctx, "sda", true); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a second test while one runs: %v", err)
	}
	c.advance(time.Minute)
	running, _ := disks.SMART(ctx, "sda")
	if running.SelfTest == nil || running.SelfTest.Status != "running" || running.SelfTest.RemainingPercent != 50 {
		t.Errorf("running test = %+v", running.SelfTest)
	}
	c.advance(time.Minute)
	done, _ := disks.SMART(ctx, "sda")
	if done.SelfTest == nil || done.SelfTest.Status != "passed" || done.SelfTest.Type != "short" {
		t.Errorf("finished test = %+v", done.SelfTest)
	}
	m.DegradeDisk("sda")
	disks.SelfTest(ctx, "sda", false)
	c.advance(3 * time.Minute)
	bad, _ := disks.SMART(ctx, "sda")
	if bad.Healthy || bad.ReallocatedSectors != 48 || bad.SelfTest.Status != "failed" {
		t.Errorf("failing disk = %+v %+v", bad, bad.SelfTest)
	}
}

func TestUpgradesHoldsAndReboot(t *testing.T) {
	ctx := context.Background()
	m := New(Options{})
	b := m.Backend()
	pk := b.Packages
	if err := pk.Install(ctx, system.PackageRequest{Name: "mariadb-server"}); err != nil {
		t.Fatal(err)
	}
	m.OfferUpgrade("mariadb-server", "1:11.8.4-0+deb13u1")
	m.OfferUpgrade("linux-image-amd64", "6.12.57-1")
	m.OfferUpgrade("sudo", "1.9.16p2-4")
	if err := pk.SetHold(ctx, true, "mariadb-server"); err != nil {
		t.Fatal(err)
	}
	if held, _ := pk.Held(ctx); !slices.Equal(held, []string{"mariadb-server"}) {
		t.Errorf("held = %v", held)
	}
	if err := pk.Upgrade(ctx, false); err != nil {
		t.Fatal(err)
	}
	installed, _ := pk.Installed(ctx, "mariadb-server", "sudo", "linux-image-amd64")
	if installed[0].Version != "1:11.8.3-0+deb13u1" || installed[1].Version != "1.9.16p2-4" || installed[2].Version != "6.12.48-1" {
		t.Errorf("after a plain upgrade = %+v", installed)
	}
	if err := pk.Upgrade(ctx, true); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Files.Stat(ctx, "/boot/vmlinuz-6.12.57+deb13-amd64"); err != nil {
		t.Errorf("the new kernel isn't installed: %v", err)
	}
	before, _ := b.Facts.Facts(ctx)
	m.Reboot()
	after, _ := b.Facts.Facts(ctx)
	if after.Kernel != "6.12.57+deb13-amd64" || after.BootID == before.BootID {
		t.Errorf("after the reboot = %s %s", after.Kernel, after.BootID)
	}
	if st, _ := b.Units.Status(ctx, "ssh.service"); !st.Active() {
		t.Errorf("enabled units start at boot: %+v", st)
	}
	if st, _ := b.Units.Status(ctx, "racksail-edge.service"); st.Active() {
		t.Error("the edge isn't started at boot")
	}
	if err := pk.SetHold(ctx, true, "not-installed"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("holding a missing package: %v", err)
	}
}

func signedArchive(t *testing.T) (archive, sums, sig, public []byte) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range map[string]string{"node/bin/node": "ELF", "node/README.md": "readme"} {
		tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg})
		tw.Write([]byte(body))
	}
	tw.Close()
	gz.Close()
	archive = buf.Bytes()
	sum := sha256.Sum256(archive)
	sums = []byte(hex.EncodeToString(sum[:]) + "  node.tar.gz\n")
	e, err := openpgp.NewEntity("Vendor", "", "v@vendor.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	var s bytes.Buffer
	openpgp.DetachSign(&s, e, bytes.NewReader(sums), nil)
	var k bytes.Buffer
	w, _ := armor.Encode(&k, openpgp.PublicKeyType, nil)
	e.Serialize(w)
	w.Close()
	return archive, sums, s.Bytes(), k.Bytes()
}

func TestInstallArchiveVerifiesAndUnpacks(t *testing.T) {
	ctx := context.Background()
	m := New(Options{})
	b := m.Backend()
	archive, sums, sig, public := signedArchive(t)
	base := "https://vendor.test/dist/"
	m.SetDownload(base+"node.tar.gz", archive)
	m.SetDownload(base+"SHASUMS256.txt", sums)
	m.SetDownload(base+"SHASUMS256.txt.sig", sig)
	a := system.Archive{
		URL: base + "node.tar.gz", Size: int64(len(archive)), Format: "tar.gz", StripComponents: 1, Dest: "/opt/racksail/runtimes/node/22.11.0",
		Signature: &system.ArchiveSignature{Key: "vendor", URL: base + "SHASUMS256.txt.sig", Checksums: base + "SHASUMS256.txt", PublicKey: public},
	}
	if err := b.Packages.InstallArchive(ctx, a); err != nil {
		t.Fatal(err)
	}
	data, err := b.Files.ReadFile(ctx, "/opt/racksail/runtimes/node/22.11.0/bin/node", 0)
	if err != nil || string(data) != "ELF" {
		t.Errorf("unpacked = %q, %v", data, err)
	}
	entries, _ := b.Files.ReadDir(ctx, "/opt/racksail/runtimes/node")
	if len(entries) != 1 {
		t.Errorf("temporary files left behind: %+v", entries)
	}
	m.SetDownload(base+"SHASUMS256.txt", []byte(strings.Repeat("1", 64)+"  node.tar.gz\n"))
	forged := a
	forged.Dest = "/opt/racksail/runtimes/node/22.11.1"
	if err := b.Packages.InstallArchive(ctx, forged); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a forged checksums list: %v", err)
	}
	if _, err := b.Files.Stat(ctx, forged.Dest); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("a rejected archive left %s behind: %v", forged.Dest, err)
	}
	missing := a
	missing.Dest = "/opt/racksail/runtimes/node/22.11.2"
	missing.Signature = &system.ArchiveSignature{Key: "vendor", URL: base + "nope.sig", PublicKey: public}
	if err := b.Packages.InstallArchive(ctx, missing); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("a signature that can't be downloaded: %v", err)
	}
}

func TestInstallFileDownload(t *testing.T) {
	ctx := context.Background()
	m := New(Options{})
	b := m.Backend()
	tool := []byte("<?php echo 'tool';")
	sum := sha256.Sum256(tool)
	url := "https://vendor.test/download/2.1.0/tool.phar"
	m.SetDownload(url, tool)
	a := system.Archive{URL: url, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(tool)), Format: system.FormatFile, File: "tool.phar", Dest: "/opt/racksail/runtimes/tool/2.1.0"}
	if err := b.Packages.InstallArchive(ctx, a); err != nil {
		t.Fatal(err)
	}
	if data, err := b.Files.ReadFile(ctx, "/opt/racksail/runtimes/tool/2.1.0/tool.phar", 0); err != nil || !bytes.Equal(data, tool) {
		t.Errorf("installed = %q, %v", data, err)
	}
	bad := a
	bad.Dest, bad.SHA256 = "/opt/racksail/runtimes/tool/2.1.1", strings.Repeat("0", 64)
	if err := b.Packages.InstallArchive(ctx, bad); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a file with the wrong checksum: %v", err)
	}
	named := a
	named.File = "../escape"
	if err := named.Validate(); err == nil {
		t.Error("a file name with a path was accepted")
	}
}

// bzip2Program is "ELF restic build\n" compressed with bzip2, as vendors
// such as restic publish their builds.
const bzip2Program = "425a683931415926535936ea3b91000001d5800010400003041e241e00200022086d268794298000aa9c802f9d2b5252f8bb9229c28481b751dc88"

func TestInstallCompressedProgram(t *testing.T) {
	ctx := context.Background()
	m := New(Options{})
	b := m.Backend()
	data, _ := hex.DecodeString(bzip2Program)
	sum := sha256.Sum256(data)
	url := "https://vendor.test/releases/v1.0.0/tool_1.0.0_linux_amd64.bz2"
	m.SetDownload(url, data)
	a := system.Archive{URL: url, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data)), Format: system.FormatFileBzip2,
		File: "tool", Executable: true, Dest: "/opt/racksail/runtimes/tool/1.0.0"}
	if err := b.Packages.InstallArchive(ctx, a); err != nil {
		t.Fatal(err)
	}
	got, err := b.Files.ReadFile(ctx, "/opt/racksail/runtimes/tool/1.0.0/tool", 0)
	if err != nil || string(got) != "ELF restic build\n" {
		t.Errorf("installed = %q, %v", got, err)
	}
	if info, err := b.Files.Stat(ctx, "/opt/racksail/runtimes/tool/1.0.0/tool"); err != nil || info.Perm() != 0o755 {
		t.Errorf("the program's mode = %v, %v", info.Perm(), err)
	}
	unnamed := a
	unnamed.File = ""
	if unnamed.FileName() != "tool_1.0.0_linux_amd64" {
		t.Errorf("a compressed download is called %q", unnamed.FileName())
	}
	broken := a
	broken.URL = "https://vendor.test/releases/v1.0.1/tool.bz2"
	broken.Dest = "/opt/racksail/runtimes/tool/1.0.1"
	m.SetDownload(broken.URL, []byte("not bzip2"))
	sum = sha256.Sum256([]byte("not bzip2"))
	broken.SHA256, broken.Size = hex.EncodeToString(sum[:]), 9
	if err := b.Packages.InstallArchive(ctx, broken); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a download that isn't bzip2: %v", err)
	}
	tarball := system.Archive{URL: url, SHA256: a.SHA256, Size: a.Size, Format: "tar.gz", Executable: true, Dest: "/opt/racksail/runtimes/tool/1.0.2"}
	if err := tarball.Validate(); err == nil {
		t.Error("a tarball was accepted as a program")
	}
}

// A program the simulation has no build of is still there to be found
// once it's installed, as checks that a tool is installed look for it.
func TestInstallUnknownProgram(t *testing.T) {
	ctx := context.Background()
	b := New(Options{}).Backend()
	a := system.Archive{URL: "https://vendor.test/releases/v2.0.0/tool_2.0.0_linux_amd64.bz2", SHA256: strings.Repeat("ab", 32), Size: 1 << 20,
		Format: system.FormatFileBzip2, File: "tool", Executable: true, Dest: "/opt/racksail/runtimes/tool/2.0.0"}
	if err := b.Packages.InstallArchive(ctx, a); err != nil {
		t.Fatal(err)
	}
	if info, err := b.Files.Stat(ctx, "/opt/racksail/runtimes/tool/2.0.0/tool"); err != nil || info.Perm() != 0o755 {
		t.Errorf("the program = %v, %v", info, err)
	}
	data := a
	data.URL, data.Format, data.File, data.Executable, data.Dest = "https://vendor.test/download/geo.mmdb", system.FormatFile, "", false, "/opt/racksail/data/geo/1"
	if err := b.Packages.InstallArchive(ctx, data); err != nil {
		t.Fatal(err)
	}
	if info, err := b.Files.Stat(ctx, "/opt/racksail/data/geo/1/geo.mmdb"); err != nil || info.Perm() != 0o644 {
		t.Errorf("the data file = %v, %v", info, err)
	}
	tarball := system.Archive{URL: "https://vendor.test/download/app-1.0.tar.gz", SHA256: a.SHA256, Size: a.Size, Format: "tar.gz", Dest: "/opt/racksail/runtimes/app/1.0"}
	if err := b.Packages.InstallArchive(ctx, tarball); err != nil {
		t.Fatal(err)
	}
	if list, err := b.Files.ReadDir(ctx, tarball.Dest); err != nil || len(list) != 1 {
		t.Errorf("an unpacked archive the simulation knows nothing of has %+v, %v", list, err)
	}
}

// Machines saved when the simulation wrote no file for one-file downloads
// get it when they're loaded.
func TestSavedMachinesGetTheirPrograms(t *testing.T) {
	ctx := context.Background()
	m := New(Options{})
	a := system.Archive{URL: "https://vendor.test/releases/v2.0.0/tool_2.0.0_linux_amd64.bz2", SHA256: strings.Repeat("ab", 32), Size: 1 << 20,
		Format: system.FormatFileBzip2, File: "tool", Executable: true, Dest: "/opt/racksail/runtimes/tool/2.0.0"}
	if err := m.Backend().Packages.InstallArchive(ctx, a); err != nil {
		t.Fatal(err)
	}
	gone := a
	gone.Dest = "/opt/racksail/runtimes/tool/1.9.0"
	if err := m.Backend().Packages.InstallArchive(ctx, gone); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	delete(m.files, a.Dest+"/tool")
	m.removeTree(gone.Dest)
	data, err := json.Marshal(m.snapshot())
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := load(data, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if info, err := loaded.Backend().Files.Stat(ctx, a.Dest+"/tool"); err != nil || info.Perm() != 0o755 {
		t.Errorf("the program after loading = %v, %v", info, err)
	}
	if _, err := loaded.Backend().Files.Stat(ctx, gone.Dest+"/tool"); err == nil {
		t.Error("a program whose directory was removed came back")
	}
}

func TestTreeAndArchives(t *testing.T) {
	ctx := context.Background()
	m := New(Options{})
	f := m.Backend().Files
	f.Mkdir(ctx, "/srv/racksail/accounts/blog", 0o750, system.Owner{})
	f.Mkdir(ctx, "/srv/racksail/accounts/blog/site", 0o755, system.Owner{})
	f.WriteFile(ctx, "/srv/racksail/accounts/blog/site/index.html", []byte("hi"), 0o644, system.Owner{})
	f.Symlink(ctx, "index.html", "/srv/racksail/accounts/blog/site/home.html")
	f.Symlink(ctx, "../../../../../etc/os-release", "/srv/racksail/accounts/blog/site/escape")
	tr, err := f.OpenTree(ctx, "/srv/racksail/accounts/blog")
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()
	if _, err := tr.Open("site/escape"); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a link out of the tree: %v", err)
	}
	// Links are never followed, not even ones that stay inside.
	if _, err := tr.Open("site/home.html"); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a link inside: %v", err)
	}
	if info, err := tr.Lstat("site/home.html"); err != nil || !info.IsSymlink() || info.Target != "index.html" {
		t.Errorf("lstat of the link = %+v, %v", info, err)
	}
	f.Mkdir(ctx, "/srv/racksail/accounts/blog/real", 0o755, system.Owner{})
	f.Symlink(ctx, "real", "/srv/racksail/accounts/blog/linked")
	if _, err := tr.Create("linked/x.txt", strings.NewReader("x"), 0o644, system.Owner{}); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("writing through a link: %v", err)
	}
	if _, err := tr.ReadDir("linked"); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("listing through a link: %v", err)
	}
	// A view below a managed root refuses paths through links too.
	view := f.Beneath("/srv/racksail")
	if _, err := view.ReadFile(ctx, "/srv/racksail/accounts/blog/linked/x", 0); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("reading through a link: %v", err)
	}
	if err := view.WriteFile(ctx, "/srv/racksail/accounts/blog/linked/x", nil, 0o644, system.Owner{}); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("writing through a link: %v", err)
	}
	if _, err := view.ReadFile(ctx, "/etc/os-release", 0); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("reading outside the view: %v", err)
	}
	if data, err := view.ReadFile(ctx, "/srv/racksail/accounts/blog/site/index.html", 0); err != nil || string(data) != "hi" {
		t.Errorf("reading inside the view = %q, %v", data, err)
	}
	stats, err := system.Pack(ctx, tr, system.PackSpec{Source: "site", Dest: "site.zip", Format: system.FormatZip, Exclude: []string{"escape"}})
	if err != nil || stats.Files != 1 || stats.Links != 1 {
		t.Fatalf("pack = %+v, %v", stats, err)
	}
	if _, err := system.Unpack(ctx, tr, system.UnpackSpec{Archive: "site.zip", Dest: "copy", Format: system.FormatZip, Owner: system.Owner{User: "racksail"}}); err != nil {
		t.Fatal(err)
	}
	info, err := f.Stat(ctx, "/srv/racksail/accounts/blog/copy/index.html")
	if err != nil || info.Owner != "racksail" {
		t.Errorf("unpacked = %+v, %v", info, err)
	}
}

// Opening a tree follows the links on the way to it, as opening a
// directory does on a server, so code that opens a directory others can
// change without a view below a root of its own is caught; a view refuses
// them, the directory itself included.
func TestTreesOpenThroughLinksUnlessBeneath(t *testing.T) {
	ctx := context.Background()
	m := New(Options{})
	f := m.Backend().Files
	for _, dir := range []string{"/mnt", "/mnt/disk", "/mnt/disk/www"} {
		if err := f.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{"/mnt/disk/etc": "/etc", "/mnt/disk/up": "../../etc", "/mnt/disk/loop": "loop", "/mnt/disk/web": "www"} {
		if err := f.Symlink(ctx, target, link); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{"/mnt/disk/etc", "/mnt/disk/up", "/mnt/disk/etc/systemd"} {
		tr, err := f.OpenTree(ctx, dir)
		if err != nil {
			t.Fatalf("opening %s: %v", dir, err)
		}
		if _, err := tr.Lstat("os-release"); err != nil && dir != "/mnt/disk/etc/systemd" {
			t.Errorf("%s didn't lead to /etc: %v", dir, err)
		}
		tr.Close()
		if _, err := f.Beneath("/mnt").OpenTree(ctx, dir); !errors.Is(err, system.ErrInvalid) {
			t.Errorf("a view opened %s: %v", dir, err)
		}
	}
	if _, err := f.OpenTree(ctx, "/mnt/disk/loop"); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a link to itself: %v", err)
	}
	if tr, err := f.Beneath("/mnt").OpenTree(ctx, "/mnt/disk/www"); err != nil {
		t.Errorf("a view of a directory: %v", err)
	} else {
		tr.Close()
	}
}

func TestOpenKeepsTheMachine(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	m, err := Open(dir, Options{Hostname: "kept"})
	if err != nil {
		t.Fatal(err)
	}
	b := m.Backend()
	if err := b.Files.Mkdir(ctx, "/srv/racksail/accounts/blog", 0o755, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := b.Files.WriteFile(ctx, "/srv/racksail/accounts/blog/index.html", []byte("<h1>kept</h1>"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := b.Users.CreateUser(ctx, system.User{Name: "blog", UID: 20000, Home: "/srv/racksail/accounts/blog"}); err != nil {
		t.Fatal(err)
	}
	if err := b.Packages.Install(ctx, system.PackageRequest{Name: "knot"}); err != nil {
		t.Fatal(err)
	}
	m.Log("knot.service", system.PriorityInfo, "zone loaded")
	if err := m.Flush(); err != nil {
		t.Fatal(err)
	}
	host := m.HostPath("/srv/racksail/accounts/blog/index.html")
	if data, err := os.ReadFile(host); err != nil || string(data) != "<h1>kept</h1>" {
		t.Errorf("the file on the host = %q, %v", data, err)
	}
	if err := b.Files.Remove(ctx, "/srv/racksail/accounts/blog/index.html"); err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(host); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a removed file stays on the host: %v", err)
	}

	again, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	b2 := again.Backend()
	if u, err := b2.Users.LookupUser(ctx, "blog"); err != nil || u.UID != 20000 {
		t.Errorf("user after reopening = %+v, %v", u, err)
	}
	if pkgs, _ := b2.Packages.Installed(ctx, "knot"); len(pkgs) != 1 {
		t.Error("installed packages are kept")
	}
	if st, _ := b2.Units.Status(ctx, "knot.service"); !st.Active() {
		t.Errorf("running services are kept: %+v", st)
	}
	if facts, _ := b2.Facts.Facts(ctx); facts.Hostname != "kept" {
		t.Errorf("hostname = %s", facts.Hostname)
	}
	page, _ := b2.Journal.Read(ctx, system.JournalQuery{Grep: "zone loaded"})
	if len(page.Entries) != 1 {
		t.Errorf("the journal is kept: %+v", page.Entries)
	}
	if _, err := os.Stat(filepath.Join(dir, "root", "srv", "racksail", "accounts", "blog")); err != nil {
		t.Errorf("the files are copied to the host again: %v", err)
	}
	os.WriteFile(filepath.Join(dir, "machine.json"), []byte(`{"version":99}`), 0o600)
	if _, err := Open(dir, Options{}); err == nil {
		t.Error("a machine saved by another version must be refused")
	}
}

func TestRealisticTimings(t *testing.T) {
	ctx := context.Background()
	fast := New(Options{}).Backend()
	start := time.Now()
	fast.Units.Restart(ctx, "ssh.service")
	if time.Since(start) > 50*time.Millisecond {
		t.Error("tests run without delays")
	}
	slow := New(Options{Realistic: true}).Backend()
	start = time.Now()
	slow.Units.Restart(ctx, "ssh.service")
	if d := time.Since(start); d < timings[opRestart] {
		t.Errorf("a realistic restart took %v", d)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	start = time.Now()
	slow.Packages.UpdateIndex(canceled)
	if time.Since(start) > 100*time.Millisecond {
		t.Error("a canceled context cuts the delay short")
	}
}

func TestCallsAreBounded(t *testing.T) {
	ctx := context.Background()
	m := New(Options{})
	f := m.Backend().Files
	for i := range maxCalls + maxCalls/5 {
		if err := f.WriteFile(ctx, fmt.Sprintf("/srv/racksail/f%d", i), nil, 0o644, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	calls := m.Calls()
	if len(calls) > maxCalls+maxCalls/10 || len(calls) < maxCalls {
		t.Errorf("%d calls kept", len(calls))
	}
	if last := calls[len(calls)-1]; last.Target != fmt.Sprintf("/srv/racksail/f%d", maxCalls+maxCalls/5-1) {
		t.Errorf("the latest call = %+v", last)
	}
}

// An upgrade offered in the security archive says so, as apt names the
// archive, and one offered again in the main archive doesn't.
func TestSecurityUpgradesSayWhereTheyComeFrom(t *testing.T) {
	ctx := context.Background()
	m := New(Options{})
	pkgs := m.Backend().Packages
	// sudo comes with every installed server.
	m.OfferSecurityUpgrade("sudo", "9.9.9-1+deb13u1")
	ups, err := pkgs.Upgradable(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(ups, func(p system.Package) bool { return p.Name == "sudo" })
	if i < 0 || ups[i].Version != "9.9.9-1+deb13u1" || ups[i].Origin != securityOrigin {
		t.Fatalf("upgradable = %+v", ups)
	}
	m.OfferUpgrade("sudo", "9.9.9-2")
	ups, _ = pkgs.Upgradable(ctx, true)
	if i := slices.IndexFunc(ups, func(p system.Package) bool { return p.Name == "sudo" }); i < 0 || ups[i].Origin == securityOrigin {
		t.Errorf("an upgrade from the main archive = %+v", ups)
	}
}

// A service systemd keeps restarting after it fails counts each restart,
// as NRestarts does, and runs again after each.
func TestServicesRestartAfterFailing(t *testing.T) {
	ctx := context.Background()
	m := New(Options{})
	units := m.Backend().Units
	m.RestartAfterFailure("cron.service", 3)
	st, err := units.Status(ctx, "cron.service")
	if err != nil {
		t.Fatal(err)
	}
	if st.Restarts != 3 || st.ActiveState != "active" || st.MainPID == 0 {
		t.Errorf("after three restarts = %+v", st)
	}
	log, _ := m.Backend().Journal.Read(ctx, system.JournalQuery{Units: []string{"cron.service"}, Grep: "restart counter is at 3"})
	if len(log.Entries) != 1 {
		t.Errorf("the journal = %+v", log.Entries)
	}
	// A service that doesn't run isn't restarted.
	if err := units.Stop(ctx, "cron.service"); err != nil {
		t.Fatal(err)
	}
	m.RestartAfterFailure("cron.service", 1)
	if st, _ := units.Status(ctx, "cron.service"); st.Restarts != 3 || st.ActiveState != "inactive" {
		t.Errorf("a stopped service = %+v", st)
	}
}
