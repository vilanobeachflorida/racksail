package unraid

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/docs/site"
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
	// Docker's containers, as the SSH reach lists them.
	err = fs.WalkDir(root, strings.TrimPrefix(dockerContainers, "/"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || path.Base(p) != "config.v2.json" {
			return err
		}
		var c struct{ Name string }
		if err := json.Unmarshal(read(p), &c); err != nil {
			return err
		}
		f.Containers, f.ContainersKnown = append(f.Containers, strings.TrimPrefix(c.Name, "/")), true
		return nil
	})
	if err != nil {
		t.Fatal(err)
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
	if len(c.Templates) != 3 || len(c.Domains) != 2 || !slices.Equal(c.Plugins, []string{"unassigned.devices"}) {
		t.Errorf("templates %+v, domains %d, plugins %v", c.Templates, len(c.Domains), c.Plugins)
	}
	if !c.ContainersKnown || len(c.Containers) != 2 || !c.Containers["pihole"] || c.Containers["jellyfin"] {
		t.Errorf("Docker's containers are %v", c.Containers)
	}
	if lan := c.LANNetworks["br0"]; lan.Subnet != "192.0.2.0/24" || lan.Gateway != "192.0.2.1" || lan.Range != "192.0.2.128/25" {
		t.Errorf("the LAN networks are %+v", c.LANNetworks)
	}
	if s := c.ShareSettings; !s.UserShares || s.DiskShares || !s.CacheEnabled || !s.NFS {
		t.Errorf("the shares' settings are %+v", s)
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
	if !hasWarning(p, "/tmp", "/transcode") || !hasWarning(p, "pihole", "192.0.2.53", "br0", "192.0.2.0/24", "192.0.2.1") {
		t.Errorf("the apps' warnings are %+v", p.inv.Warnings)
	}
	// The template travels with the app, for the containers module to
	// read devices, labels and extra parameters from, its masked
	// variable's value left out; what apps here have settings for isn't
	// warned of.
	if !strings.Contains(plex.App.Template, "<Name>Plex-Media-Server</Name>") || !strings.Contains(plex.App.Template, `Mask="true"></Config>`) ||
		strings.Contains(plex.App.Template, "claim-synthetic-token") || !strings.Contains(plex.App.Template, `Type="Device"`) {
		t.Errorf("Plex's template travels as %s", plex.App.Template)
	}
	if hasWarning(p, "/dev/dri") || hasWarning(p, "NET_ADMIN") || hasWarning(p, "--dns") {
		t.Errorf("the plan warns of settings that come over: %+v", p.inv.Warnings)
	}
	// Pi-hole had its own address on the LAN: it publishes no ports here,
	// where they would take the server's own.
	pihole := itemOf(t, p, "app:pihole").App
	if pihole.Network != "br0" || len(pihole.Ports) != 0 || pihole.Template == "" {
		t.Errorf("Pi-hole is %+v", pihole)
	}
	// The template of a container the server no longer has stays behind.
	if slices.ContainsFunc(p.inv.Items, func(it capabilities.ArchiveItem) bool { return it.Key == "app:jellyfin" }) || !hasWarning(p, "jellyfin", "no longer has") {
		t.Errorf("a removed container's template came over: %+v", p.inv.Warnings)
	}

	win := itemOf(t, p, "vm:Windows-11").VM
	if win.Firmware != "uefi" || !win.TPM || win.MemoryMB != 8192 || len(win.Disks) != 1 || win.Disks[0].Bus != "virtio" || !slices.Equal(win.Networks, []string{"lan"}) || !strings.Contains(win.Definition, "<domain") {
		t.Errorf("Windows 11 is %+v", win)
	}
	// Its console's password stays behind; the rest of its definition is
	// as it was.
	if strings.Contains(win.Definition, "synthetic-vnc-password") || !strings.Contains(win.Definition, `<graphics type="vnc" port="-1" autoport="yes" websocket="-1" listen="0.0.0.0" keymap="en-us">`) ||
		!strings.Contains(win.Definition, "<listen type='address' address='0.0.0.0'/>") || !strings.Contains(win.Definition, "<tpm model='tpm-tis'>") {
		t.Errorf("Windows 11's definition travels as %s", win.Definition)
	}
	if !hasWarning(p, "Windows 11", "password") || !hasWarning(p, "Windows 11", "BitLocker", "recovery key") || !hasWarning(p, "HomeAssistant", "UEFI") {
		t.Errorf("the VMs' warnings are %+v", p.inv.Warnings)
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

// A Mac that wrote to the flash drive left files of its own beside the
// ones it copied, which are nobody's shares, pools or VMs.
func TestMacFilesSayNothing(t *testing.T) {
	want := planOf(t, fixtureFiles(t), Options{})
	f := fixtureFiles(t)
	for _, files := range []map[string][]byte{f.Config, f.Domains} {
		for _, name := range sortedKeys(files) {
			files[path.Join(path.Dir(name), "._"+path.Base(name))] = []byte("\x00\x05\x16\x07")
		}
	}
	if got := planOf(t, f, Options{}); !reflect.DeepEqual(got.inv, want.inv) {
		t.Errorf("a Mac's files changed the plan:\n%+v\nwithout them:\n%+v", got.inv, want.inv)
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
		// Only the apps' data keeps its owners: the Shares module gives a
		// share's files to root and the shares' group as it takes them,
		// and a VM's disk is the server's.
		kept := map[capabilities.ItemType]bool{}
		for _, tr := range ts {
			kind, _, _ := strings.Cut(tr.Item, ":")
			if im.KeepsOwners(tr) {
				kept[capabilities.ItemType(kind)] = true
			} else if kind == string(capabilities.ItemApp) {
				t.Errorf("%s: %s's data doesn't keep its owners", c.disks, tr.Item)
			}
		}
		if !kept[capabilities.ItemApp] || len(kept) != 1 {
			t.Errorf("%s: the copies that keep their owners are those of %v", c.disks, kept)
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

// Read from the flash drive, VMs come over only from their definitions
// copied there while the server ran, and the plan says what to do for a
// server that no longer starts, which the guide says too.
func TestVMsWithoutDefinitions(t *testing.T) {
	f := fixtureFiles(t)
	f.Domains = nil
	p := planOf(t, f, Options{})
	if !hasWarning(p, "copy /etc/libvirt/qemu there while it runs", "no longer starts", "make its VMs again in Virtual machines") {
		t.Errorf("warnings %+v", p.inv.Warnings)
	}
	if slices.ContainsFunc(p.inv.Items, func(it capabilities.ArchiveItem) bool { return it.Type == capabilities.ItemVM }) {
		t.Error("a VM came over without its definition")
	}
	guide, err := fs.ReadFile(site.Pages, path.Join("src/content/docs/migration", "unraid.md"))
	if err != nil || !strings.Contains(string(guide), "make its VMs again here") {
		t.Errorf("the guide doesn't say what to do for such a server's VMs: %v", err)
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
	if !hasWarning(p, "The VMs HomeAssistant and Windows 11 aren't among what comes over yet", "the first copy takes them in") || hasWarning(p, "stays behind: ") {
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

// The source's description holds for every way in: the disks move in only
// with the flash drive here, and are kept or copied, while over SSH the
// files are copied and the disks stay. The new-migration screen says it in
// the same words.
func TestDescription(t *testing.T) {
	s, ok := source.Lookup(Name)
	if !ok {
		t.Fatal("the source isn't registered")
	}
	for _, want := range []string{"flash drive here, the old disks move into this server", "keeps them as its pools", "copies their files onto its own pools",
		"over SSH, the files are copied across the network and the disks stay in the old server"} {
		if !strings.Contains(s.Description, want) {
			t.Errorf("the description doesn't say %q: %s", want, s.Description)
		}
	}
	raw, err := os.ReadFile("../../../ui/src/modules/migration/screens/messages/en.json")
	if err != nil {
		t.Fatal(err)
	}
	var catalog map[string]string
	if err := json.Unmarshal(raw, &catalog); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"migration.source.unraid.title": s.Title, "migration.source.unraid.description": s.Description} {
		if got := catalog[id]; got != want {
			t.Errorf("the screens' catalog says %q as %s, which the source says as %q", got, id, want)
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
	for in, want := range map[string]int{"8388608|KiB": 8192, "2|GiB": 2048, "1073741824|b": 1024, "x|KiB": 0, "5|parsec": 0, "-1|": 0,
		"1|TiB": 1 << 20, "2|T": 2 << 20, "1|TB": 953674, "1024|TiB": 1 << 30, "1025|TiB": 0,
		// Values that overflow once scaled: into a negative size, or a
		// small one that looks right.
		"8589934593|GiB": 0, "18014398509481985|GiB": 0, "9223372037|GB": 0, "9223372036854775807|KiB": 0} {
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
	b := &builder{c: c, array: arrayName, pools: map[string]bool{"array": true, "cache": true}, shares: map[string]Share{}, slots: map[string]bool{"disk1": true, "disk2": true, "disk3": true}}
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

func TestTemplatesTravelWithoutSecrets(t *testing.T) {
	raw := []byte(`<?xml version="1.0"?>
<Container version="2">
  <Name>Vault &amp; Co</Name>
  <Repository>vaultwarden/server:1.32.0</Repository>
  <Config Name="Token" Target="ADMIN_TOKEN" Default="default-secret" Mode="" Type="Variable" Mask="true">kept-secret</Config>
  <Config Name="Other" Target="OTHER" Default="" Mode="" Type="Variable" Mask="true"><![CDATA[cdata-secret]]></Config>
  <Config Name="Empty" Target="EMPTY" Default="x &lt; y" Type="Variable" Mask="true"/>
  <Config Name="Shown" Target="SHOWN" Default="d" Mode="" Type="Variable" Mask="false">visible</Config>
  <!-- a comment the template keeps -->
</Container>`)
	got, ok := carriedTemplate(raw)
	if !ok {
		t.Fatal("the template can't be carried")
	}
	for _, secret := range []string{"kept-secret", "default-secret", "cdata-secret"} {
		if strings.Contains(got, secret) {
			t.Errorf("the carried template holds %s: %s", secret, got)
		}
	}
	for _, kept := range []string{
		`<Name>Vault &amp; Co</Name>`,
		`<Config Name="Token" Target="ADMIN_TOKEN" Default="" Mode="" Type="Variable" Mask="true"></Config>`,
		`<Config Name="Other" Target="OTHER" Default="" Mode="" Type="Variable" Mask="true"></Config>`,
		`<Config Name="Empty" Target="EMPTY" Default="" Type="Variable" Mask="true"/>`,
		`<Config Name="Shown" Target="SHOWN" Default="d" Mode="" Type="Variable" Mask="false">visible</Config>`,
		"<!-- a comment the template keeps -->",
	} {
		if !strings.Contains(got, kept) {
			t.Errorf("the carried template lost %s: %s", kept, got)
		}
	}
	// What it carries reads as the template did, but for the secrets.
	tmpl, err := parseTemplate([]byte(got))
	if err != nil || tmpl.Name != "Vault & Co" || len(tmpl.Configs) != 4 || tmpl.Configs[3].Value != "visible" {
		t.Errorf("the carried template reads as %+v: %v", tmpl, err)
	}
	// A document rewritten without changes is as it was, byte for byte.
	same, err := rewriteXML(raw, func(xml.StartElement) ([]xml.Attr, bool, bool) { return nil, false, false })
	if err != nil || string(same) != string(raw) {
		t.Errorf("an unchanged rewrite gave %s: %v", same, err)
	}
	if _, ok := carriedTemplate([]byte(`<Container><Config Mask="true">secret</Config`)); ok {
		t.Error("a template that isn't XML was carried")
	}
}

// Two VMs whose names differ only by a space, and a user passwd names
// twice, come over as items of their own and once.
func TestKeysAreUnique(t *testing.T) {
	f := fixtureFiles(t)
	f.Domains["Windows-11.xml"] = []byte(strings.Replace(string(f.Domains["Windows11.xml"]), "<name>Windows 11</name>", "<name>Windows-11</name>", 1))
	f.Config["passwd"] = append(f.Config["passwd"], []byte("jo:x:1002:100:Jo again:/:/bin/false\n")...)
	c, err := Parse(f)
	if err != nil {
		t.Fatal(err)
	}
	p, err := buildPlan(c, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.inv.Validate(); err != nil {
		t.Fatal(err)
	}
	// The definitions are read in the order of their files' names.
	if itemOf(t, p, "vm:Windows-11").VM.Name != "Windows-11" || itemOf(t, p, "vm:Windows-11-2").VM.Name != "Windows 11" {
		t.Errorf("the VMs are %+v", p.inv.Items)
	}
	if p.places[dataKey("vm:Windows-11-2", "disk0")] == "" {
		t.Errorf("the second VM's disk has no place: %v", p.places)
	}
	users := 0
	for _, it := range p.inv.Items {
		if it.Type == capabilities.ItemShareUser && it.ShareUser.Username == "jo" {
			users++
		}
	}
	if users != 1 || !hasWarning(p, "jo", "twice") {
		t.Errorf("jo comes over %d times: %+v", users, p.inv.Warnings)
	}
}

// Two templates whose names make one app's here come over under names of
// their own.
func TestAppNamesHereAreUnique(t *testing.T) {
	f := fixtureFiles(t)
	f.ContainersKnown = false
	twin := strings.NewReplacer("<Name>Plex-Media-Server</Name>", "<Name>plex_media.server</Name>", "<Config Name=\"Web port\" Target=\"32400\" Default=\"32400\" Mode=\"tcp\" Description=\"\" Type=\"Port\" Display=\"always\" Required=\"true\" Mask=\"false\">32400</Config>", "").
		Replace(string(f.Config[templateDir+"/my-Plex-Media-Server.xml"]))
	f.Config[templateDir+"/my-plex_media.server.xml"] = []byte(twin)
	c, err := Parse(f)
	if err != nil {
		t.Fatal(err)
	}
	p, err := buildPlan(c, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.inv.Validate(); err != nil {
		t.Fatal(err)
	}
	first, second := itemOf(t, p, "app:plex-media-server"), itemOf(t, p, "app:plex-media-server-2")
	if first.App.Name != "Plex-Media-Server" || second.App.Name != "plex-media-server-2" || second.Title != "plex_media.server" {
		t.Errorf("the apps are %+v and %+v", first.App, second.App)
	}
	if !hasWarning(p, "Plex-Media-Server and plex_media.server would both be called plex-media-server here") {
		t.Errorf("warnings %+v", p.inv.Warnings)
	}
	// Read from the flash drive, which containers the server still has
	// isn't known, and the plan says so.
	if !hasWarning(p, "previous apps", "leave out") || !slices.ContainsFunc(p.inv.Items, func(it capabilities.ArchiveItem) bool { return it.Key == "app:jellyfin" }) {
		t.Errorf("the templates of removed containers: %+v", p.inv.Warnings)
	}
}

// Copied off, the old disks take no new parity, and the plan says nothing
// of the old one.
func TestCopyingBuildsNoParity(t *testing.T) {
	c, err := Parse(fixtureFiles(t))
	if err != nil {
		t.Fatal(err)
	}
	// The old parity disk can't be chosen to stay either, but copying
	// leaves the choice unused rather than refused.
	p, err := buildPlan(c, Options{Copy: true, Parity: []string{"VAJPAR01"}})
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(itemOf(t, p, "pool:array").Pool.Disks, func(d capabilities.PoolDisk) bool { return d.Role == "parity" }) {
		t.Error("the copied array takes a parity disk")
	}
	if hasWarning(p, "VAJPAR01") || hasWarning(p, "without parity") || !hasWarning(p, "new parity aren't used") {
		t.Errorf("warnings %+v", p.inv.Warnings)
	}
	if hasWarning(p, "Time Machine") || hasWarning(p, "become this server's pools read-only") {
		t.Errorf("copying warns of what keeping the disks does: %+v", p.inv.Warnings)
	}
}

// A share that prefers a pool may have files on the array too; listed
// where they are, the VMs' disks are read from the disk that has them.
func TestSharesOnTwoPlaces(t *testing.T) {
	f := fixtureFiles(t)
	size := f.Sizes["/mnt/user/domains/Windows11/vdisk1.img"]
	f.Sizes["/mnt/disk1/domains/Windows11/vdisk1.img"] = size
	c, err := Parse(f)
	if err != nil {
		t.Fatal(err)
	}
	p, err := buildPlan(c, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got := p.places[dataKey("vm:Windows-11", "disk0")]; got != "disk1/domains/Windows11/vdisk1.img" {
		t.Errorf("Windows 11's disk is read from %s", got)
	}
	// Shares with the same places are named together, first of all, since
	// the mover has to run before the disks move.
	if !strings.Contains(p.inv.Warnings[0].Message, "The shares appdata, domains and system are kept on the pool cache, and files that didn't fit there are on the array: run the mover") {
		t.Errorf("warnings %+v", p.inv.Warnings)
	}
	// Without pools for shares, every share's files are on the array, and
	// without NFS no share is exported over it.
	f.Config["share.cfg"] = []byte("shareCacheEnabled=\"no\"\nshareNFSEnabled=\"no\"\nshareDisk=\"e\"\n")
	if c, err = Parse(f); err != nil {
		t.Fatal(err)
	}
	if p, err = buildPlan(c, Options{}); err != nil {
		t.Fatal(err)
	}
	if got := p.places[dataKey("share:appdata", "files")]; got != "array/appdata" {
		t.Errorf("appdata is read from %s", got)
	}
	if slices.Contains(itemOf(t, p, "share:media").Share.Protocols, "nfs") || hasWarning(p, "NFS") || hasWarning(p, "mover") || !hasWarning(p, "each of its disks") {
		t.Errorf("warnings %+v", p.inv.Warnings)
	}
}

// A share.cfg that doesn't say whether NFS is on is a server's that never
// turned it on, which Unraid leaves off: no share is exported over it.
func TestNFSOffUnlessShareCfgTurnsItOn(t *testing.T) {
	f := fixtureFiles(t)
	f.Config["share.cfg"] = []byte(strings.ReplaceAll(string(f.Config["share.cfg"]), "shareNFSEnabled=\"yes\"\n", ""))
	if strings.Contains(string(f.Config["share.cfg"]), "NFS") {
		t.Fatalf("share.cfg still says %s", f.Config["share.cfg"])
	}
	p := planOf(t, f, Options{})
	if media := itemOf(t, p, "share:media").Share; slices.Contains(media.Protocols, "nfs") || hasWarning(p, "NFS") {
		t.Errorf("media is reached over %q, and the warnings are %+v", media.Protocols, p.inv.Warnings)
	}
}

// A data disk a hand-written disks.ini gives no file system has the one
// disk.cfg sets for its slot.
func TestDiskFileSystemsFromDiskCfg(t *testing.T) {
	f := fixtureFiles(t)
	f.Disks = []byte(strings.ReplaceAll(string(f.Disks), "fsType=\"xfs\"\n", ""))
	f.Config["disk.cfg"] = []byte("diskFsType.1=\"luks:xfs\"\n")
	c, err := Parse(f)
	if err != nil {
		t.Fatal(err)
	}
	fs := map[string]string{}
	for _, d := range c.Array {
		fs[d.Slot] = d.FileSystem
		if d.Slot == "disk1" && !d.Encrypted {
			t.Error("disk1 isn't encrypted")
		}
	}
	if fs["disk1"] != "xfs" || fs["disk2"] != "btrfs" || fs["disk3"] != "" {
		t.Errorf("the file systems are %v", fs)
	}
}

// A server that no longer starts has its assignments written by hand, as
// the guide shows: slots, types, IDs ending in serial numbers and sizes,
// with file systems from the flash drive where they are left out.
func TestHandWrittenAssignments(t *testing.T) {
	f := fixtureFiles(t)
	f.Disks = []byte(`["parity"]
name="parity"
type="Parity"
id="WDC_WD80EFAX-68KNBN0_VAJPAR01"
size="7814026532"
["disk1"]
name="disk1"
type="Data"
id="WDC_WD80EFAX-68KNBN0_VAJDAT01"
size="7814026532"
fsType="xfs"
["disk2"]
name="disk2"
type="Data"
id="ST4000VN008-2DR166_ZGY0DAT2"
size="3907018532"
["cache"]
name="cache"
type="Cache"
id="Samsung_SSD_970_EVO_Plus_1TB_S4EWNX0CACHE1"
size="976762552"
["cache2"]
name="cache2"
type="Cache"
id="Samsung_SSD_970_EVO_Plus_1TB_S4EWNX0CACHE2"
size="976762552"
`)
	f.Config["disk.cfg"] = []byte("diskFsType.2=\"btrfs\"\n")
	c, err := Parse(f)
	if err != nil {
		t.Fatal(err)
	}
	var array []string
	for _, d := range c.Array {
		array = append(array, fmt.Sprintf("%s %s %s %s %d", d.Slot, d.Kind, d.Serial, d.FileSystem, d.SizeBytes))
	}
	if want := []string{"parity parity VAJPAR01  8001563168768", "disk1 data VAJDAT01 xfs 8001563168768", "disk2 data ZGY0DAT2 btrfs 4000786976768"}; !slices.Equal(array, want) {
		t.Errorf("the array is %q, want %q", array, want)
	}
	if len(c.Pools) != 1 || c.Pools[0].Name != "cache" || c.Pools[0].FileSystem != "btrfs" || len(c.Pools[0].Devices) != 2 {
		t.Errorf("the pools are %+v", c.Pools)
	}
	if _, err := buildPlan(c, Options{Parity: []string{"NEWPAR01"}}); err != nil {
		t.Errorf("the plan: %v", err)
	}
	// So is whether they are encrypted: a pool's disks are as its file in
	// config/pools says, as the array's are as disk.cfg says.
	f.Config["pools/cache.cfg"] = []byte("diskFsType=\"luks:btrfs\"\n")
	f.Config["disk.cfg"] = []byte("diskFsType.2=\"luks:btrfs\"\n")
	p := planOf(t, f, Options{Parity: []string{"NEWPAR01"}})
	if cache := itemOf(t, p, "pool:cache").Pool; cache.Type != "btrfs" || !cache.Encrypted || !p.encrypted["pool:cache"] || !hasWarning(p, "The pool cache is encrypted") {
		t.Errorf("the encrypted pool is %+v", cache)
	}
	if array := itemOf(t, p, "pool:array").Pool; array.Encrypted || array.Disks[0].Encrypted || !array.Disks[1].Encrypted {
		t.Errorf("the array with an encrypted disk is %+v", array)
	}
}

func TestExtraParams(t *testing.T) {
	got := parseExtraParams(`--cap-add=SYS_ADMIN --device /dev/ttyUSB0:/dev/ttyUSB0 --log-opt max-size=10m --runtime=nvidia --mac-address 02:42:ac:11:00:02 -e 'A=b c' --init --read-only --restart unless-stopped stray`)
	if !got.ok || !got.nvidia || got.privileged || !slices.Equal(got.caps, []string{"SYS_ADMIN"}) || !slices.Equal(got.devices, []string{"/dev/ttyUSB0"}) {
		t.Errorf("the parameters read as %+v", got)
	}
	if want := []string{"--log-opt max-size=10m", "--mac-address 02:42:ac:11:00:02", "--init", "--read-only", "stray"}; !slices.Equal(got.leftOut, want) {
		t.Errorf("left out %q, want %q", got.leftOut, want)
	}
	if got := parseExtraParams(`--privileged --gpus all`); !got.privileged || !got.nvidia || len(got.leftOut) != 0 {
		t.Errorf("the parameters read as %+v", got)
	}
	if got := parseExtraParams(`-e "open`); got.ok {
		t.Error("a quote left open was read")
	}
	words, err := capabilities.ShellWords(`a "b c" 'd "e"' f\ g "h\"i"`)
	if want := []string{"a", "b c", `d "e"`, "f g", `h"i`}; err != nil || !slices.Equal(words, want) {
		t.Errorf("words %q (%v), want %q", words, err, want)
	}
}

// Copied, a share leaves out what its apps and VMs bring on their own;
// taken in place, nothing is copied at all.
func TestCopiesLeaveOutWhatComesOverTwice(t *testing.T) {
	f := fixtureFiles(t)
	for _, c := range []struct {
		reach source.Reach
		disks string
		want  map[string][]string
	}{
		{source.ReachMounted, "copy", map[string][]string{
			"share:appdata": {"/pihole/etc", "/plex"},
			"share:domains": {"/Windows11/vdisk1.img", "/haos/haos_ova.qcow2"},
		}},
		{source.ReachSSH, "", map[string][]string{
			"share:appdata": {"/pihole/etc", "/plex"},
			"share:domains": {"/Windows11/vdisk1.img", "/haos/haos_ova.qcow2"},
		}},
		{source.ReachMounted, "keep", map[string][]string{}},
	} {
		settings := source.Settings{Reach: c.reach, Options: map[string]string{OptionDisks: c.disks}}
		if c.reach == source.ReachSSH {
			settings.SSH = &source.SSHSettings{Host: "192.0.2.20", User: "root", HostKey: "SHA256:" + strings.Repeat("A", 43)}
		}
		im := &Importer{env: source.Env{Reach: c.reach, Settings: settings}, files: fixedReader{f}}
		inv, err := im.Scan(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		ts, err := im.Transfers(context.Background(), inv.Items)
		if err != nil {
			t.Fatal(err)
		}
		if err := hooks.ValidateTransfers(ts); err != nil {
			t.Fatal(err)
		}
		for _, tr := range ts {
			want := c.want[tr.Item]
			slices.Sort(want)
			if !slices.Equal(tr.Exclude, want) {
				t.Errorf("%s %s: %s leaves out %q, want %q", c.reach, c.disks, tr.Item, tr.Exclude, want)
			}
		}
		// An app left out of the migration leaves its data in the share.
		var some []capabilities.ArchiveItem
		for _, it := range inv.Items {
			if it.Key != "app:plex-media-server" {
				some = append(some, it)
			}
		}
		if ts, err = im.Transfers(context.Background(), some); err != nil {
			t.Fatal(err)
		}
		for _, tr := range ts {
			if tr.Item == "share:appdata" && slices.Contains(tr.Exclude, "/plex") {
				t.Errorf("%s %s: the share leaves out the data of an app that doesn't come over", c.reach, c.disks)
			}
		}
	}
	owned := map[string][]ownedData{"appdata": {
		{"cache/appdata/we*ird[1]?", 5}, {"disk1/appdata/elsewhere", 7}, {"cache/appdata", 9},
		{"cache/appdata/plex", 10}, {"cache/appdata/plex/cache", 3}, {"cache/appdata/plex", 10},
	}}
	// What is left out inside something else left out counts once.
	within := map[string]string{"disk1": "array", "disk2": "array"}
	if got, size := excludes("cache/appdata", owned, false, within); !slices.Equal(got, []string{"/plex", "/plex/cache", `/we\*ird\[1]\?`}) || size != 15 {
		t.Errorf("excludes %q, %d bytes", got, size)
	}
	if got, size := excludes("user/appdata", owned, true, within); !slices.Equal(got, []string{"/elsewhere", "/plex", "/plex/cache", `/we\*ird\[1]\?`}) || size != 22 {
		t.Errorf("excludes over the network %q, %d bytes", got, size)
	}
	// Copied from the array, a share has the files of its disks in it.
	if got, size := excludes("array/appdata", owned, false, within); !slices.Equal(got, []string{"/elsewhere"}) || size != 7 {
		t.Errorf("excludes from the array %q, %d bytes", got, size)
	}
}
