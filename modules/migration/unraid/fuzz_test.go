package unraid

import (
	"testing"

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

func FuzzParseXML(f *testing.F) {
	f.Add([]byte(`<Container><Name>x</Name><Repository>nginx</Repository><Config Type="Path" Target="/c">/mnt/user/appdata/x</Config></Container>`))
	f.Add([]byte(`<domain><name>vm</name><memory unit='GiB'>2</memory><vcpu>2</vcpu><devices><disk type='file' device='disk'><source file='/mnt/user/domains/vm/vdisk1.img'/><target bus='virtio'/></disk><hostdev type='pci'><source><address domain='0x0' bus='0x1' slot='0x0' function='0x0'/></source></hostdev></devices></domain>`))
	f.Fuzz(func(t *testing.T, data []byte) {
		if _, err := parseTemplate(data); err == nil && len(data) > maxXML {
			t.Fatal("a template larger than the limit was read")
		}
		if d, err := parseDomain(data); err == nil && d.Name == "" {
			t.Fatal("a VM without a name was read")
		}
	})
}

// FuzzPlan builds a server out of the fuzzer's disks.ini, a share, a
// template and a definition, and holds what the scan makes of it to what
// the migration accepts.
func FuzzPlan(f *testing.F) {
	f.Add([]byte("[\"disk1\"]\nid=\"M_S1\"\nsize=\"100\"\ntype=\"Data\"\nfsType=\"xfs\"\n[\"cache\"]\nid=\"M_C1\"\nsize=\"100\"\ntype=\"Cache\"\nfsType=\"btrfs\"\n"),
		[]byte("shareUseCache=\"prefer\"\nshareCachePool=\"cache\"\nshareExport=\"e\"\nshareSecurity=\"private\"\nshareWriteList=\"jo\"\n"),
		[]byte(`<Container><Name>Plex</Name><Repository>plexinc/pms-docker</Repository><Config Type="Path" Target="/config">/mnt/user/appdata/plex</Config><Config Type="Port" Target="32400">32400</Config></Container>`),
		[]byte(`<domain><name>vm one</name><memory>1048576</memory><vcpu>1</vcpu><devices><disk type='file' device='disk'><source file='/mnt/user/media/vm.img'/></disk></devices></domain>`),
		"NEW1")
	f.Add([]byte("[\"parity\"]\nid=\"M_P\"\nsize=\"9\"\ntype=\"Parity\"\n[\"disk1\"]\nid=\"M_P\"\nsize=\"9\"\ntype=\"Data\"\nfsType=\"luks:zfs\"\n"), []byte("shareUseCache=\"only\"\n"), []byte("<Container/>"), []byte("<domain/>"), "")
	f.Fuzz(func(t *testing.T, disks, share, template, domain []byte, parity string) {
		files := Files{
			Disks:   disks,
			Config:  map[string][]byte{"shares/media.cfg": share, "pools/cache.cfg": []byte(`diskFsType="btrfs"`), templateDir + "/my-app.xml": template, "passwd": []byte("jo:x:1000:100:Jo:/:/bin/false\n")},
			Domains: map[string][]byte{"vm.xml": domain},
			Sizes:   map[string]int64{"/mnt/user/media/vm.img": 1 << 30},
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
		for _, method := range []hooks.TransferMethod{hooks.TransferAdopt, hooks.TransferMounted} {
			var ts []hooks.ImportTransfer
			for _, it := range p.inv.Items {
				for _, d := range it.Data {
					if place, ok := p.places[dataKey(it.Key, d.Name)]; ok {
						ts = append(ts, hooks.ImportTransfer{Item: it.Key, Data: d.Name, Method: method, Path: place})
					}
				}
			}
			if err := hooks.ValidateTransfers(ts); err != nil {
				t.Fatalf("the transfers aren't valid: %v", err)
			}
		}
	})
}
