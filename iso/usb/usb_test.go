package usb

import (
	"flag"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/debian"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

var update = flag.Bool("update", false, "rewrite golden files")

const bootScript = "config/includes.chroot_before_packages/usr/share/initramfs-tools/scripts/racksail"

func read(t *testing.T, file string) string {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// The image's lb config, so a change to what it is made of shows up in
// review.
func TestLiveBuildConfig(t *testing.T) {
	// Reading the script ties go test's cache to it, since sh reads it
	// outside the test process.
	read(t, "auto/config")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "lb"), []byte("#!/bin/sh\nfor arg in \"$@\"; do printf '%s\\n' \"$arg\"; done\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(env ...string) string {
		cmd := exec.Command("sh", "auto/config")
		cmd.Env = append([]string{"PATH=" + bin + ":/usr/bin:/bin"}, env...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return string(out)
	}
	out := run()
	golden := filepath.Join("testdata", "lb-config.golden")
	if *update {
		if err := os.WriteFile(golden, []byte(out), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if want := read(t, golden); out != want {
		t.Errorf("lb config differs from %s; run go test ./iso/usb -update after an intended change\n%s", golden, out)
	}
	if strings.Contains(out, "non-free") {
		t.Error("the image has only what Debian ships in main and contrib")
	}
	if out := run("RACKSAIL_MIRROR=http://mirror.example.test/debian/"); strings.Count(out, "http://mirror.example.test/debian/\n") != 3 {
		t.Errorf("the mirror applies to bootstrapping, the system and its sources:\n%s", out)
	}
}

func packages(t *testing.T) map[string]string {
	t.Helper()
	lists, err := filepath.Glob("config/package-lists/*.list.chroot")
	if err != nil || len(lists) < 3 {
		t.Fatalf("package lists = %v, %v", lists, err)
	}
	name := regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]+$`)
	seen := map[string]string{}
	for _, list := range lists {
		for line := range strings.Lines(read(t, list)) {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			if !name.MatchString(line) {
				t.Errorf("%s: %q isn't a package name", list, line)
			}
			if other, ok := seen[line]; ok {
				t.Errorf("%s is listed in %s and %s", line, other, list)
			}
			seen[line] = list
		}
	}
	return seen
}

// A server that runs from a stick has what an installed one starts with.
func TestPackageLists(t *testing.T) {
	seen := packages(t)
	for _, name := range installer.Packages("amd64") {
		// The kernel comes from auto/config. An installed server's GRUB is
		// set up on its system disk, which takes the packages that do so.
		if name == "linux-image-amd64" || name == "grub-efi-amd64" {
			continue
		}
		if _, ok := seen[name]; !ok {
			t.Errorf("an installed server starts with %s, which the USB image lacks", name)
		}
	}
	for _, name := range []string{"live-boot", "live-config"} {
		if _, ok := seen[name]; ok {
			t.Errorf("%s would look for an image of its own on every disk", name)
		}
	}
	// Podman takes memory on every server and only accounts' containers use
	// it, so it is installed when someone turns them on.
	if _, ok := seen["podman"]; ok {
		t.Error("podman isn't in the image")
	}
}

// What the image has of a module's software it has whole: a part of it does
// nothing until the rest is installed too, which every start would have to
// do again.
func TestModulesSoftwareIsWhole(t *testing.T) {
	seen := packages(t)
	manifests, err := filepath.Glob("../../modules/*/manifest.yaml")
	if err != nil || len(manifests) == 0 {
		t.Fatalf("manifests = %v, %v", manifests, err)
	}
	checked := 0
	for _, file := range manifests {
		man, err := modules.ParseManifest([]byte(read(t, file)))
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		for _, u := range man.Upstream {
			if u.Source.Type != "debian" || len(u.Source.Packages) == 0 || len(u.Arch) > 0 && !slices.Contains(u.Arch, "amd64") {
				continue
			}
			// The first package is the software, the others what it needs.
			if _, ok := seen[u.Source.Packages[0]]; !ok {
				continue
			}
			checked++
			for _, pkg := range u.Source.Packages {
				if _, ok := seen[pkg]; !ok {
					t.Errorf("the image has %s's %s without %s", man.Name, u.Source.Packages[0], pkg)
				}
			}
		}
	}
	if checked < 10 {
		t.Errorf("only %d of the modules' programs are in the image", checked)
	}
}

// The image with non-free firmware has what racksail install puts on a
// server for its network cards, disk controllers and screens.
func TestFirmware(t *testing.T) {
	var list []string
	for line := range strings.Lines(read(t, "firmware.list")) {
		if line = strings.TrimSpace(line); !strings.HasPrefix(line, "#") {
			list = append(list, line)
		}
	}
	// The image stays in memory, so it leaves out what hardly any server
	// that runs from a stick can use.
	large := []string{"firmware-atheros", "firmware-brcm80211", "firmware-iwlwifi", "firmware-mediatek", "firmware-netronome"}
	want := installer.DebianPackages("amd64")[debian.Firmware]
	for _, name := range large {
		if !slices.Contains(want, name) {
			t.Errorf("the installer doesn't know %s", name)
		}
	}
	want = slices.DeleteFunc(want, func(name string) bool { return slices.Contains(large, name) })
	slices.Sort(list)
	slices.Sort(want)
	if !slices.Equal(list, want) {
		t.Errorf("the firmware image has %v, and the installer installs %v", list, want)
	}
	for name := range packages(t) {
		if slices.Contains(list, name) {
			t.Errorf("%s isn't free, and the image without such firmware has it", name)
		}
	}
}

// The boot script touches one disk, the stick, and only reads it.
func TestBootScript(t *testing.T) {
	text := read(t, bootScript)
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "mount ") {
			continue
		}
		fromMemory := strings.Contains(line, "-t tmpfs") || strings.Contains(line, "-t overlay") || strings.Contains(line, "-o remount,ro") ||
			strings.Contains(line, `-t squashfs -o ro,loop "image/$name"`)
		if !fromMemory && !strings.HasPrefix(line, `mount -t vfat -o ro,noatime "$dev"`) {
			t.Errorf("the boot script mounts something other than its stick and what is in memory: %s", line)
		}
	}
	if !strings.Contains(text, "dev=/dev/disk/by-uuid/$stick\n") {
		t.Error("the boot script must find its stick by the file system GRUB names")
	}
	for _, want := range []string{"racksail.stick=*", "racksail.image=*", system.StickImageDir, ">memory\n", "sha256sum -c",
		// A layer that was made after the caches were doesn't have systemd
		// make them again at every start.
		`touch -r "$rootmnt/etc/.updated" "$rootmnt/usr"` + "\n",
		`echo "options zfs zfs_arc_max=$((size * 512))" >"$rootmnt/etc/modprobe.d/`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the boot script lacks %q", want)
		}
	}
	if usb.ProvingFile != usb.RunDir+"/trial" || !strings.Contains(text, "if grep -qxF \"tried=$image\" grubenv; then\n\t\t: >trial\n") {
		t.Error("the boot script must say that a new image has to prove itself, as its own Racksail may not run")
	}
	for _, module := range []string{"vfat", "loop", "squashfs", "overlay", "usb-storage", "uas"} {
		if hook := read(t, "config/includes.chroot_before_packages/etc/initramfs-tools/hooks/racksail-usb"); !strings.Contains(hook, module) {
			t.Errorf("the boot script needs the module %s, which the hook doesn't add", module)
		}
	}
}

// An array whose disks are there may be someone else's, such as one whose
// disks were moved here to be read, and starting it can write to them. So
// only Racksail starts arrays, under the names it knows them by.
func TestArraysStayDown(t *testing.T) {
	// live-build has a hook, 8040, that removes mdadm.conf.
	if hook := read(t, "config/hooks/normal/9000-racksail-usb.hook.chroot"); !strings.Contains(hook, "\ncat >/etc/mdadm/mdadm.conf <<'MDADM'\n") || !strings.Contains(hook, "\nAUTO -all\n") {
		t.Errorf("udev starts whatever arrays it finds:\n%s", hook)
	}
	if hook := read(t, "config/includes.chroot_before_packages/etc/initramfs-tools/hooks/racksail-usb"); !strings.Contains(hook, "\techo mdadm\n") || !strings.Contains(hook, `rm -f "$DESTDIR"/lib/udev/rules.d/*md-raid*`) {
		t.Errorf("arrays start before the system does:\n%s", hook)
	}
}

// The image is the same for every server, so it has nothing that would tell
// one from another.
func TestHooks(t *testing.T) {
	hook := read(t, "config/hooks/normal/9000-racksail-usb.hook.chroot")
	for _, want := range []string{"rm -f /etc/ssh/ssh_host_*", ": >/etc/machine-id", "passwd --lock root", "\ndisable *\n", "systemctl preset-all"} {
		if !strings.Contains(hook, want) {
			t.Errorf("the hook lacks %q", want)
		}
	}
	// Nothing of /boot is in the image, so what a stick gets from there is
	// moved out of it.
	for _, name := range usb.StartFiles() {
		if dir, file := path.Split(name); dir == "/usr/lib/memtest86+/" && (!strings.Contains(hook, " /boot/"+file+" ") || !strings.Contains(hook, " "+dir+"\n")) {
			t.Errorf("the image has no %s", name)
		}
	}
}

// The kernel's headers are only for servers that compile ZFS, so they are
// on the stick and not in the system, where every server would have them in
// its memory.
func TestHeadersStayOnTheStick(t *testing.T) {
	if hook := read(t, "config/hooks/normal/9100-racksail-headers.hook.chroot"); !strings.Contains(hook, "\ncd /headers\napt-get download ") {
		t.Errorf("the hook installs the headers:\n%s", hook)
	}
	build := read(t, "build.sh")
	for line := range strings.Lines(build) {
		if strings.Contains(line, "/image/debian.squashfs\" ") && !strings.Contains(line, " headers ") {
			t.Errorf("the system gets the headers: %s", line)
		}
	}
	if !strings.Contains(build, `"$dir/image/`+usb.HeadersFile+`"`) {
		t.Error("the image lacks the headers")
	}
	for name := range packages(t) {
		if strings.HasPrefix(name, "linux-headers") {
			t.Errorf("%s is in the system", name)
		}
	}
}

func TestScriptsParse(t *testing.T) {
	scripts := map[string]string{
		"auto/config": "sh",
		"config/hooks/normal/9000-racksail-usb.hook.chroot":                             "sh",
		"config/hooks/normal/9100-racksail-headers.hook.chroot":                         "sh",
		"config/hooks/normal/9900-racksail-trim.hook.chroot":                            "sh",
		"config/includes.chroot_before_packages/etc/initramfs-tools/hooks/racksail-usb": "sh",
		"build.sh": "bash",
	}
	for file, shell := range scripts {
		info, err := os.Stat(file)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0o111 == 0 {
			t.Errorf("%s must be executable", file)
		}
		if out, err := exec.Command(shell, "-n", file).CombinedOutput(); err != nil {
			t.Errorf("%s: %v\n%s", file, err, out)
		}
	}
	if out, err := exec.Command("sh", "-n", bootScript).CombinedOutput(); err != nil {
		t.Errorf("%s: %v\n%s", bootScript, err, out)
	}
	// make ci-lint runs ShellCheck in CI; this runs it wherever it's
	// installed, so a mistake shows up before an image build does.
	shellcheck, err := exec.LookPath("shellcheck")
	if err != nil {
		t.Log("ShellCheck isn't installed; make ci-lint runs it in CI")
		return
	}
	files := slices.Sorted(maps.Keys(scripts))
	if out, err := exec.Command(shellcheck, files...).CombinedOutput(); err != nil {
		t.Errorf("ShellCheck: %v\n%s", err, out)
	}
	if out, err := exec.Command(shellcheck, "--shell=sh", bootScript).CombinedOutput(); err != nil {
		t.Errorf("ShellCheck: %v\n%s", err, out)
	}
}

// build.sh checks what it was given before it needs root. A stand-in for id
// says it doesn't run as root, so a run that passes the checks stops there.
func TestBuildChecksWhatItIsGiven(t *testing.T) {
	read(t, "build.sh")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "id"), []byte("#!/bin/sh\necho 1000\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	elf := func(name string, machine byte) string {
		header := make([]byte, 64)
		copy(header, "\x7fELF\x02\x01\x01")
		header[18] = machine
		file := filepath.Join(bin, name)
		if err := os.WriteFile(file, header, 0o755); err != nil {
			t.Fatal(err)
		}
		return file
	}
	amd64, arm64 := elf("racksail-linux-amd64", 62), elf("racksail-linux-arm64", 183)
	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"no version":              {[]string{"--binary", amd64}, "--version must be a version"},
		"version without a value": {[]string{"--binary", amd64, "--version"}, "--version needs a value"},
		"no binary":               {[]string{"--version", "1.2.3"}, "--binary must name the racksail binary for amd64"},
		"another arch's binary":   {[]string{"--binary", arm64, "--version", "1.2.3"}, arm64 + " isn't the racksail binary for amd64"},
		"all there":               {[]string{"--binary", amd64, "--version", "1.2.3-rc.1", "--firmware"}, "live-build needs root"},
	} {
		cmd := exec.Command("bash", append([]string{"build.sh"}, c.args...)...)
		cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin"}
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), "iso/usb/build.sh: "+c.want) {
			t.Errorf("%s: %v\n%s", name, err, out)
		}
	}
}
