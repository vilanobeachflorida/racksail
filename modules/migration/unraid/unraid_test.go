package unraid

import (
	"context"
	"errors"
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
	fixtures "github.com/vilanobeachflorida/racksail/test/fixtures/migration"
)

// fixtureFiles reads the synthetic server as the SSH reach does.
func fixtureFiles(t *testing.T) Files {
	t.Helper()
	root, err := fs.Sub(fixtures.Unraid(), "files")
	if err != nil {
		t.Fatal(err)
	}
	read := func(p string) []byte {
		data, err := fs.ReadFile(root, strings.TrimPrefix(p, "/"))
		if err != nil {
			return nil
		}
		return data
	}
	f := Files{Config: map[string][]byte{}, Domains: map[string][]byte{}, Sizes: map[string]int64{},
		Disks: read(emhttpDisks), Syslinux: read("/boot/syslinux/syslinux.cfg"), Version: parseCfg(read(versionFile))["version"]}
	err = fs.WalkDir(root, "boot/config", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		f.Config[strings.TrimPrefix(p, "boot/config/")] = read(p)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	entries, err := fs.ReadDir(root, "etc/libvirt/qemu")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		f.Domains[e.Name()] = read("etc/libvirt/qemu/" + e.Name())
	}
	err = fs.WalkDir(root, "mnt", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		f.Sizes["/"+p] = info.Size()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func itemOf(t *testing.T, p *plan, key string) capabilities.ArchiveItem {
	t.Helper()
	for _, it := range p.inv.Items {
		if it.Key == key {
			return it
		}
	}
	t.Fatalf("the inventory has no %s: %+v", key, p.inv.Items)
	return capabilities.ArchiveItem{}
}

func hasWarning(p *plan, parts ...string) bool {
	return slices.ContainsFunc(p.inv.Warnings, func(w hooks.ImportWarning) bool {
		for _, s := range parts {
			if !strings.Contains(w.Message, s) {
				return false
			}
		}
		return true
	})
}

func TestParseServer(t *testing.T) {
	c, err := Parse(fixtureFiles(t))
	if err != nil {
		t.Fatal(err)
	}
	if c.Hostname != "Tower" || c.Version != "6.12.13" || !c.Docker || !c.VMs || c.AppData != "/mnt/user/appdata" {
		t.Errorf("the server is %+v", c)
	}
	var slots []string
	for _, d := range c.Array {
		slots = append(slots, d.Slot+":"+d.Kind+":"+d.Serial+":"+d.FileSystem)
	}
	if want := []string{"parity:parity:VAJPAR01:", "disk1:data:VAJDAT01:xfs", "disk2:data:ZGY0DAT2:btrfs", "disk3:data:ZGY0DAT3:xfs"}; !slices.Equal(slots, want) {
		t.Errorf("the array is %v, want %v", slots, want)
	}
	if len(c.Pools) != 1 || c.Pools[0].Name != "cache" || c.Pools[0].FileSystem != "btrfs" || c.Pools[0].Profile != "raid1" || len(c.Pools[0].Devices) != 2 {
		t.Errorf("the pools are %+v", c.Pools)
	}
	if c.Array[1].SizeBytes != 7814026532<<10 {
		t.Errorf("disk1 holds %d bytes", c.Array[1].SizeBytes)
	}
	if len(c.Shares) != 5 || len(c.Users) != 2 || c.Users[0].Description != "Jo Example" {
		t.Errorf("shares %+v, users %+v", c.Shares, c.Users)
	}
	n := c.Network
	if n.DHCP || n.Address != "192.0.2.20" || n.Gateway != "192.0.2.1" || n.Bridge != "br0" || len(n.DNS) != 1 {
		t.Errorf("the network is %+v", n)
	}
	if len(c.Templates) != 2 || len(c.Domains) != 2 || !slices.Equal(c.Plugins, []string{"unassigned.devices"}) {
		t.Errorf("templates %+v, domains %d, plugins %v", c.Templates, len(c.Domains), c.Plugins)
	}
	if c.ACSOverride != "downstream,multifunction" || !slices.Equal(c.VFIO, []string{"10de:1c82", "10de:0fb9"}) {
		t.Errorf("ACS %q, vfio %v", c.ACSOverride, c.VFIO)
	}
	win := c.Domains[slices.IndexFunc(c.Domains, func(d Domain) bool { return d.Name == "Windows 11" })]
	if !win.UEFI || !win.TPM || win.CPUs != 4 || win.MemoryMB != 8192 || len(win.Disks) != 1 || len(win.CDROMs) != 1 || len(win.Passthrough) != 1 || win.Passthrough[0] != "PCI 0000:01:00.0" {
		t.Errorf("Windows 11 is %+v", win)
	}
}

func TestPlanOfServer(t *testing.T) {
	c, err := Parse(fixtureFiles(t))
	if err != nil {
		t.Fatal(err)
	}
	p, err := buildPlan(c, Options{Parity: []string{"NEWPAR01"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.inv.Validate(); err != nil {
		t.Fatalf("the inventory isn't valid: %v", err)
	}
	if len(p.inv.Accounts) != 0 || p.inv.Source.Product != Name || p.inv.Source.Hostname != "Tower" {
		t.Errorf("the source is %+v with %d accounts", p.inv.Source, len(p.inv.Accounts))
	}
	// The array's data disks keep their file systems, and the new parity
	// disk takes the old one's place, which stays out of the pool.
	array := itemOf(t, p, "pool:array").Pool
	var disks []string
	for _, d := range array.Disks {
		disks = append(disks, d.Slot+":"+d.Role+":"+d.Serial+":"+d.FileSystem)
	}
	if want := []string{"disk1:data:VAJDAT01:xfs", "disk2:data:ZGY0DAT2:btrfs", "disk3:data:ZGY0DAT3:xfs", "parity:parity:NEWPAR01:"}; array.Type != "parity" || !slices.Equal(disks, want) {
		t.Errorf("the array is %s %v, want %v", array.Type, disks, want)
	}
	if parity := array.Disks[3]; parity.SizeBytes != array.Disks[0].SizeBytes {
		t.Errorf("the new parity disk is asked to hold %d bytes", parity.SizeBytes)
	}
	if !hasWarning(p, "NEWPAR01", "parity (VAJPAR01)", "left as it is") {
		t.Errorf("the plan doesn't say the old parity disk is kept: %+v", p.inv.Warnings)
	}
	cache := itemOf(t, p, "pool:cache").Pool
	if cache.Type != "btrfs" || len(cache.Disks) != 2 || cache.Disks[1].Serial != "S4EWNX0CACHE2" {
		t.Errorf("the cache pool is %+v", cache)
	}

	places := map[string]string{
		dataKey("share:media", "files"):            "array/media",
		dataKey("share:appdata", "files"):          "cache/appdata",
		dataKey("share:backups", "files"):          "array/backups",
		dataKey("app:plex-media-server", "config"): "cache/appdata/plex",
		dataKey("app:pihole", "pihole"):            "cache/appdata/pihole/etc",
		dataKey("vm:Windows-11", "disk0"):          "cache/domains/Windows11/vdisk1.img",
		dataKey("vm:HomeAssistant", "disk0"):       "cache/domains/haos/haos_ova.qcow2",
	}
	for k, want := range places {
		if got := p.places[k]; got != want {
			t.Errorf("%s is at %q, want %q", k, got, want)
		}
	}

	media := itemOf(t, p, "share:media").Share
	if !slices.Equal(media.Protocols, []string{"smb", "nfs"}) || !media.Guest || media.Users["share_user:jo"] != "write" {
		t.Errorf("media is %+v", media)
	}
	backups := itemOf(t, p, "share:backups").Share
	if backups.Guest || !backups.TimeMachine || backups.Users["share_user:sam"] != "read" || backups.Users["share_user:jo"] != "write" {
		t.Errorf("backups is %+v", backups)
	}
	if !hasWarning(p, "backups", "run the mover") || !hasWarning(p, "share system") {
		t.Errorf("the plan doesn't warn of the mover or the system share: %+v", p.inv.Warnings)
	}

	plex := itemOf(t, p, "app:plex-media-server")
	if plex.App.Image != "plexinc/pms-docker:latest" || plex.App.WebPort != 32400 || plex.App.Env["TZ"] != "Europe/Amsterdam" || plex.App.Env["PLEX_CLAIM"] != "" {
		t.Errorf("Plex is %+v", plex.App)
	}
	if len(plex.App.Ports) != 2 || plex.App.Ports[1].Protocol != "udp" {
		t.Errorf("Plex publishes %+v", plex.App.Ports)
	}
	if !slices.Contains(plex.App.Volumes, capabilities.AppVolume{Share: "share:media", Path: "/media", ReadOnly: true}) ||
		!slices.Contains(plex.App.Volumes, capabilities.AppVolume{Data: "config", Path: "/config"}) || len(plex.App.Volumes) != 2 {
		t.Errorf("Plex mounts %+v", plex.App.Volumes)
	}
	if p.secretEnv["app:plex-media-server"]["PLEX_CLAIM"] != "claim-synthetic-token" {
		t.Errorf("Plex's masked variables are %v", p.secretEnv["app:plex-media-server"])
	}
	if !hasWarning(p, "/tmp", "/transcode") || !hasWarning(p, "/dev/dri") || !hasWarning(p, "pihole", "br0") || !hasWarning(p, "--cap-add=NET_ADMIN") {
		t.Errorf("the apps' warnings are %+v", p.inv.Warnings)
	}

	win := itemOf(t, p, "vm:Windows-11").VM
	if win.Firmware != "uefi" || !win.TPM || win.MemoryMB != 8192 || len(win.Disks) != 1 || win.Disks[0].Bus != "virtio" || !slices.Equal(win.Networks, []string{"lan"}) || !strings.Contains(win.Definition, "<domain") {
		t.Errorf("Windows 11 is %+v", win)
	}
	ha := itemOf(t, p, "vm:HomeAssistant").VM
	if ha.MemoryMB != 2048 || !slices.Equal(ha.Networks, []string{"nat"}) || ha.Disks[0].Bus != "sata" {
		t.Errorf("Home Assistant is %+v", ha)
	}
	for _, parts := range [][]string{
		{"PCI 0000:01:00.0"}, {"USB 10c4:ea60"}, {"Win11.iso"}, {"unassigned.devices"},
		{"pcie_acs_override=downstream,multifunction"}, {"10de:1c82"}, {"192.0.2.20", "br0"}, {"without their passwords"},
	} {
		if !hasWarning(p, parts...) {
			t.Errorf("no warning says %v: %+v", parts, p.inv.Warnings)
		}
	}
}

func TestPlanSafety(t *testing.T) {
	f := fixtureFiles(t)
	c, err := Parse(f)
	if err != nil {
		t.Fatal(err)
	}
	// The old disks never take the new parity.
	for _, serial := range []string{"VAJPAR01", "VAJDAT01", "S4EWNX0CACHE1", "WDC_WD80EFAX-68KNBN0_VAJPAR01"} {
		_, err := buildPlan(c, Options{Parity: []string{serial}})
		if i18n.From(err).Code != ErrParityDisk.Code {
			t.Errorf("%s took the new parity: %v", serial, err)
		}
	}
	if _, err := buildPlan(c, Options{Parity: []string{"NEW1", "NEW1"}}); i18n.From(err).Code != ErrParityDisk.Code {
		t.Errorf("one disk took the parity twice: %v", err)
	}
	// Without a new parity disk the array comes over without parity, and
	// the old parity disk stays out of it.
	p, err := buildPlan(c, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(itemOf(t, p, "pool:array").Pool.Disks, func(d capabilities.PoolDisk) bool { return d.Role == "parity" }) {
		t.Error("the old parity disk is in the pool")
	}
	if !hasWarning(p, "without parity", "VAJPAR01") {
		t.Errorf("the plan doesn't say the array comes without parity: %+v", p.inv.Warnings)
	}
	// A data disk the array emulates from parity has no files of its own.
	for _, status := range []string{"DISK_DSBL", "DISK_NP_DSBL", "DISK_WRONG"} {
		g := f
		g.Disks = []byte(strings.Replace(string(f.Disks), `id="ST4000VN008-2DR166_ZGY0DAT2"`+"\nstatus=\"DISK_OK\"", `id="ST4000VN008-2DR166_ZGY0DAT2"`+"\nstatus=\""+status+"\"", 1))
		c, err := Parse(g)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := buildPlan(c, Options{}); i18n.From(err).Code != ErrEmulatedDisk.Code || !strings.Contains(err.Error(), "disk2") {
			t.Errorf("%s: %v", status, err)
		}
	}
	// A disk missing from its slot is known only by the ID the array
	// keeps, and its files are only in parity too.
	g := f
	g.Disks = []byte(strings.Replace(string(f.Disks), `id="ST4000VN008-2DR166_ZGY0DAT2"`+"\nstatus=\"DISK_OK\"", `id=""`+"\nidSb=\"ST4000VN008-2DR166_ZGY0DAT2\"\nstatus=\"DISK_NP_DSBL\"", 1))
	if c, err := Parse(g); err != nil {
		t.Fatal(err)
	} else if _, err := buildPlan(c, Options{}); i18n.From(err).Code != ErrEmulatedDisk.Code || !strings.Contains(err.Error(), "missing") {
		t.Errorf("a missing disk: %v", err)
	}
	// Without disks.ini nothing says which disk is where.
	g = f
	g.Disks = nil
	if _, err := Parse(g); i18n.From(err).Code != ErrNoAssignments.Code {
		t.Errorf("no assignments: %v", err)
	}
}

func TestEncryptedDisks(t *testing.T) {
	f := fixtureFiles(t)
	f.Disks = []byte(strings.NewReplacer(`fsType="xfs"`, `fsType="luks:xfs"`, `fsType="btrfs"`, `fsType="luks:btrfs"`).Replace(string(f.Disks)))
	c, err := Parse(f)
	if err != nil {
		t.Fatal(err)
	}
	p, err := buildPlan(c, Options{})
	if err != nil {
		t.Fatal(err)
	}
	array := itemOf(t, p, "pool:array").Pool
	if !array.Encrypted || array.Disks[0].Encrypted || array.Disks[0].FileSystem != "xfs" || !p.encrypted["pool:array"] {
		t.Errorf("the array is %+v", array)
	}
	if !hasWarning(p, "encrypted", "key") {
		t.Errorf("the plan doesn't ask for the key: %+v", p.inv.Warnings)
	}
	im := &Importer{env: source.Env{
		Settings: source.Settings{Options: map[string]string{OptionKey: "secret:mig/options.key"}},
		Secret: func(_ context.Context, s hooks.SecretSetting) (string, error) {
			if s != source.OptionSecret(OptionKey) {
				return "", errors.New("not the key")
			}
			return "synthetic passphrase", nil
		},
	}, files: fixedReader{f}}
	inv, err := im.Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(inv.Warnings, func(w hooks.ImportWarning) bool { return strings.Contains(w.Message, "give the key") }) {
		t.Error("the plan asks for a key it has")
	}
	got, err := im.Secrets(context.Background(), inv.Items)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(got, capabilities.ArchiveSecret{Item: "pool:array", Name: "key", Value: "synthetic passphrase"}) {
		t.Errorf("secrets %+v", got)
	}
}

type fixedReader struct{ f Files }

func (r fixedReader) read(context.Context) (Files, error) { return r.f, nil }

func TestTransfers(t *testing.T) {
	f := fixtureFiles(t)
	for _, c := range []struct {
		disks  string
		method hooks.TransferMethod
	}{{"", hooks.TransferAdopt}, {"keep", hooks.TransferAdopt}, {"copy", hooks.TransferMounted}} {
		im := &Importer{env: source.Env{Settings: source.Settings{Options: map[string]string{OptionDisks: c.disks}}}, files: fixedReader{f}}
		inv, err := im.Scan(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		ts, err := im.Transfers(context.Background(), inv.Items)
		if err != nil {
			t.Fatal(err)
		}
		if err := hooks.ValidateTransfers(ts); err != nil {
			t.Fatalf("%s: %v", c.disks, err)
		}
		// Every item with data has each of its data filled once.
		want := 0
		for _, it := range inv.Items {
			want += len(it.Data)
		}
		if len(ts) != want || want == 0 {
			t.Errorf("%s: %d transfers for %d data", c.disks, len(ts), want)
		}
		for _, tr := range ts {
			if tr.Method != c.method {
				t.Errorf("%s: %s comes over by %s", c.disks, tr.Item, tr.Method)
			}
			place, _, _ := strings.Cut(tr.Path, "/")
			if !slices.Contains([]string{"array", "cache"}, place) {
				t.Errorf("%s: %s is in %s", c.disks, tr.Item, place)
			}
		}
		i := slices.IndexFunc(ts, func(tr hooks.ImportTransfer) bool { return tr.Item == "vm:Windows-11" })
		if i < 0 || ts[i].SizeBytes != f.Sizes["/mnt/user/domains/Windows11/vdisk1.img"] {
			t.Errorf("%s: Windows 11's disk comes over as %+v", c.disks, ts)
		}
		secrets, err := im.Secrets(context.Background(), inv.Items)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(secrets, capabilities.ArchiveSecret{Item: "app:pihole", Name: "spec.secretEnv", Value: "WEBPASSWORD=synthetic-admin-password\n"}) {
			t.Errorf("%s: secrets %+v", c.disks, secrets)
		}
	}
}

// Read over SSH, the server keeps its disks: its pools stay out of the
// inventory, nothing only moving the disks needs is asked or refused, and
// every item's data is copied over the network from where it is served.
func TestTransfersOverNetwork(t *testing.T) {
	f := fixtureFiles(t)
	f.Disks = []byte(strings.Replace(string(f.Disks), `id="ST4000VN008-2DR166_ZGY0DAT2"`+"\nstatus=\"DISK_OK\"", `id="ST4000VN008-2DR166_ZGY0DAT2"`+"\nstatus=\"DISK_DSBL\"", 1))
	settings := source.Settings{Reach: source.ReachSSH, SSH: &source.SSHSettings{Host: "192.0.2.20", User: "root", HostKey: "SHA256:" + strings.Repeat("A", 43)},
		Options: map[string]string{OptionParity: "VAJPAR01"}}
	im := &Importer{env: source.Env{Reach: source.ReachSSH, Settings: settings}, files: fixedReader{f}}
	inv, err := im.Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := inv.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, it := range inv.Items {
		if it.Type == capabilities.ItemPool {
			t.Errorf("the pool %s is in the inventory", it.Key)
		}
	}
	for _, w := range inv.Warnings {
		if strings.Contains(w.Message, "parity") || strings.Contains(w.Message, "mover") {
			t.Errorf("a warning only moving the disks needs: %s", w.Message)
		}
	}
	ts, err := im.Transfers(context.Background(), inv.Items)
	if err != nil {
		t.Fatal(err)
	}
	if err := hooks.ValidateTransfers(ts); err != nil {
		t.Fatal(err)
	}
	paths := map[string]string{}
	for _, tr := range ts {
		if tr.Method != hooks.TransferRsync || tr.SSH == nil || tr.SSH.Host != "192.0.2.20" {
			t.Errorf("%s comes over as %+v", tr.Item, tr)
		}
		paths[dataKey(tr.Item, tr.Data)] = tr.Path
	}
	for k, want := range map[string]string{
		dataKey("share:media", "files"):            "/mnt/user/media",
		dataKey("share:appdata", "files"):          "/mnt/user/appdata",
		dataKey("app:plex-media-server", "config"): "/mnt/user/appdata/plex",
		dataKey("vm:Windows-11", "disk0"):          "/mnt/user/domains/Windows11/vdisk1.img",
		dataKey("vm:HomeAssistant", "disk0"):       "/mnt/cache/domains/haos/haos_ova.qcow2",
	} {
		if paths[k] != want {
			t.Errorf("%s is read from %q, want %q", k, paths[k], want)
		}
	}
	secrets, err := im.Secrets(context.Background(), inv.Items)
	if err != nil || slices.ContainsFunc(secrets, func(s capabilities.ArchiveSecret) bool { return s.Name == "key" }) {
		t.Errorf("secrets %+v: %v", secrets, err)
	}
}

func TestVMsWithoutSizes(t *testing.T) {
	f := fixtureFiles(t)
	f.Sizes = nil
	c, err := Parse(f)
	if err != nil {
		t.Fatal(err)
	}
	p, err := buildPlan(c, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(p.inv.Items, func(it capabilities.ArchiveItem) bool { return it.Type == capabilities.ItemVM }) {
		t.Error("a VM whose disks' sizes aren't known came over")
	}
	if !hasWarning(p, "Windows 11 stays behind", "vdisks.txt") {
		t.Errorf("warnings %+v", p.inv.Warnings)
	}
	for k := range p.places {
		if strings.HasPrefix(k, "vm:") {
			t.Errorf("%s has a place", k)
		}
	}
}

func TestValidateOptions(t *testing.T) {
	for opt, ok := range map[string]bool{
		"":                       true,
		"NEW1":                   true,
		"NEW1, NEW2":             true,
		"NEW1,NEW1":              false,
		"A,B,C,D,E,F,G":          false,
		"a b":                    false,
		"bad\tserial":            false,
		strings.Repeat("x", 200): false,
	} {
		errs := validate(source.Settings{Options: map[string]string{OptionParity: opt}})
		if (len(errs) == 0) != ok {
			t.Errorf("%q: %v", opt, errs)
		}
		for _, e := range errs {
			if e.Path != "spec.settings.options.parity" {
				t.Errorf("%q is wrong at %s", opt, e.Path)
			}
		}
	}
}

func TestParseCfg(t *testing.T) {
	got := parseCfg([]byte("# comment\nNAME=\"Tower\"\nCOMMENT='it''s'\nIPADDR[0]=\"192.0.2.1\"\nbare=word # note\nquoted=\"a \\\"b\\\" c\"\nnot a setting\n=empty\nkey with space=\"x\"\n"))
	want := map[string]string{"NAME": "Tower", "COMMENT": "it", "IPADDR[0]": "192.0.2.1", "bare": "word", "quoted": `a "b" c`}
	if len(got) != len(want) {
		t.Errorf("parsed %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	secs := parseIni([]byte("ignored=\"1\"\n[\"disk1\"]\nid=\"X_Y\"\n\n[\"cache\"]\nname=\"cache\"\n"))
	if len(secs) != 2 || secs[0].Name != "disk1" || secs[0].Values["id"] != "X_Y" || secs[1].Values["name"] != "cache" {
		t.Errorf("sections %+v", secs)
	}
	if serialOf("WDC_WD80EFAX-68KNBN0_VAJPAR01") != "VAJPAR01" || serialOf("PLAIN") != "PLAIN" || serialOf("TRAILING_") != "TRAILING_" {
		t.Error("serials")
	}
	for in, want := range map[string]int{"8388608|KiB": 8192, "2|GiB": 2048, "1073741824|b": 1024, "x|KiB": 0, "5|parsec": 0, "-1|": 0} {
		v, u, _ := strings.Cut(in, "|")
		if got := memoryMB(v, u); got != want {
			t.Errorf("memory %s = %d, want %d", in, got, want)
		}
	}
	if got := parseSizes([]byte("123\t/mnt/user/a.img\nnope\n-5\t/mnt/b\n77 /mnt/cache/c.qcow2\n9\trelative\n")); len(got) != 2 || got["/mnt/user/a.img"] != 123 || got["/mnt/cache/c.qcow2"] != 77 {
		t.Errorf("sizes %v", got)
	}
}

func TestResolve(t *testing.T) {
	c, err := Parse(fixtureFiles(t))
	if err != nil {
		t.Fatal(err)
	}
	b := &builder{c: c, array: arrayName, pools: map[string]bool{"array": true, "cache": true}, shares: map[string]Share{}}
	for _, s := range c.Shares {
		b.shares[s.Name] = s
	}
	for in, want := range map[string]string{
		"/mnt/user/media/Movies":     "array media/Movies media",
		"/mnt/user0/appdata/x":       "array appdata/x appdata",
		"/mnt/user/appdata/plex":     "cache appdata/plex appdata",
		"/mnt/disk2/media/Shows":     "disk2 media/Shows media",
		"/mnt/cache/domains/a.img":   "cache domains/a.img domains",
		"/mnt/disk9/media":           "",
		"/mnt/user/unknown/x":        "",
		"/mnt/user":                  "",
		"/boot/config":               "",
		"/mnt/user/media/../../etc":  "",
		"/mnt/remotes/nas/share/abc": "",
	} {
		place, rest, share, ok := b.resolve(in)
		got := ""
		if ok {
			got = place + " " + rest + " " + share
		}
		if got != want {
			t.Errorf("%s resolves to %q, want %q", in, got, want)
		}
	}
}
