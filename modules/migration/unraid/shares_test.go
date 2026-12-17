package unraid

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

// sharesIni is emhttp's shares.ini of the synthetic server, which lists
// downloads, a share whose settings were never saved, with the others.
const sharesIni = `["appdata"]
name="appdata"
comment="Containers' own data"
useCache="prefer"
cachePool="cache"
["backups"]
name="backups"
useCache="yes"
cachePool="cache"
["domains"]
name="domains"
useCache="prefer"
cachePool="cache"
["downloads"]
name="downloads"
nameOrig="downloads"
comment=""
allocator="highwater"
useCache="yes"
cachePool="cache"
["media"]
name="media"
useCache="no"
["system"]
name="system"
useCache="prefer"
cachePool="cache"
`

// placeOfData is where an item's data is read from, as a transfer's path.
func placeOfData(p *plan, key, data string) string { return p.places[dataKey(key, data)] }

// Unraid makes every folder at the top of its disks a share, and writes a
// settings file for one only once people save its settings: a share made
// otherwise, with mkdir or by Docker for a container's path, is found in
// emhttp's shares.ini or by its folder, read over SSH or with the flash
// drive here, and comes over with Unraid's defaults, which since 6.10
// don't export a share over SMB, so it lets nobody in.
func TestSharesWithoutSettings(t *testing.T) {
	base := fixtureFiles(t)
	userFolders := []string{"appdata", "backups", "domains", "downloads", "media", "system"}

	// Over SSH, from shares.ini, from /mnt/user, or both.
	for name, f := range map[string]Files{
		"shares.ini": withShares(base, sharesIni, nil, nil),
		"/mnt/user":  withShares(base, "", map[string][]string{userPlace: userFolders}, map[string][]string{userPlace: {"notes.txt"}}),
		"both":       withShares(base, sharesIni, map[string][]string{userPlace: userFolders}, nil),
	} {
		p := planOf(t, f, Options{Network: true})
		downloads := itemOf(t, p, "share:downloads").Share
		if len(downloads.Protocols) != 0 || downloads.Guest || len(downloads.Users) != 0 {
			t.Errorf("%s: downloads comes over as %+v", name, downloads)
		}
		if got := p.paths[dataKey("share:downloads", "files")]; got != "/mnt/user/downloads" {
			t.Errorf("%s: downloads is read from %q", name, got)
		}
		if !hasWarning(p, "No settings of the share downloads were ever saved", "lets nobody in") || hasWarning(p, "Guests could change the files of the share downloads") ||
			hasWarning(p, "The share downloads wasn't shared over SMB") {
			t.Errorf("%s: warnings %+v", name, p.inv.Warnings)
		}
		if hasWarning(p, "aren't found") {
			t.Errorf("%s: the plan says shares aren't found: %+v", name, p.inv.Warnings)
		}
		if shares, _ := sizedPaths(f); !slices.Contains(shares, "/mnt/user/downloads") {
			t.Errorf("%s: the scan measures %q", name, shares)
		}
	}
	p := planOf(t, withShares(base, "", map[string][]string{userPlace: userFolders}, map[string][]string{userPlace: {"notes.txt"}}), Options{Network: true})
	if !hasWarning(p, "top of /mnt/user", "notes.txt", "isn't copied") {
		t.Errorf("the file at the top of /mnt/user isn't named: %+v", p.inv.Warnings)
	}
	// A share whose settings file outlived its folder has no files to copy.
	p = planOf(t, withShares(base, "", map[string][]string{userPlace: slices.DeleteFunc(slices.Clone(userFolders), func(s string) bool { return s == "backups" })}, nil), Options{Network: true})
	if len(itemOf(t, p, "share:backups").Data) != 0 || !hasWarning(p, "share backups has no folder on the old server") {
		t.Errorf("backups without a folder: %+v, %+v", itemOf(t, p, "share:backups"), p.inv.Warnings)
	}
	// Neither read, as while the array is stopped, the plan says such
	// shares aren't found.
	p = planOf(t, base, Options{Network: true})
	if hasItem(p, "share:downloads") || !hasWarning(p, "Neither the old server's list of its shares nor /mnt/user could be read", "start the array") {
		t.Errorf("without shares.ini or /mnt/user: %+v", p.inv.Warnings)
	}

	// With the flash drive here, kept or copied, from shares.ini copied to
	// it, with the place its settings give it.
	for _, opts := range []Options{{}, {Copy: true}} {
		p := planOf(t, withShares(base, sharesIni, nil, nil), opts)
		if got := placeOfData(p, "share:downloads", "files"); got != "array/downloads" {
			t.Errorf("%+v: downloads is read from %q", opts, got)
		}
		if !hasWarning(p, "New files of the shares backups and downloads land on the pool cache", "run the mover", "Stop Docker and the VMs first") || hasWarning(p, "aren't found") {
			t.Errorf("%+v: warnings %+v", opts, p.inv.Warnings)
		}
		// Without shares.ini or the disks mounted, the plan says where
		// to find them.
		p = planOf(t, base, opts)
		if hasItem(p, "share:downloads") || !hasWarning(p, "aren't found until the old disks are mounted here", "racksail/shares.ini", "scan again") {
			t.Errorf("%+v: without shares.ini: %+v", opts, p.inv.Warnings)
		}
	}

	// Once a copy mounted the old disks, from the folders at the top of
	// each place, where they are.
	folders := map[string][]string{
		"array": {"backups", "isos", "media"}, "disk1": {"media"}, "disk2": {"isos", "media"}, "disk3": {"backups"},
		"cache": {"appdata", "domains", "isos", "system"},
	}
	loose := map[string][]string{"cache": {"notes.txt"}, "disk1": {".DS_Store"}, "array": {".DS_Store"}}
	for _, c := range []struct {
		opts   Options
		method hooks.TransferMethod
		loose  string
	}{{Options{}, hooks.TransferAdopt, "though it stays where it is on its pool"}, {Options{Copy: true}, hooks.TransferMounted, "stays on them when they are let go"}} {
		f := withShares(base, "", folders, loose)
		p := planOf(t, f, c.opts)
		isos := itemOf(t, p, "share:isos")
		if isos.Share.Name != "isos" || placeOfData(p, "share:isos", "files") != "array/isos" {
			t.Errorf("%+v: isos comes over as %+v from %q", c.opts, isos, placeOfData(p, "share:isos", "files"))
		}
		for key, want := range map[string]string{"share:backups": "array/backups", "share:appdata": "cache/appdata", "share:media": "array/media", "share:domains": "cache/domains"} {
			if got := placeOfData(p, key, "files"); got != want {
				t.Errorf("%+v: %s is read from %q, want %q", c.opts, key, got, want)
			}
		}
		// Where the folders are is known, so only a share in two places
		// is warned of, and as it is.
		if !hasWarning(p, "The share isos has files on the pool cache as well as on the array", "start the old server again", "move it onto the array there") ||
			hasWarning(p, "land on the pool cache") || hasWarning(p, "kept on the pool cache, and files") {
			t.Errorf("%+v: warnings %+v", c.opts, p.inv.Warnings)
		}
		if !hasWarning(p, "top of the old disks", ".DS_Store on the array and notes.txt on the pool cache", c.loose) || hasWarning(p, "aren't found") {
			t.Errorf("%+v: warnings %+v", c.opts, p.inv.Warnings)
		}
		im := &Importer{env: source.Env{Settings: source.Settings{Options: map[string]string{OptionDisks: map[bool]string{true: "copy"}[c.opts.Copy]}}}, files: fixedReader{f}}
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
			return tr.Item == "share:isos" && tr.Method == c.method && tr.Path == "array/isos"
		}) {
			t.Errorf("%+v: isos isn't brought from its folder: %+v", c.opts, ts)
		}
	}
	// A share whose folder is on none of the places that come over has no
	// files to bring.
	g := withShares(base, "", map[string][]string{"array": {"backups", "media"}, "cache": {"appdata", "domains", "system"}}, nil)
	g.Config["shares/old.cfg"] = []byte("shareUseCache=\"no\"\nshareExport=\"e\"\n")
	p = planOf(t, g, Options{})
	if len(itemOf(t, p, "share:old").Data) != 0 || !hasWarning(p, "The share old has no folder on the old disks, so it comes over empty") {
		t.Errorf("a share without a folder: %+v", p.inv.Warnings)
	}
	// A pool that comes over and wasn't listed leaves where the folders are
	// to the settings, and the plan says shares may be missing.
	p = planOf(t, withShares(base, "", map[string][]string{"array": {"backups", "isos", "media"}}, nil), Options{})
	if placeOfData(p, "share:backups", "files") != "array/backups" || placeOfData(p, "share:appdata", "files") != "cache/appdata" ||
		!hasWarning(p, "share backups land on the pool cache") || !hasWarning(p, "aren't found until the old disks are mounted here") {
		t.Errorf("listed in part: %v, %+v", p.places, p.inv.Warnings)
	}
}

// withShares is a scan's files with shares.ini and what was listed at the
// top of the disks.
func withShares(f Files, ini string, folders, loose map[string][]string) Files {
	f.Config = cloneMap(f.Config)
	if ini != "" {
		f.Shares = []byte(ini)
	}
	f.Folders, f.Loose = folders, loose
	return f
}

func cloneMap[V any](m map[string]V) map[string]V {
	out := make(map[string]V, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// poolsOnly is an Unraid 7 server without an array: a cache pool and a
// fast pool its shares move files on to.
func poolsOnly() Files {
	return Files{
		Disks: []byte(`["cache"]
name="cache"
type="Cache"
id="Samsung_SSD_970_EVO_Plus_1TB_S4EWNX0CACHE1"
status="DISK_OK"
size="976762552"
fsType="btrfs"
["fast"]
name="fast"
type="Cache"
id="WD_BLACK_SN850X_2TB_FASTPOOL1"
status="DISK_OK"
size="1953514552"
fsType="xfs"
`),
		Config: map[string][]byte{
			"ident.cfg":         []byte("NAME=\"Tower\"\n"),
			"pools/cache.cfg":   []byte("diskFsType=\"btrfs\"\n"),
			"pools/fast.cfg":    []byte("diskFsType=\"xfs\"\n"),
			"shares/media.cfg":  []byte("shareUseCache=\"yes\"\nshareCachePool=\"cache\"\nshareCachePool2=\"fast\"\nshareExport=\"e\"\nshareSecurity=\"public\"\n"),
			"shares/vault.cfg":  []byte("shareUseCache=\"prefer\"\nshareCachePool=\"cache\"\nshareCachePool2=\"fast\"\nshareExport=\"-\"\n"),
			"shares/notes.cfg":  []byte("shareUseCache=\"only\"\nshareCachePool=\"fast\"\nshareExport=\"-\"\n"),
			"shares/plain.cfg":  []byte("shareUseCache=\"yes\"\nshareCachePool=\"cache\"\nshareExport=\"-\"\n"),
			"shares/single.cfg": []byte("shareUseCache=\"only\"\nshareCachePool=\"cache\"\nshareExport=\"-\"\n"),
		},
		Sizes: map[string]int64{},
	}
}

// Unraid 7 keeps a share's files on two pools, with no array, as a server
// without one does: the mover moves them on to the second pool, or brings
// back to the first what didn't fit there, so a share is read from where
// its settings keep it, and the advice to run the mover names the pools.
func TestSecondaryPools(t *testing.T) {
	f := poolsOnly()
	for _, opts := range []Options{{}, {Copy: true}} {
		p := planOf(t, f, opts)
		if hasItem(p, "pool:array") || !hasItem(p, "pool:cache") || !hasItem(p, "pool:fast") {
			t.Fatalf("%+v: the pools are %+v", opts, p.inv.Items)
		}
		for key, want := range map[string]string{"share:media": "fast/media", "share:vault": "cache/vault", "share:notes": "fast/notes", "share:plain": "cache/plain", "share:single": "cache/single"} {
			if got := placeOfData(p, key, "files"); got != want {
				t.Errorf("%+v: %s is read from %q, want %q", opts, key, got, want)
			}
		}
		if !hasWarning(p, "New files of the share media land on the pool cache and the mover moves them to the pool fast", "run the mover", "what is still on the pool cache stays behind") {
			t.Errorf("%+v: no advice for media: %+v", opts, p.inv.Warnings)
		}
		if !hasWarning(p, "The share vault is kept on the pool cache, and files that didn't fit there are on the pool fast", "which moves them to the pool cache") {
			t.Errorf("%+v: no advice for vault: %+v", opts, p.inv.Warnings)
		}
		for _, w := range p.inv.Warnings {
			if strings.Contains(w.Message, "array") || (strings.Contains(w.Message, "mover") && (w.Item == "share:plain" || w.Item == "share:notes" || w.Item == "share:single")) {
				t.Errorf("%+v: a warning of a server without an array: %s", opts, w.Message)
			}
		}
	}

	// Listed, what is where is known: a share in both pools is read from
	// the one the mover moves its files to, and one in its first pool alone
	// from there.
	listed := withShares(f, "", map[string][]string{"cache": {"media", "plain", "single", "vault"}, "fast": {"media", "notes"}}, nil)
	p := planOf(t, listed, Options{})
	if placeOfData(p, "share:media", "files") != "fast/media" || placeOfData(p, "share:vault", "files") != "cache/vault" {
		t.Errorf("listed: %v", p.places)
	}
	if !hasWarning(p, "The share media has files on the pool cache as well as on the pool fast", "run its mover with Docker and the VMs stopped") || hasWarning(p, "share vault", "pool") {
		t.Errorf("listed: warnings %+v", p.inv.Warnings)
	}
	listed.Folders["fast"] = []string{"notes"}
	if p = planOf(t, listed, Options{}); placeOfData(p, "share:media", "files") != "cache/media" || hasWarning(p, "The share media has files") {
		t.Errorf("media in its first pool alone: %v, %+v", p.places, p.inv.Warnings)
	}

	// A second pool that doesn't come over keeps what the mover moved or
	// what didn't fit, and the plan says which.
	gone := f
	gone.Disks = []byte(strings.Replace(string(f.Disks), "fsType=\"xfs\"", "fsType=\"ntfs\"", 1))
	gone.Config = cloneMap(f.Config)
	delete(gone.Config, "pools/fast.cfg")
	p = planOf(t, gone, Options{})
	if hasItem(p, "pool:fast") || placeOfData(p, "share:media", "files") != "cache/media" || placeOfData(p, "share:vault", "files") != "cache/vault" {
		t.Errorf("without the fast pool: %v", p.places)
	}
	if !hasWarning(p, "The mover moves the files of the share media to the pool fast, which doesn't come over: only what is still on the pool cache comes over") ||
		!hasWarning(p, "Files of the share vault that didn't fit on the pool cache are on the pool fast, which doesn't come over", "run the mover") ||
		!hasWarning(p, "The share notes is kept on the pool fast, which doesn't come over, so it comes over empty") {
		t.Errorf("without the fast pool: warnings %+v", p.inv.Warnings)
	}

	// With an array, a share that moves its files on to a second pool is
	// read from that pool, not the array, and is told so.
	g := fixtureFiles(t)
	g.Disks = append(append([]byte{}, g.Disks...), []byte("[\"fast\"]\nname=\"fast\"\ntype=\"Cache\"\nid=\"WD_BLACK_SN850X_2TB_FASTPOOL1\"\nstatus=\"DISK_OK\"\nsize=\"1953514552\"\nfsType=\"xfs\"\n")...)
	g.Config = cloneMap(g.Config)
	g.Config["pools/fast.cfg"] = []byte("diskFsType=\"xfs\"\n")
	g.Config["shares/photos.cfg"] = []byte("shareUseCache=\"yes\"\nshareCachePool=\"cache\"\nshareCachePool2=\"fast\"\nshareExport=\"e\"\nshareSecurity=\"private\"\n")
	for _, opts := range []Options{{}, {Copy: true}} {
		p := planOf(t, g, opts)
		if got := placeOfData(p, "share:photos", "files"); got != "fast/photos" {
			t.Errorf("%+v: photos is read from %q", opts, got)
		}
		if !hasWarning(p, "New files of the share photos land on the pool cache and the mover moves them to the pool fast") || hasWarning(p, "share photos land on the pool cache and the mover moves them to the array") {
			t.Errorf("%+v: warnings %+v", opts, p.inv.Warnings)
		}
	}
	// Over SSH the server serves the share whole, wherever its files are.
	p = planOf(t, g, Options{Network: true})
	if got := p.paths[dataKey("share:photos", "files")]; got != "/mnt/user/photos" || hasWarning(p, "mover") {
		t.Errorf("over SSH photos is read from %q: %+v", got, p.inv.Warnings)
	}
	if !slices.ContainsFunc(p.inv.Items, func(it capabilities.ArchiveItem) bool { return it.Key == "share:photos" && len(it.Data) == 1 }) {
		t.Errorf("over SSH photos comes over as %+v", p.inv.Items)
	}
}

// What find prints of the top of /mnt/user lists the shares only when it
// has a folder: a stopped array leaves /mnt/user empty, or with nothing
// but what isn't a share, which lists no share as gone.
func TestParseTop(t *testing.T) {
	folders, loose := parseTop([]byte("d /mnt/user/media\x00f /mnt/user/notes.txt\x00d /mnt/user/TV Shows\x00l /mnt/user/link\x00d /mnt/user/media/deeper\x00"))
	if !slices.Equal(folders[userPlace], []string{"TV Shows", "media"}) || !slices.Equal(loose[userPlace], []string{"link", "notes.txt"}) {
		t.Errorf("listed %q and %q", folders, loose)
	}
	// What find never prints of an entry of /mnt/user is none.
	for _, out := range []string{"", "f /mnt/user/notes.txt\x00", "d /mnt/user/..\x00d /mnt/user/.\x00d /mnt/user/\x00d /mnt//user/x\x00d /mnt/user/x/\x00"} {
		if folders, loose := parseTop([]byte(out)); folders != nil || loose != nil {
			t.Errorf("%q lists %q and %q", out, folders, loose)
		}
	}
	if _, loose := parseTop([]byte("d /mnt/user/media\x00f /mnt/user/..\x00l /mnt/user/\x00")); len(loose[userPlace]) != 0 {
		t.Errorf("listed %q at the top", loose)
	}
	// A server read that way is told its shares weren't all found.
	f := fixtureFiles(t)
	f.Folders, f.Loose = parseTop(nil)
	if p := planOf(t, f, Options{Network: true}); !hasWarning(p, "nor /mnt/user could be read") || hasWarning(p, "has no folder on the old server") {
		t.Errorf("with the array stopped: %+v", p.inv.Warnings)
	}
}

// A share's SMB export is one of the five Unraid's settings offer: not
// exported, exported, hidden from the shares people browse, for Time
// Machine, or both, eth. A share Macs back up to, taken in place, waits
// for its pool to be made writable to take their backups.
func TestShareExports(t *testing.T) {
	for _, c := range []struct {
		export              string
		smb, hidden, backup bool
	}{
		{"-", false, false, false}, {"e", true, false, false}, {"eh", true, true, false},
		{"et", true, false, true}, {"eth", true, true, true},
	} {
		f := fixtureFiles(t)
		f.Config["shares/backups.cfg"] = []byte(strings.Replace(string(f.Config["shares/backups.cfg"]), `shareExport="et"`, `shareExport="`+c.export+`"`, 1))
		p := planOf(t, f, Options{})
		backups := itemOf(t, p, "share:backups").Share
		if slices.Contains(backups.Protocols, "smb") != c.smb || backups.TimeMachine != c.backup {
			t.Errorf("%s: backups comes over as %+v", c.export, backups)
		}
		if hasWarning(p, "The share backups was hidden") != c.hidden || hasWarning(p, "Macs backed up to the share backups") != c.backup {
			t.Errorf("%s: warnings %+v", c.export, p.inv.Warnings)
		}
	}
}

// A share Unraid didn't export over SMB, as the synthetic server's
// appdata, domains and system aren't, was reached by nobody over SMB.
// Every share here is reached over SMB, so one that wasn't lets nobody
// in, guests and the users its settings name alike, until people are
// given access on its page.
func TestSharesNotExported(t *testing.T) {
	base := fixtureFiles(t)
	base.Config["shares/vault.cfg"] = []byte("shareUseCache=\"no\"\nshareExport=\"-\"\nshareSecurity=\"private\"\nshareReadList=\"sam\"\nshareWriteList=\"jo\"\nshareExportNFS=\"-\"\n")
	for _, opts := range []Options{{}, {Copy: true}, {Network: true}} {
		p := planOf(t, withShares(base, sharesIni+"[\"vault\"]\nname=\"vault\"\nuseCache=\"no\"\n", nil, nil), opts)
		for _, key := range []string{"share:appdata", "share:domains", "share:system", "share:vault"} {
			if s := itemOf(t, p, key).Share; s.Guest || len(s.Users) != 0 || slices.Contains(s.Protocols, "smb") {
				t.Errorf("%+v: %s comes over as %+v", opts, key, s)
			}
		}
		if !hasWarning(p, "The share appdata wasn't shared over SMB on the old server", "lets nobody in") || !hasWarning(p, "The share vault wasn't shared over SMB") {
			t.Errorf("%+v: warnings %+v", opts, p.inv.Warnings)
		}
		if media := itemOf(t, p, "share:media").Share; !media.Guest || media.Users["share_user:jo"] != "write" || hasWarning(p, "The share media wasn't shared") {
			t.Errorf("%+v: media comes over as %+v", opts, media)
		}
	}
}
