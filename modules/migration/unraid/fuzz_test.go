package unraid

import (
	"bytes"
	"context"
	"encoding/xml"
	"maps"
	"path"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

func sourceSettings(parity string) source.Settings {
	return source.Settings{Options: map[string]string{OptionParity: parity}}
}

// The flash drive, disks.ini, Docker templates and libvirt definitions
// come from a server people move in, so nothing in them may crash a
// scan or make an inventory or transfers the migration refuses.

func FuzzParseCfg(f *testing.F) {
	f.Add([]byte("NAME=\"Tower\"\nIPADDR[0]='192.0.2.1'\nbare=x # c\n"))
	f.Add([]byte("quoted=\"a \\\"b\\\"\nopen=\"never closed\n\ufeffBOM=\"1\""))
	f.Fuzz(func(t *testing.T, data []byte) {
		for k := range parseCfg(data) {
			if !validKey(k) {
				t.Fatalf("key %q", k)
			}
		}
		for _, s := range parseIni(data) {
			for k := range s.Values {
				if !validKey(k) {
					t.Fatalf("key %q", k)
				}
			}
		}
		kernelArgs(data)
		parseUsers(data)
		parseSizes(data)
	})
}

// What find prints of the top of /mnt/user lists only names an entry
// there could have, lists the shares only beside a folder, and reads the
// same once printed again as find prints it.
func FuzzParseTop(f *testing.F) {
	f.Add([]byte("d /mnt/user/media\x00f /mnt/user/notes.txt\x00d /mnt/user/TV Shows\x00l /mnt/user/link\x00d /mnt/user/media/deeper\x00"))
	f.Add([]byte("d /mnt/user/..\x00d /mnt/user/\x00f /mnt/user/.\x00d /mnt//user/x\x00d /mnt/./user/y\x00d\x00 /mnt/user/z\x00d /mnt/user/a\nb"))
	f.Fuzz(func(t *testing.T, out []byte) {
		folders, loose := parseTop(out)
		if folders == nil || loose == nil {
			if folders != nil || loose != nil {
				t.Fatalf("listed %q and %q", folders, loose)
			}
			return
		}
		if len(folders) != 1 || len(loose) != 1 || len(folders[userPlace]) == 0 {
			t.Fatalf("listed %q and %q", folders, loose)
		}
		var again []byte
		for kind, names := range map[string][]string{"d": folders[userPlace], "f": loose[userPlace]} {
			if !slices.IsSorted(names) {
				t.Fatalf("listed %q out of order", names)
			}
			for _, name := range names {
				if !folderName(name) {
					t.Fatalf("listed %q, which no entry of /mnt/user is called", name)
				}
				again = append(again, kind+" "+userDir+"/"+name+"\x00"...)
			}
		}
		if f, l := parseTop(again); !maps.EqualFunc(f, folders, slices.Equal) || !maps.EqualFunc(l, loose, slices.Equal) {
			t.Fatalf("listed %q and %q, then %q and %q", folders, loose, f, l)
		}
	})
}

func FuzzParseXML(f *testing.F) {
	f.Add([]byte(`<Container><Name>x</Name><Repository>nginx</Repository><Config Type="Path" Target="/c">/mnt/user/appdata/x</Config></Container>`))
	f.Add([]byte(`<domain><name>vm</name><memory unit='GiB'>2</memory><vcpu>2</vcpu><devices><disk type='file' device='disk'><source file='/mnt/user/domains/vm/vdisk1.img'/><target bus='virtio'/></disk><hostdev type='pci'><source><address domain='0x0' bus='0x1' slot='0x0' function='0x0'/></source></hostdev></devices></domain>`))
	f.Add([]byte(`<Container><Config Name="p" Type="Variable" Mask="true" Default="d">secret<![CDATA[more]]></Config><Config Mask="true"/></Container>`))
	f.Add([]byte(`<domain><devices><graphics type='vnc' passwd='secret'><listen type='address'/></graphics></devices></domain>`))
	f.Fuzz(func(t *testing.T, data []byte) {
		if _, err := parseTemplate(data); err == nil && len(data) > maxXML {
			t.Fatal("a template larger than the limit was read")
		}
		if d, err := parseDomain(data); err == nil && d.Name == "" {
			t.Fatal("a VM without a name was read")
		}
		// Rewriting nothing leaves a document as it was.
		if out, err := rewriteXML(data, func(xml.StartElement) ([]xml.Attr, bool, bool) { return nil, false, false }); err == nil && !bytes.Equal(out, data) {
			t.Fatalf("an unchanged rewrite of %q gave %q", data, out)
		}
		// What an item carries is text it may hold, and keeps no masked
		// variable's value nor a console's password.
		if out, ok := carriedTemplate(data); ok {
			if !utf8.ValidString(out) || len(out) > maxXML {
				t.Fatalf("the carried template %q isn't text an item holds", out)
			}
			if tmpl, err := parseTemplate([]byte(out)); err == nil {
				for _, c := range tmpl.Configs {
					if yes(c.Mask) && (strings.TrimSpace(c.Value) != "" || c.Default != "") {
						t.Fatalf("the carried template %q keeps the masked value %q", out, c.value())
					}
				}
			}
		}
		if out, _, ok := carriedDefinition(data); ok && strings.Contains(out, "passwd=") {
			if _, err := parseDomain([]byte(out)); err == nil && strings.Contains(out, "<graphics") {
				dec := newDecoder([]byte(out))
				for {
					tok, err := dec.RawToken()
					if err != nil {
						break
					}
					if se, ok := tok.(xml.StartElement); ok && se.Name.Local == "graphics" && attrOf(se, "passwd") != "" {
						t.Fatalf("the carried definition %q keeps a console's password", out)
					}
				}
			}
		}
	})
}

// FuzzPlan builds a server out of the fuzzer's disks.ini, a share and its
// name, a template and a definition, and holds what the scan makes of it
// to what the migration accepts. The share's settings stand for emhttp's
// list of the shares too, and its name's length says whether the scan
// listed the folders at the top of the disks, the share's among them.
func FuzzPlan(f *testing.F) {
	f.Add([]byte("[\"cache\"]\nid=\"M_C1\"\nsize=\"100\"\ntype=\"Cache\"\nfsType=\"btrfs\"\n[\"fast\"]\nid=\"M_F1\"\nsize=\"100\"\ntype=\"Cache\"\nfsType=\"xfs\"\n"),
		[]byte("[\"vault\"]\nname=\"vault\"\nuseCache=\"yes\"\ncachePool=\"cache\"\ncachePool2=\"fast\"\n[\"isos\"]\nname=\"isos\"\nuseCache=\"no\"\n"),
		[]byte("<Container/>"), []byte("<domain/>"), "", "vault")
	f.Add([]byte("[\"disk1\"]\nid=\"M_S1\"\nsize=\"100\"\ntype=\"Data\"\nfsType=\"xfs\"\n[\"cache\"]\nid=\"M_C1\"\nsize=\"100\"\ntype=\"Cache\"\nfsType=\"btrfs\"\n"),
		[]byte("shareUseCache=\"prefer\"\nshareCachePool=\"cache\"\nshareExport=\"e\"\nshareSecurity=\"private\"\nshareWriteList=\"jo\"\n"),
		[]byte(`<Container><Name>Plex</Name><Repository>plexinc/pms-docker</Repository><Config Type="Path" Target="/config">/mnt/user/appdata/plex</Config><Config Type="Port" Target="32400">32400</Config></Container>`),
		[]byte(`<domain><name>vm one</name><memory>1048576</memory><vcpu>1</vcpu><devices><disk type='file' device='disk'><source file='/mnt/user/media/vm.img'/></disk></devices></domain>`),
		"NEW1", "media")
	f.Add([]byte("[\"parity\"]\nid=\"M_P\"\nsize=\"9\"\ntype=\"Parity\"\n[\"disk1\"]\nid=\"M_P\"\nsize=\"9\"\ntype=\"Data\"\nfsType=\"luks:zfs\"\n"), []byte("shareUseCache=\"only\"\n"), []byte("<Container/>"), []byte("<domain/>"), "", "TV Shows")
	f.Add([]byte("[\"disk1\"]\nid=\"M_S1\"\nsize=\"100\"\ntype=\"Data\"\nfsType=\"xfs\"\n"), []byte("shareExport=\"e\"\nshareExportNFS=\"e\"\nshareSecurity=\"secure\"\n"),
		[]byte(`<Container><Name>a</Name><Repository>a</Repository><Network>wg0</Network><Config Type="Path" Target="/m">/mnt/user/My Media</Config></Container>`),
		[]byte(`<domain><name>`+strings.Repeat("虚", 100)+`</name><memory>1048576</memory><vcpu>1</vcpu><devices><disk type='file' device='disk'><source file='/mnt/user/media/vm.img'/></disk></devices></domain>`),
		"N", "My Media")
	f.Fuzz(func(t *testing.T, disks, share, template, domain []byte, parity, shareName string) {
		files := Files{
			Disks:   disks,
			Shares:  share,
			Config:  map[string][]byte{"shares/" + shareName + ".cfg": share, "pools/cache.cfg": []byte(`diskFsType="btrfs"`), templateDir + "/my-app.xml": template, "passwd": []byte("jo:x:1000:100:Jo:/:/bin/false\n")},
			Domains: map[string][]byte{"vm.xml": domain},
			Sizes:   map[string]int64{"/mnt/user/media/vm.img": 1 << 30},
		}
		if len(shareName)%3 != 0 {
			files.Folders = map[string][]string{"user": {shareName, "media"}, "disk1": {shareName}, "cache": {shareName, "appdata"}, "fast": {"media"}}
			files.Loose = map[string][]string{"user": {"notes.txt"}, "cache": {shareName}}
		}
		c, err := Parse(files)
		if err != nil {
			return
		}
		// An odd-length parity setting reads the server as over SSH.
		opts := Options{Parity: parityOption(parity), Network: len(parity)%2 == 1}
		if len(validate(sourceSettings(parity))) > 0 {
			return
		}
		p, err := buildPlan(c, opts)
		if err != nil {
			return
		}
		if err := p.inv.Validate(); err != nil {
			t.Fatalf("the inventory isn't valid: %v", err)
		}
		// The transfers the importer makes of it, of each way the disks
		// may come over, are ones the migration takes.
		settings := source.Settings{Reach: source.ReachMounted}
		modes := []string{"keep", "copy"}
		if opts.Network {
			settings = source.Settings{Reach: source.ReachSSH, SSH: &source.SSHSettings{Host: "192.0.2.20", User: "root", HostKey: "SHA256:" + strings.Repeat("A", 43)}}
			modes = []string{""}
		}
		for _, d := range modes {
			settings.Options = map[string]string{OptionParity: parity, OptionDisks: d}
			im := &Importer{env: source.Env{Reach: settings.Reach, Settings: settings}, files: fixedReader{files}}
			inv, err := im.Scan(context.Background())
			if err != nil {
				t.Fatalf("%s: the scan fails where the plan didn't: %v", d, err)
			}
			ts, err := im.Transfers(context.Background(), inv.Items)
			if err != nil {
				t.Fatal(err)
			}
			if err := hooks.ValidateTransfers(ts); err != nil {
				t.Fatalf("%s: the transfers aren't valid: %v", d, err)
			}
			for _, tr := range ts {
				if tr.Method == hooks.TransferRsync && (path.Clean(tr.Path) != tr.Path || !strings.HasPrefix(tr.Path, "/mnt/")) {
					t.Fatalf("a copy over the network reads %q", tr.Path)
				}
			}
		}
	})
}
