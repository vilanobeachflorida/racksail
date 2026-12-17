package unraid

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/vilanobeachflorida/racksail/docs/site"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

// sshSettings reach the synthetic server over SSH.
func sshSettings(options map[string]string) source.Settings {
	return source.Settings{Reach: source.ReachSSH, SSH: &source.SSHSettings{Host: "192.0.2.20", User: "root", HostKey: "SHA256:" + strings.Repeat("A", 43)}, Options: options}
}

func planOf(t *testing.T, f Files, opts Options) *plan {
	t.Helper()
	c, err := Parse(f)
	if err != nil {
		t.Fatal(err)
	}
	p, err := buildPlan(c, opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.inv.Validate(); err != nil {
		t.Fatalf("the inventory isn't valid: %v", err)
	}
	return p
}

func hasItem(p *plan, key string) bool {
	return slices.ContainsFunc(p.inv.Items, func(it capabilities.ArchiveItem) bool { return it.Key == key })
}

// Unraid lets a share's name have spaces, which an item's key can't: the
// share keeps its name, takes a key of its own after those the names of
// other shares make, and the apps that mount it and its warnings name
// that key.
func TestSharesWithSpacesInTheirNames(t *testing.T) {
	f := fixtureFiles(t)
	f.Config["shares/TV Shows.cfg"] = []byte("shareUseCache=\"no\"\nshareExport=\"e\"\nshareSecurity=\"private\"\nshareWriteList=\"jo\"\nshareExportNFS=\"e\"\n")
	f.Config["shares/TV-Shows.cfg"] = []byte("shareUseCache=\"no\"\nshareExport=\"e\"\nshareSecurity=\"public\"\n")
	f.Config[templateDir+"/my-Sonarr.xml"] = []byte(`<Container version="2"><Name>Sonarr</Name><Repository>lscr.io/linuxserver/sonarr</Repository>` +
		`<Config Name="TV" Target="/tv" Mode="rw" Type="Path">/mnt/user/TV Shows</Config>` +
		`<Config Name="Config" Target="/config" Mode="rw" Type="Path">/mnt/user/appdata/sonarr</Config></Container>`)
	f.Containers = append(f.Containers, "Sonarr")
	for _, opts := range []Options{{}, {Copy: true}, {Network: true}} {
		p := planOf(t, f, opts)
		spaced := itemOf(t, p, "share:TV-Shows-2")
		if spaced.Title != "TV Shows" || spaced.Share.Name != "TV Shows" || itemOf(t, p, "share:TV-Shows").Share.Name != "TV-Shows" {
			t.Errorf("%+v: the shares are %+v and %+v", opts, spaced, itemOf(t, p, "share:TV-Shows"))
		}
		if got := p.paths[dataKey("share:TV-Shows-2", "files")]; got != "/mnt/user/TV Shows" {
			t.Errorf("%+v: TV Shows is read from %q", opts, got)
		}
		sonarr := itemOf(t, p, "app:sonarr")
		if !slices.ContainsFunc(sonarr.App.Volumes, func(v capabilities.AppVolume) bool { return v.Share == "share:TV-Shows-2" && v.Path == "/tv" }) {
			t.Errorf("%+v: Sonarr mounts %+v", opts, sonarr.App.Volumes)
		}
		if !slices.ContainsFunc(p.inv.Warnings, func(w hooks.ImportWarning) bool {
			return w.Item == "share:TV-Shows-2" && strings.Contains(w.Message, "TV Shows") && strings.Contains(w.Message, "NFS")
		}) {
			t.Errorf("%+v: no warning of TV Shows' NFS export: %+v", opts, p.inv.Warnings)
		}
	}
	im := &Importer{env: source.Env{Settings: source.Settings{Options: map[string]string{OptionDisks: "copy"}}}, files: fixedReader{f}}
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
	if !slices.ContainsFunc(ts, func(tr hooks.ImportTransfer) bool {
		return tr.Item == "share:TV-Shows-2" && tr.Path == "array/TV Shows"
	}) {
		t.Errorf("TV Shows isn't copied from its folder: %+v", ts)
	}
}

// A VM's name may be longer, in bytes, than an item's key: the key is cut
// short, with a hash of the whole name, so two names that start alike
// still differ, and the plan stays one the migration takes.
func TestLongVMNames(t *testing.T) {
	f := fixtureFiles(t)
	long := strings.Repeat("虚", 90)
	for _, end := range []string{"A", "B"} {
		f.Domains["long-"+end+".xml"] = []byte(strings.Replace(string(f.Domains["Windows11.xml"]), "<name>Windows 11</name>", "<name>"+long+end+"</name>", 1))
	}
	p := planOf(t, f, Options{})
	keys := map[string]string{}
	for _, it := range p.inv.Items {
		if it.Type == capabilities.ItemVM && strings.HasPrefix(it.VM.Name, long) {
			keys[it.VM.Name] = it.Key
			if len(it.Key) > maxKey || !utf8.ValidString(it.Key) || !strings.HasPrefix(it.Key, "vm:虚") {
				t.Errorf("%s has the key %q", it.VM.Name, it.Key)
			}
			if p.places[dataKey(it.Key, "disk0")] == "" {
				t.Errorf("%s's disk has no place", it.Key)
			}
		}
	}
	if len(keys) != 2 || keys[long+"A"] == keys[long+"B"] {
		t.Errorf("the VMs are %v", keys)
	}
	if got := numbered(keys[long+"A"], 12); len(got) > maxKey || !strings.HasSuffix(got, "-12") || !utf8.ValidString(got) {
		t.Errorf("a numbered key is %q", got)
	}
}

// Read over SSH, what the copies bring is measured on the server: each
// share but for the apps' data and VMs' disks in it, which come over on
// their own and are measured themselves, and what can't be measured is
// listed, since the copies can't check this server has room for it.
func TestSizesOverSSH(t *testing.T) {
	f := fixtureFiles(t)
	for p, n := range map[string]int64{
		"/mnt/user/appdata": 10000, "/mnt/user/appdata/plex": 3000, "/mnt/cache/appdata/pihole/etc": 2000,
		"/mnt/user/media": 50000, "/mnt/user/domains": 90000, "/mnt/user/system": 7000,
	} {
		f.Sizes[p] = n
	}
	settings := sshSettings(nil)
	im := &Importer{env: source.Env{Reach: source.ReachSSH, Settings: settings}, files: fixedReader{f}}
	inv, err := im.Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	sizes := map[string]int64{}
	for _, it := range inv.Items {
		for _, d := range it.Data {
			sizes[dataKey(it.Key, d.Name)] = d.SizeBytes
		}
	}
	win, haos := f.Sizes["/mnt/user/domains/Windows11/vdisk1.img"], f.Sizes["/mnt/cache/domains/haos/haos_ova.qcow2"]
	for k, want := range map[string]int64{
		dataKey("share:appdata", "files"): 5000, dataKey("app:plex-media-server", "config"): 3000,
		dataKey("share:media", "files"): 50000, dataKey("share:domains", "files"): 90000 - win - haos,
		dataKey("vm:Windows-11", "disk0"): win,
	} {
		if sizes[k] != want {
			t.Errorf("%s has %d bytes, want %d", k, sizes[k], want)
		}
	}
	if !slices.ContainsFunc(inv.Warnings, func(w hooks.ImportWarning) bool {
		return strings.Contains(w.Message, "sizes of the share backups couldn't be measured") && !strings.Contains(w.Message, "media")
	}) {
		t.Errorf("no warning names what wasn't measured: %+v", inv.Warnings)
	}
	// A share's copy brings the data of an app left out of the migration,
	// which its item leaves to the app.
	ts, err := im.Transfers(context.Background(), inv.Items)
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(ts, func(tr hooks.ImportTransfer) bool { return tr.Item == "share:appdata" }); i < 0 || ts[i].SizeBytes != 5000 {
		t.Errorf("the appdata share's copy is %+v", ts)
	}
	some := slices.DeleteFunc(slices.Clone(inv.Items), func(it capabilities.ArchiveItem) bool { return it.Key == "app:plex-media-server" })
	if ts, err = im.Transfers(context.Background(), some); err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(ts, func(tr hooks.ImportTransfer) bool { return tr.Item == "share:appdata" }); i < 0 || ts[i].SizeBytes != 8000 || slices.Contains(ts[i].Exclude, "/plex") {
		t.Errorf("without Plex, the appdata share's copy is %+v", ts)
	}
}

// What a scan over SSH measures: the shares where the server serves them,
// the folders of the apps it still has below the apps' folder, and the
// VMs' disk images.
func TestSizedPaths(t *testing.T) {
	f := fixtureFiles(t)
	f.Config[templateDir+"/my-backup.xml"] = []byte(`<Container><Name>backup</Name><Repository>duplicati/duplicati</Repository>` +
		`<Config Type="Path" Target="/source">/mnt/user/appdata</Config><Config Type="Path" Target="/backups">/mnt/user/backups/duplicati</Config></Container>`)
	f.Containers = append(f.Containers, "backup")
	shares, others := sizedPaths(f)
	if want := []string{"/mnt/user/appdata", "/mnt/user/backups", "/mnt/user/domains", "/mnt/user/media", "/mnt/user/system"}; !slices.Equal(shares, want) {
		t.Errorf("the scan measures the shares %q, want %q", shares, want)
	}
	if want := []string{"/mnt/cache/appdata/pihole/etc", "/mnt/cache/domains/haos/haos_ova.qcow2", "/mnt/user/appdata/plex", "/mnt/user/domains/Windows11/vdisk1.img"}; !slices.Equal(others, want) {
		t.Errorf("the scan measures %q beside the shares, want %q", others, want)
	}
}

// du counts what it saw once, so paths inside one another are measured
// apart; each is measured once.
func TestDuBatches(t *testing.T) {
	paths := []string{"/mnt/user/appdata/plex", "/mnt/user/appdata", "/mnt/user/media", "/mnt/cache/appdata/pihole/etc", "/mnt/user/appdata/plex", "/mnt/user/media2", "/mnt/user/appdata/plex/db"}
	batches := duBatches(paths, 2)
	var all []string
	for _, b := range batches {
		if len(b) == 0 || len(b) > 2 {
			t.Errorf("a batch of %d", len(b))
		}
		for _, p := range b {
			for _, q := range b {
				if strings.HasPrefix(p, q+"/") {
					t.Errorf("%s and %s are measured together", q, p)
				}
			}
		}
		all = append(all, b...)
	}
	slices.Sort(all)
	if want := []string{"/mnt/cache/appdata/pihole/etc", "/mnt/user/appdata", "/mnt/user/appdata/plex", "/mnt/user/appdata/plex/db", "/mnt/user/media", "/mnt/user/media2"}; !slices.Equal(all, want) {
		t.Errorf("measured %q, want %q", all, want)
	}
}

// A share du can't finish in the time a command has, as one of millions
// of files, leaves only itself unsized: once every batch is measured, the
// others of its batch are measured each on its own, while the scan has
// the time, so the copies can still check the room they need. Without
// that time, the batch stays unsized rather than the scan running out of
// it.
func TestMeasureLeavesUnsizedOnlyWhatDuCantFinish(t *testing.T) {
	var paths []string
	for i := range 2*duBatch + 3 {
		paths = append(paths, fmt.Sprintf("/mnt/user/share%02d", i))
	}
	slow := map[string]bool{"/mnt/user/share03": true, "/mnt/user/share07": true, "/mnt/user/share41": true}
	var calls [][]string
	du := func(_ context.Context, batch []string) (map[string]int64, error) {
		calls = append(calls, batch)
		out := map[string]int64{}
		for _, p := range batch {
			if slow[p] {
				return nil, context.DeadlineExceeded
			}
			out[p] = int64(len(p))
		}
		return out, nil
	}
	sizes, err := measurePaths(context.Background(), [][]string{paths}, du)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range paths {
		if _, ok := sizes[p]; ok == slow[p] {
			t.Errorf("%s sized %v", p, ok)
		}
	}
	if len(calls) != 3+duBatch+3 {
		t.Errorf("du ran %d times", len(calls))
	}
	for i, c := range calls {
		if (i < 3) != (len(c) > 1) {
			t.Errorf("du %d measured %d paths: every batch is measured before a path again", i, len(c))
		}
	}

	calls = nil
	ctx, cancel := context.WithTimeout(context.Background(), duRetryRoom+remote.RunTimeout-time.Minute)
	defer cancel()
	if sizes, err = measurePaths(ctx, [][]string{paths}, du); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 3 || len(sizes) != duBatch {
		t.Errorf("short of time, du ran %d times and sized %d", len(calls), len(sizes))
	}
}

// clockContext has its deadline on the clock tests set rather than the
// wall's.
type clockContext struct {
	context.Context
	deadline time.Time
}

func (c clockContext) Deadline() (time.Time, bool) { return c.deadline, true }

func (c clockContext) Err() error {
	if now().Before(c.deadline) {
		return nil
	}
	return context.DeadlineExceeded
}

// Measuring paths again never takes the time the batches still to come
// need: with every batch of a large server holding a share du can't
// finish, each batch takes as long as a command may, and the scan still
// measures them all and keeps the time it needs after them, measuring
// again only what fits in the rest.
func TestMeasureKeepsTheTimeOfTheBatchesToCome(t *testing.T) {
	start := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	clock := start
	defer func(old func() time.Time) { now = old }(now)
	now = func() time.Time { return clock }

	var paths []string
	slow := map[string]bool{}
	for i := range 8 * duBatch {
		paths = append(paths, fmt.Sprintf("/mnt/user/share%03d", i))
		if i%duBatch == 3 {
			slow[paths[i]] = true
		}
	}
	batches, again := 0, 0
	du := func(ctx context.Context, batch []string) (map[string]int64, error) {
		if len(batch) > 1 {
			batches++
		} else {
			again++
		}
		took := time.Minute
		if slices.ContainsFunc(batch, func(p string) bool { return slow[p] }) {
			took = remote.RunTimeout
		}
		clock = clock.Add(took)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if took == remote.RunTimeout {
			return nil, context.DeadlineExceeded
		}
		out := map[string]int64{}
		for _, p := range batch {
			out[p] = 1
		}
		return out, nil
	}
	ctx := clockContext{Context: context.Background(), deadline: start.Add(2 * time.Hour)}
	sizes, err := measurePaths(ctx, [][]string{paths}, du)
	if err != nil {
		t.Fatalf("the scan ran out of time measuring: %v", err)
	}
	if batches != 8 {
		t.Errorf("du measured %d batches of 8", batches)
	}
	if left := ctx.deadline.Sub(clock); left < duRetryRoom {
		t.Errorf("measuring left the scan %s", left)
	}
	// The batches took 80 minutes of the 120, which leaves one path the
	// time to be measured again.
	if again != 1 || len(sizes) != 1 {
		t.Errorf("du measured %d paths again and sized %d", again, len(sizes))
	}

	// With the time, the paths of every batch are measured again, but for
	// those du can't finish alone.
	clock, batches, again = start, 0, 0
	ctx.deadline = start.Add(6 * time.Hour)
	if sizes, err = measurePaths(ctx, [][]string{paths}, du); err != nil {
		t.Fatal(err)
	}
	if again != len(paths) || len(sizes) != len(paths)-len(slow) {
		t.Errorf("with six hours, du measured %d paths again and sized %d", again, len(sizes))
	}

	// The apps' folders and the VMs' disk images are measured before the
	// shares, each in batches of their own, but none of them again before
	// every share's batch had its du: here measuring them again would have
	// left the shares' batches less time than they take.
	var others, shares []string
	for i := range 2 * duBatch {
		others = append(others, fmt.Sprintf("/mnt/cache/appdata/app%03d", i))
		if i%duBatch == 3 {
			slow[others[i]] = true
		}
	}
	shares = paths[:5*duBatch]
	var order []string
	clock, batches, again = start, 0, 0
	ctx.deadline = start.Add(2 * time.Hour)
	traced := func(ctx context.Context, batch []string) (map[string]int64, error) {
		kind := "share"
		if strings.HasPrefix(batch[0], "/mnt/cache/") {
			kind = "app"
		}
		if len(batch) == 1 {
			kind += " again"
		}
		order = append(order, kind)
		return du(ctx, batch)
	}
	if sizes, err = measurePaths(ctx, [][]string{others, shares}, traced); err != nil {
		t.Fatalf("the scan ran out of time measuring the shares: %v", err)
	}
	if want := []string{"app", "app", "share", "share", "share", "share", "share"}; len(order) < len(want) || !slices.Equal(order[:len(want)], want) {
		t.Errorf("du measured %q", order)
	}
	if left := ctx.deadline.Sub(clock); left < duRetryRoom {
		t.Errorf("measuring left the scan %s", left)
	}
	// The time left measures the first apps' paths again, up to the slow
	// one, and no share's.
	sized := slices.Sorted(maps.Keys(sizes))
	if again != 4 || order[len(order)-1] != "app again" || !slices.Equal(sized, others[:3]) {
		t.Errorf("du measured %q and sized %q", order, sized)
	}
}

// An app on the LAN may have an IPv6 address beside its IPv4 one, which
// its template's MyIP names after a space or a comma: the plan names both.
func TestAppsWithAddressesOfBothFamilies(t *testing.T) {
	f := fixtureFiles(t)
	pihole := templateDir + "/my-pihole.xml"
	f.Config[pihole] = []byte(strings.Replace(string(f.Config[pihole]), "<MyIP>192.0.2.53</MyIP>", "<MyIP>192.0.2.53,2001:db8::53</MyIP>", 1))
	p := planOf(t, f, Options{Copy: true})
	if !hasWarning(p, "pihole has its own addresses 192.0.2.53 and 2001:db8::53 on the old server's network br0", "joins it at those addresses") {
		t.Errorf("warnings %+v", p.inv.Warnings)
	}
}

// A template's WebUI may name the port its address is reached at as a
// number, or no port for the scheme's own, as Pi-hole's does on br0: the
// app's item has the port inside the container.
func TestWebPortsGivenAsNumbers(t *testing.T) {
	f := fixtureFiles(t)
	plex := templateDir + "/my-Plex-Media-Server.xml"
	f.Config[plex] = []byte(strings.NewReplacer(
		"<WebUI>http://[IP]:[PORT:32400]/web</WebUI>", "<WebUI>http://[IP]:32401/web</WebUI>",
		`Required="true" Mask="false">32400</Config>`, `Required="true" Mask="false">32401</Config>`,
	).Replace(string(f.Config[plex])))
	p := planOf(t, f, Options{})
	if got := itemOf(t, p, "app:plex-media-server").App; got.WebPort != 32400 || got.Ports[0].Host != 32401 {
		t.Errorf("Plex is %+v", got)
	}
	if got := itemOf(t, p, "app:pihole").App.WebPort; got != 80 {
		t.Errorf("Pi-hole's interface is on %d", got)
	}
}

// Unraid joins an app to a tailnet with a hook of its own, and to the
// networks its template's ExtraNetworks names besides its own, split at
// commas and spaces; an app here has neither, and the plan says so.
func TestAppsOnATailnetOrFurtherNetworks(t *testing.T) {
	f := fixtureFiles(t)
	plex := templateDir + "/my-Plex-Media-Server.xml"
	f.Config[plex] = []byte(strings.Replace(string(f.Config[plex]), "<Network>bridge</Network>",
		"<Network>bridge</Network><TailscaleEnabled>true</TailscaleEnabled><TailscaleHostname>plex-at-home</TailscaleHostname>"+
			"<ExtraNetworks>proxynet, Bridge,db proxynet</ExtraNetworks>", 1))
	p := planOf(t, f, Options{})
	if !hasWarning(p, "Plex-Media-Server joined your tailnet as plex-at-home through Unraid's Tailscale integration", "run it in a stack beside a Tailscale container") {
		t.Errorf("the plan doesn't say Plex leaves its tailnet: %+v", p.inv.Warnings)
	}
	if !hasWarning(p, "Plex-Media-Server also joined the networks proxynet and db on the old server", "shared them with") {
		t.Errorf("the plan doesn't name Plex's further networks: %+v", p.inv.Warnings)
	}
	if hasWarning(p, "pihole joined your tailnet") || hasWarning(p, "pihole also joined") {
		t.Errorf("the plan says pihole had what it didn't: %+v", p.inv.Warnings)
	}
}

// An app whose traffic went through one of Unraid's WireGuard tunnels
// comes over stopped and reached by no port, rather than on a bridge of
// the tunnel's name, from which its traffic would leave unseen through
// this server's own connection.
func TestAppsOnATunnel(t *testing.T) {
	f := fixtureFiles(t)
	f.Config[templateDir+"/my-qbittorrent.xml"] = []byte(`<Container version="2"><Name>qbittorrent</Name><Repository>lscr.io/linuxserver/qbittorrent</Repository>` +
		`<Network>wg2</Network><Config Name="Web" Target="8080" Mode="tcp" Type="Port">8080</Config></Container>`)
	f.Containers = append(f.Containers, "qbittorrent")
	p := planOf(t, f, Options{})
	app := itemOf(t, p, "app:qbittorrent").App
	if app.Network != "bridge" || len(app.Ports) != 0 {
		t.Errorf("the app's network is %q, with the ports %+v", app.Network, app.Ports)
	}
	if !hasWarning(p, "qbittorrent", "WireGuard tunnel wg2", "stopped") || hasWarning(p, "network wg2: a bridge network") {
		t.Errorf("warnings %+v", p.inv.Warnings)
	}
}

// Version 1 templates keep their paths in Data and their ports in
// Networking: their appdata comes over as the app's data all the same.
func TestTemplatesOfVersionOne(t *testing.T) {
	f := fixtureFiles(t)
	f.Config[templateDir+"/my-CouchPotato.xml"] = []byte(`<?xml version="1.0"?>
<Container>
  <Name>CouchPotato</Name>
  <Repository>linuxserver/couchpotato</Repository>
  <Networking><Mode>bridge</Mode><Publish><Port><HostPort>5050</HostPort><ContainerPort>5050</ContainerPort><Protocol>tcp</Protocol></Port></Publish></Networking>
  <Data>
    <Volume><HostDir>/mnt/user/appdata/couchpotato</HostDir><ContainerDir>/config</ContainerDir><Mode>rw</Mode></Volume>
    <Volume><HostDir>/mnt/user/media</HostDir><ContainerDir>/movies</ContainerDir><Mode>rw</Mode></Volume>
  </Data>
  <Environment><Variable><Name>PUID</Name><Value>99</Value></Variable></Environment>
</Container>`)
	f.Containers = append(f.Containers, "CouchPotato")
	p := planOf(t, f, Options{Copy: true})
	it := itemOf(t, p, "app:couchpotato")
	if len(it.Data) != 1 || it.Data[0].Name != "config" || p.places[dataKey(it.Key, "config")] != "cache/appdata/couchpotato" {
		t.Errorf("CouchPotato's data is %+v, at %q", it.Data, p.places[dataKey(it.Key, "config")])
	}
	if !slices.Contains(it.App.Volumes, capabilities.AppVolume{Data: "config", Path: "/config"}) ||
		!slices.Contains(it.App.Volumes, capabilities.AppVolume{Share: "share:media", Path: "/movies"}) {
		t.Errorf("CouchPotato mounts %+v", it.App.Volumes)
	}
	if len(it.App.Ports) != 1 || it.App.Ports[0] != (capabilities.AppPort{Host: 5050, Container: 5050, Protocol: "tcp"}) {
		t.Errorf("CouchPotato's ports are %+v", it.App.Ports)
	}
	im := &Importer{env: source.Env{Settings: source.Settings{Options: map[string]string{OptionDisks: "copy"}}}, files: fixedReader{f}}
	inv, err := im.Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ts, err := im.Transfers(context.Background(), inv.Items)
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(ts, func(tr hooks.ImportTransfer) bool { return tr.Item == "share:appdata" }); i < 0 || !slices.Contains(ts[i].Exclude, "/couchpotato") {
		t.Errorf("the appdata share's copy brings CouchPotato's data again: %+v", ts)
	}
}

// A template that keeps settings both as Config elements and the older
// way reads each once, and one that holds thousands of the older ones is
// read in memory that grows with it rather than with its square.
func TestLegacySettingsReadOnce(t *testing.T) {
	tmpl, err := parseTemplate([]byte(`<Container><Name>a</Name><Repository>a/a</Repository>` +
		`<Config Type="Port" Target="8080" Mode="tcp">80</Config><Config Type="Path" Target="/config/">/mnt/user/appdata/a</Config><Config Type="Variable" Target="PUID">99</Config>` +
		`<Networking><Publish><Port><HostPort>81</HostPort><ContainerPort>8080</ContainerPort><Protocol>tcp</Protocol></Port>` +
		`<Port><HostPort>82</HostPort><ContainerPort>8080</ContainerPort><Protocol>udp</Protocol></Port>` +
		`<Port><HostPort>83</HostPort><ContainerPort> 8080 </ContainerPort><Protocol>UDP</Protocol></Port></Publish></Networking>` +
		`<Data><Volume><HostDir>/mnt/user/x</HostDir><ContainerDir>/config</ContainerDir></Volume><Volume><HostDir>/mnt/user/media</HostDir><ContainerDir>/media</ContainerDir></Volume></Data>` +
		`<Environment><Variable><Name>PUID</Name><Value>1000</Value></Variable><Variable><Name>TZ</Name><Value>UTC</Value></Variable>` +
		`<Variable><Name> TZ </Name><Value>CET</Value></Variable><Variable><Name> </Name><Value>x</Value></Variable></Environment></Container>`))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range tmpl.Configs {
		got = append(got, c.Type+" "+c.Target+" "+c.Mode+" "+strings.TrimSpace(c.Value))
	}
	want := []string{"Port 8080 tcp 80", "Path /config/  /mnt/user/appdata/a", "Variable PUID  99", "Port 8080 udp 82", "Path /media  /mnt/user/media", "Variable TZ  UTC"}
	if !slices.Equal(got, want) {
		t.Errorf("settings %q, want %q", got, want)
	}
	var b strings.Builder
	b.WriteString(`<Container><Repository>a/a</Repository><Environment>`)
	const n = 6000
	for i := range n {
		fmt.Fprintf(&b, "<Variable><Name>V%d</Name><Value>x</Value></Variable>", i)
	}
	b.WriteString(`</Environment></Container>`)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	tmpl, err = parseTemplate([]byte(b.String()))
	runtime.ReadMemStats(&after)
	if err != nil || len(tmpl.Configs) != n {
		t.Fatalf("%d settings, %v", len(tmpl.Configs), err)
	}
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 256<<20 {
		t.Errorf("reading %d settings took %d MiB", n, alloc>>20)
	}
}

// An app that mounts the apps' folder itself, as a backup app does, mounts
// the share the other apps' data is in, rather than taking all of it as
// its own data, which would copy every app's data twice.
func TestAppMountingTheAppsFolder(t *testing.T) {
	f := fixtureFiles(t)
	f.Config[templateDir+"/my-backup.xml"] = []byte(`<Container><Name>backup</Name><Repository>duplicati/duplicati</Repository>` +
		`<Config Type="Path" Target="/source" Mode="ro">/mnt/user/appdata/</Config><Config Type="Path" Target="/cache-view" Mode="ro">/mnt/cache/appdata</Config></Container>`)
	f.Containers = append(f.Containers, "backup")
	for _, opts := range []Options{{}, {Copy: true}, {Network: true}} {
		p := planOf(t, f, opts)
		it := itemOf(t, p, "app:backup")
		if len(it.Data) != 0 || !slices.Contains(it.App.Volumes, capabilities.AppVolume{Share: "share:appdata", Path: "/source", ReadOnly: true}) ||
			!slices.Contains(it.App.Volumes, capabilities.AppVolume{Share: "share:appdata", Path: "/cache-view", ReadOnly: true}) {
			t.Errorf("%+v: the backup app has %+v, mounting %+v", opts, it.Data, it.App.Volumes)
		}
	}
}

// An app that mounts folders of a share, as Plex does the films and the
// series of one, mounts the same folders of the share that comes over,
// whichever of the old server's views of it the template names.
func TestAppMountingFoldersOfAShare(t *testing.T) {
	f := fixtureFiles(t)
	f.Config[templateDir+"/my-emby.xml"] = []byte(`<Container><Name>emby</Name><Repository>emby/embyserver</Repository>` +
		`<Config Type="Path" Target="/tv" Mode="rw">/mnt/user/media/TV Shows/</Config><Config Type="Path" Target="/movies" Mode="ro">/mnt/user/media/Movies</Config>` +
		`<Config Type="Path" Target="/new" Mode="rw">/mnt/disk1/media/Movies/New</Config><Config Type="Path" Target="/all" Mode="rw">/mnt/user/media/</Config></Container>`)
	f.Containers = append(f.Containers, "emby")
	for _, opts := range []Options{{}, {Copy: true}, {Network: true}} {
		p := planOf(t, f, opts)
		it := itemOf(t, p, "app:emby")
		want := []capabilities.AppVolume{
			{Share: "share:media", Folder: "TV Shows", Path: "/tv"},
			{Share: "share:media", Folder: "Movies", Path: "/movies", ReadOnly: true},
			{Share: "share:media", Folder: "Movies/New", Path: "/new"},
			{Share: "share:media", Path: "/all"},
		}
		if len(it.Data) != 0 || !slices.Equal(it.App.Volumes, want) {
			t.Errorf("%+v: the app has %+v, mounting %+v", opts, it.Data, it.App.Volumes)
		}
		if err := it.Validate(); err != nil {
			t.Errorf("%+v: %v", opts, err)
		}
	}
}

// A share kept on a pool that doesn't come over, when the disks move, has
// its files there: kept there alone, it comes over empty; preferring the
// pool, only what overflowed onto the array comes; and new files that
// land there first stay behind unless the mover moved them. Over SSH the
// server serves all of it.
func TestSharesOnAPoolThatStaysBehind(t *testing.T) {
	f := fixtureFiles(t)
	for _, serial := range []string{"S4EWNX0CACHE1", "S4EWNX0CACHE2"} {
		f.Disks = []byte(strings.Replace(string(f.Disks), serial+"\"\nstatus=\"DISK_OK\"", serial+"\"\nstatus=\"DISK_NP\"", 1))
	}
	f.Config["shares/scratch.cfg"] = []byte("shareUseCache=\"only\"\nshareCachePool=\"cache\"\nshareExport=\"e\"\nshareSecurity=\"public\"\n")
	for _, opts := range []Options{{}, {Copy: true}} {
		p := planOf(t, f, opts)
		if hasItem(p, "pool:cache") {
			t.Fatal("the pool without disks comes over")
		}
		if len(itemOf(t, p, "share:scratch").Data) != 0 || !hasWarning(p, "share scratch is kept on the pool cache, which doesn't come over, so it comes over empty") {
			t.Errorf("%+v: the cache-only share: %+v", opts, p.inv.Warnings)
		}
		if p.places[dataKey("share:appdata", "files")] != "array/appdata" || !hasWarning(p, "share appdata is kept on the pool cache, which doesn't come over: only what didn't fit there") {
			t.Errorf("%+v: the share preferring the pool: %+v", opts, p.inv.Warnings)
		}
		if !hasWarning(p, "New files of the share backups land on the pool cache, which doesn't come over") {
			t.Errorf("%+v: the share whose new files land on the pool: %+v", opts, p.inv.Warnings)
		}
		for _, w := range p.inv.Warnings {
			if w.Item == "share:scratch" && strings.Contains(w.Message, "mover") {
				t.Errorf("%+v: a share kept on the pool alone is told to run the mover: %s", opts, w.Message)
			}
		}
	}
	p := planOf(t, f, Options{Network: true})
	if p.paths[dataKey("share:scratch", "files")] != "/mnt/user/scratch" || hasWarning(p, "doesn't come over: only") || hasWarning(p, "comes over empty") {
		t.Errorf("over SSH: %v, %+v", p.paths, p.inv.Warnings)
	}
}

// Read over SSH, a VM whose disk image couldn't be measured stays behind
// for a reason of that reach.
func TestVMsUnmeasuredOverSSH(t *testing.T) {
	f := fixtureFiles(t)
	delete(f.Sizes, "/mnt/user/domains/Windows11/vdisk1.img")
	p := planOf(t, f, Options{Network: true})
	if hasItem(p, "vm:Windows-11") || !hasWarning(p, "Windows 11 stays behind", "couldn't be measured on the old server", "start the array") || hasWarning(p, "vdisks.txt") {
		t.Errorf("warnings %+v", p.inv.Warnings)
	}
}

// Copies keep the owners files have on the old server, but those this
// server keeps for itself, which the plan says of the apps' data; data
// taken in place stays as it is.
func TestCopiedAppDataOwners(t *testing.T) {
	f := fixtureFiles(t)
	for _, c := range []struct {
		opts   Options
		warned bool
	}{{Options{}, false}, {Options{Copy: true}, true}, {Options{Network: true}, true}} {
		p := planOf(t, f, c.opts)
		if got := hasWarning(p, "The data of", "Plex-Media-Server", "pihole", "copied with the owners its files have on the old server", "keeps for itself", "Copies tab"); got != c.warned {
			t.Errorf("%+v: warned %v of the owners: %+v", c.opts, got, p.inv.Warnings)
		}
		if hasWarning(p, "don't keep who owned the files") {
			t.Errorf("%+v: says copies don't keep the owners", c.opts)
		}
	}
}

// The containers people list on the flash drive are those the old server
// has; a line may have the slash docker inspect puts before a name.
func TestParseNames(t *testing.T) {
	if got := parseNames([]byte("Plex-Media-Server\n/pihole\n\n  pihole  \r\nPlex-Media-Server\n")); !slices.Equal(got, []string{"Plex-Media-Server", "pihole"}) {
		t.Errorf("the names are %q", got)
	}
	f := fixtureFiles(t)
	f.Containers = parseNames([]byte("pihole\n"))
	p := planOf(t, f, Options{})
	if hasItem(p, "app:plex-media-server") || !hasItem(p, "app:pihole") || !hasWarning(p, "Plex-Media-Server", "no longer has") || hasWarning(p, "leave out those it no longer ran") {
		t.Errorf("the apps are %+v, warned of as %+v", p.inv.Items, p.inv.Warnings)
	}
}

// A disk the array emulates is named by a code the catalogs put in words
// in every language, with emhttp's own state for those it has none for.
func TestEmulatedDiskStatus(t *testing.T) {
	f := fixtureFiles(t)
	for status, want := range map[string]string{
		"DISK_DSBL": "disabled and emulated from parity", "DISK_NP_DSBL": "missing", "DISK_INVALID": "invalid",
		"DISK_WRONG": "a different disk than the one assigned", "DISK_ODD": "in the state DISK_ODD",
	} {
		g := f
		g.Disks = []byte(strings.Replace(string(f.Disks), "ZGY0DAT2\"\nstatus=\"DISK_OK\"", "ZGY0DAT2\"\nstatus=\""+status+"\"", 1))
		c, err := Parse(g)
		if err != nil {
			t.Fatal(err)
		}
		_, err = buildPlan(c, Options{})
		e := i18n.From(err)
		if e == nil || e.Code != ErrEmulatedDisk.Code || e.Params["status"] != statusCode(status) || e.Params["state"] != status || !strings.Contains(e.Message, "disk2 of the Unraid array is "+want+",") {
			t.Errorf("%s: %+v", status, e)
		}
	}
}

// The disks.ini the guide shows for a server that no longer starts reads
// as the slots it describes, so the guide can't drift from the parser.
func TestGuidesAssignments(t *testing.T) {
	guide, err := fs.ReadFile(site.Pages, path.Join("src/content/docs/migration", "unraid.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(guide), "```ini\n")
	block, _, closed := strings.Cut(rest, "```")
	if !ok || !closed {
		t.Fatal("the guide shows no disks.ini")
	}
	f := fixtureFiles(t)
	f.Disks = []byte(block)
	c, err := Parse(f)
	if err != nil {
		t.Fatal(err)
	}
	var array []string
	for _, d := range c.Array {
		array = append(array, d.Slot+" "+d.Kind+" "+d.Serial+" "+d.FileSystem)
	}
	if want := []string{"parity parity VAJPAR01 ", "disk1 data VAJDAT01 xfs"}; !slices.Equal(array, want) {
		t.Errorf("the guide's array is %q, want %q", array, want)
	}
	if len(c.Pools) != 1 || c.Pools[0].Name != "cache" || c.Pools[0].FileSystem != "btrfs" || len(c.Pools[0].Devices) != 1 {
		t.Errorf("the guide's pools are %+v", c.Pools)
	}
	if _, err := buildPlan(c, Options{Parity: []string{"NEWPAR01"}}); err != nil {
		t.Errorf("the plan of the guide's disks: %v", err)
	}
	// The commands it gives for the flash drive write the files the scan
	// reads there.
	for _, file := range []string{flashDisks, flashShares, flashSizes, flashContainers, flashLibvirt} {
		if !strings.Contains(string(guide), "/boot/"+file) {
			t.Errorf("the guide doesn't say how to write %s", file)
		}
	}
}

// Warnings about an item that didn't come over, as one refused for what
// it holds, are about the server, so each names an item of the inventory
// or none.
func TestWarningsNameItemsThatCameOver(t *testing.T) {
	b := &builder{p: &plan{inv: &hooks.ImportInventory{
		Items:    []capabilities.ArchiveItem{{Type: capabilities.ItemShare, Key: "share:media", Title: "media", Share: &capabilities.ShareItem{Name: "media"}}},
		Warnings: []hooks.ImportWarning{{Item: "share:media", Message: "kept"}, {Item: "app:refused", Message: "about the server"}, {Message: "general"}},
	}}}
	b.settle()
	if got := b.p.inv.Warnings; got[0].Item != "share:media" || got[1].Item != "" || got[2].Item != "" || got[1].Message != "about the server" {
		t.Errorf("the warnings are %+v", got)
	}
}

// Extra parameters the containers module can't split, as a quote left
// open, are left out, and the plan says so.
func TestExtraParamsThatCantBeRead(t *testing.T) {
	f := fixtureFiles(t)
	f.Config[templateDir+"/my-tool.xml"] = []byte(`<Container><Name>tool</Name><Repository>alpine</Repository><ExtraParams>-e "OPEN=never closed</ExtraParams></Container>`)
	f.Containers = append(f.Containers, "tool")
	p := planOf(t, f, Options{})
	if !hasItem(p, "app:tool") || !slices.ContainsFunc(p.inv.Warnings, func(w hooks.ImportWarning) bool {
		return w.Item == "app:tool" && strings.Contains(w.Message, "extra parameters of tool") && strings.Contains(w.Message, "can't be read")
	}) {
		t.Errorf("warnings %+v", p.inv.Warnings)
	}
}
