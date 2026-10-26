package system

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func vmSpec() InstanceSpec {
	return InstanceSpec{
		Name: "web1", Type: InstanceVM, Owner: "vm_01k3web1", Pool: "racksail",
		Config: map[string]string{"limits.cpu": "2", "limits.memory": "2048MiB", "security.secureboot": "true"},
		Devices: map[string]Device{
			"root":     {"type": "disk", "path": "/", "pool": "racksail", "size": "20GiB"},
			"nic-eth0": {"type": "nic", "nictype": "bridged", "parent": "rsbr0", "hwaddr": "10:66:6a:00:00:01"},
		},
		Source: InstanceSource{Type: "image", Server: ImageServers[0], Image: "debian/13/cloud"},
	}
}

// Only what Racksail allows goes into an instance: nothing makes it
// privileged, gives it raw QEMU or LXC settings, or puts a file of the
// server in it beyond the ISO images it keeps.
func TestInstanceSpecValidate(t *testing.T) {
	if err := vmSpec().Validate(); err != nil {
		t.Fatalf("a plain virtual machine: %v", err)
	}
	for name, change := range map[string]func(s *InstanceSpec){
		"privileged":      func(s *InstanceSpec) { s.Config["security.privileged"] = "true" },
		"raw qemu":        func(s *InstanceSpec) { s.Config["raw.qemu"] = "-device foo" },
		"raw lxc":         func(s *InstanceSpec) { s.Config["raw.lxc"] = "lxc.apparmor.profile=unconfined" },
		"raw apparmor":    func(s *InstanceSpec) { s.Config["raw.apparmor"] = "capability," },
		"idmap":           func(s *InstanceSpec) { s.Config["raw.idmap"] = "both 0 0" },
		"bad cpus":        func(s *InstanceSpec) { s.Config["limits.cpu"] = "all" },
		"nesting on a vm": func(s *InstanceSpec) { s.Config["security.nesting"] = "true" },
		"host directory":  func(s *InstanceSpec) { s.Devices["etc"] = Device{"type": "disk", "source": "/etc", "path": "/mnt"} },
		"a file not an iso": func(s *InstanceSpec) {
			s.Devices["cd0"] = Device{"type": "disk", "source": "/srv/racksail/vms/isos/shadow"}
		},
		"an iso elsewhere": func(s *InstanceSpec) { s.Devices["cd0"] = Device{"type": "disk", "source": "/root/secret.iso"} },
		"climbing out": func(s *InstanceSpec) {
			s.Devices["cd0"] = Device{"type": "disk", "source": "/srv/racksail/vms/isos/../../../etc/x.iso"}
		},
		"unix socket": func(s *InstanceSpec) {
			s.Devices["sock"] = Device{"type": "proxy", "listen": "unix:/run/x", "connect": "tcp:127.0.0.1:22"}
		},
		"unix char":           func(s *InstanceSpec) { s.Devices["kmsg"] = Device{"type": "unix-char", "source": "/dev/kmsg"} },
		"routed nic":          func(s *InstanceSpec) { s.Devices["nic-eth0"]["nictype"] = "routed" },
		"multicast mac":       func(s *InstanceSpec) { s.Devices["nic-eth0"]["hwaddr"] = "01:00:5e:00:00:01" },
		"another pool's disk": func(s *InstanceSpec) { s.Devices["root"]["pool"] = "default" },
		"a volume not its own": func(s *InstanceSpec) {
			s.Devices["data"] = Device{"type": "disk", "pool": "racksail", "source": "other-data"}
		},
		"tpm elsewhere": func(s *InstanceSpec) { s.Devices["tpm"] = Device{"type": "tpm", "path": "/dev/tpmrm0"} },
		"mediated gpu": func(s *InstanceSpec) {
			s.Devices["gpu0"] = Device{"type": "gpu", "gputype": "mdev", "pci": "0000:01:00.0"}
		},
		"bad pci":              func(s *InstanceSpec) { s.Devices["pci0"] = Device{"type": "pci", "address": "01:00.0"} },
		"usb without ids":      func(s *InstanceSpec) { s.Devices["usb0"] = Device{"type": "usb", "busnum": "1"} },
		"another image server": func(s *InstanceSpec) { s.Source.Server = "https://images.example.com" },
		"bad name":             func(s *InstanceSpec) { s.Name = "Web_1" },
		"no owner":             func(s *InstanceSpec) { s.Owner = "" },
		"ipv4 that isn't":      func(s *InstanceSpec) { s.Devices["nic-eth0"]["ipv4.address"] = "fd00::5" },
		"ipv6 that isn't":      func(s *InstanceSpec) { s.Devices["nic-eth0"]["ipv6.address"] = "10.64.0.5" },
		"filtering of neither": func(s *InstanceSpec) { s.Devices["nic-eth0"]["security.ipv6_filtering"] = "yes" },
	} {
		s := vmSpec()
		change(&s)
		if err := s.Validate(); err == nil {
			t.Errorf("%s: allowed", name)
		}
	}
	// What Racksail does use is allowed.
	s := vmSpec()
	s.Config["limits.cpu"] = "2-3,6-7"
	s.Config["limits.memory.hugepages"] = "true"
	s.Config["snapshots.schedule"] = "0 3 * * *"
	s.Devices["tpm"] = Device{"type": "tpm", "path": "/dev/tpm0"}
	s.Devices["cd0"] = Device{"type": "disk", "source": "/srv/racksail/vms/isos/iso_1.iso", "boot.priority": "10"}
	s.Devices["gpu0"] = Device{"type": "gpu", "gputype": "physical", "pci": "0000:01:00.0"}
	s.Devices["pci1"] = Device{"type": "pci", "address": "0000:01:00.1"}
	s.Devices["usb0"] = Device{"type": "usb", "vendorid": "10c4", "productid": "ea60", "required": "false"}
	s.Volumes = []VolumeSpec{{Name: "web1-data", Size: "10GiB", Block: true}}
	s.Devices["disk-data"] = Device{"type": "disk", "pool": "racksail", "source": "web1-data", "io.bus": "nvme"}
	// An account's card, which sends from its fixed address and no IPv6.
	for k, v := range map[string]string{
		"ipv4.address": "10.64.4.2", "ipv6.address": "none", "security.mac_filtering": "true", "security.ipv4_filtering": "true",
		"security.ipv6_filtering": "true", "security.port_isolation": "true",
	} {
		s.Devices["nic-eth0"][k] = v
	}
	s.Devices["nic-eth1"] = Device{"type": "nic", "nictype": "bridged", "parent": "rsbr4", "ipv4.address": "none", "security.ipv4_filtering": "true"}
	if err := s.Validate(); err != nil {
		t.Errorf("everything Racksail uses: %v", err)
	}
	c := vmSpec()
	c.Type, c.Config = InstanceContainer, map[string]string{"limits.cpu": "1", "security.nesting": "true"}
	c.Devices["nic-eth0"]["name"] = "eth0"
	if err := c.Validate(); err != nil {
		t.Errorf("a container with nesting: %v", err)
	}
	c.Devices["tpm"] = Device{"type": "tpm", "path": "/dev/tpm0"}
	if err := c.Validate(); err == nil {
		t.Error("a container with a TPM is allowed")
	}
}

func TestCPUSets(t *testing.T) {
	for in, want := range map[string][]int{"0": {0}, "0-3": {0, 1, 2, 3}, "8,0-1,1": {0, 1, 8}, "2-3,6-7": {2, 3, 6, 7}} {
		got, err := ParseCPUSet(in)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("ParseCPUSet(%q) = %v, %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "3-1", "a", "1,,2", "-1", "0-5000"} {
		if _, err := ParseCPUSet(bad); err == nil {
			t.Errorf("ParseCPUSet(%q) took it", bad)
		}
	}
	if got := FormatCPUSet([]int{7, 2, 3, 6, 3, 9}); got != "2-3,6-7,9" {
		t.Errorf("FormatCPUSet = %q", got)
	}
}

// A running virtual machine starts again only for what it takes when it
// boots.
func TestUpdateNeedsRestart(t *testing.T) {
	cur := Instance{Type: InstanceVM, State: StateRunning, Config: map[string]string{"limits.cpu": "2", "limits.memory": "2048MiB"}, Devices: map[string]Device{}}
	next := func(change func(s *InstanceSpec)) InstanceSpec {
		s := vmSpec()
		s.Config = map[string]string{"limits.cpu": "2", "limits.memory": "2048MiB"}
		s.Devices = map[string]Device{}
		change(&s)
		return s
	}
	for name, c := range map[string]struct {
		change func(s *InstanceSpec)
		want   bool
	}{
		"nothing":     {func(s *InstanceSpec) {}, false},
		"more cpus":   {func(s *InstanceSpec) { s.Config["limits.cpu"] = "4" }, false},
		"more memory": {func(s *InstanceSpec) { s.Config["limits.memory"] = "4096MiB" }, false},
		"less memory": {func(s *InstanceSpec) { s.Config["limits.memory"] = "1GiB" }, true},
		"pinned cpus": {func(s *InstanceSpec) { s.Config["limits.cpu"] = "0-1" }, true},
		"secure boot": {func(s *InstanceSpec) { s.Config["security.secureboot"] = "true" }, true},
		"a tpm":       {func(s *InstanceSpec) { s.Devices["tpm"] = Device{"type": "tpm", "path": "/dev/tpm0"} }, true},
		"a gpu": {func(s *InstanceSpec) {
			s.Devices["gpu0"] = Device{"type": "gpu", "gputype": "physical", "pci": "0000:01:00.0"}
		}, true},
		"a usb device": {func(s *InstanceSpec) {
			s.Devices["usb0"] = Device{"type": "usb", "vendorid": "10c4", "productid": "ea60"}
		}, false},
		"a cd": {func(s *InstanceSpec) {
			s.Devices["cd0"] = Device{"type": "disk", "source": "/srv/racksail/vms/isos/a.iso"}
		}, false},
		"huge pages on": {func(s *InstanceSpec) { s.Config["limits.memory.hugepages"] = "true" }, true},
	} {
		if got := UpdateNeedsRestart(cur, next(c.change)); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
	stopped := cur
	stopped.State = StateStopped
	if UpdateNeedsRestart(stopped, next(func(s *InstanceSpec) { s.Config["security.secureboot"] = "true" })) {
		t.Error("a stopped machine needs a restart")
	}
}

func TestChecksumOf(t *testing.T) {
	sum := strings.Repeat("ab", 32)
	other := strings.Repeat("cd", 32)
	list := []byte(other + "  debian-13.1.0-arm64-netinst.iso\n" + strings.ToUpper(sum) + " *debian-13.1.0-amd64-netinst.iso\n")
	if got, err := ChecksumOf(list, "debian-13.1.0-amd64-netinst.iso", "sha256"); err != nil || got != sum {
		t.Errorf("GNU list = %q, %v", got, err)
	}
	bsd := []byte("SHA256 (./isos/virtio-win.iso) = " + sum + "\n")
	if got, err := ChecksumOf(bsd, "virtio-win.iso", "sha256"); err != nil || got != sum {
		t.Errorf("BSD list = %q, %v", got, err)
	}
	if _, err := ChecksumOf(list, "missing.iso", "sha256"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a missing name: %v", err)
	}
	two := []byte(sum + "  a.iso\n" + other + "  mirror/a.iso\n")
	if _, err := ChecksumOf(two, "a.iso", "sha256"); !errors.Is(err, ErrInvalid) {
		t.Errorf("two checksums: %v", err)
	}
	long := strings.Repeat("ef", 64)
	if got, err := ChecksumOf([]byte(long+"  a.iso\n"), "a.iso", "sha512"); err != nil || got != long {
		t.Errorf("SHA-512 = %q, %v", got, err)
	}
}

func TestMediaPath(t *testing.T) {
	for p, want := range map[string]bool{
		"/srv/racksail/vms/isos/iso_1.iso":         true,
		"/srv/racksail/vms/media/w11-virtio.ISO":   true,
		"/mnt/racksail/array/isos/Win11.iso":       true,
		"/srv/racksail/vms/isos/iso_1.img":         false,
		"/srv/racksail/vms/isos/../../etc/a.iso":   false,
		"/srv/racksail/vms/imports/a/disk.iso":     false,
		"srv/racksail/vms/isos/iso_1.iso":          false,
		"/srv/racksail/vms/isos/iso_1.iso\x00.iso": false,
	} {
		if got := MediaPath(p); got != want {
			t.Errorf("MediaPath(%q) = %v", p, got)
		}
	}
}

func TestMigrationChecks(t *testing.T) {
	for addr, ok := range map[string]bool{
		"10.0.0.2:8446": true, "[fd00::2]:8446": true, "127.0.0.1:8446": false, "0.0.0.0:8446": false, "10.0.0.2": false,
		"10.0.0.2:0": false, "10.0.0.2:8443": false, "10.0.0.2:22": false, "[ff02::1]:8446": false,
	} {
		if err := (MigrationSend{Listen: addr}).Validate(); (err == nil) != ok {
			t.Errorf("listen %q: %v", addr, err)
		}
	}
	src := MigrationSource{Operation: "https://10.0.0.2:8443/1.0/operations/abc", Certificate: "-----BEGIN CERTIFICATE-----\nx\n-----END CERTIFICATE-----", Secrets: map[string]string{"control": "s3cr3t", "fs": "f5"}}
	if err := src.Validate(); err != nil {
		t.Errorf("a migration: %v", err)
	}
	src.Operation = "http://10.0.0.2/1.0/operations/abc"
	if err := src.Validate(); err == nil {
		t.Error("a migration over plain HTTP is allowed")
	}
}

// The panel names devices' classes, and tells graphics cards and bridges
// apart.
func TestPCIClasses(t *testing.T) {
	for class, want := range map[string]string{"0300": "VGA compatible controller", "0C03": "USB controller", "0280": "Network controller", "0390": "Display controller", "ff00": ""} {
		if got := PCIClassName(class); got != want {
			t.Errorf("PCIClassName(%s) = %q", class, got)
		}
	}
	if !(PCIDeviceFact{Class: "0302"}).GPU() || (PCIDeviceFact{Class: "0403"}).GPU() || !(PCIDeviceFact{Class: "0604"}).Bridge() {
		t.Error("device kinds")
	}
}

// What an instance made from a backup has beyond what Racksail sets is
// found, whatever it is: config that makes it privileged or gives it raw
// settings, values Racksail wouldn't set, and devices it wouldn't attach,
// such as the server's directories or another instance's volume.
func TestUnmanaged(t *testing.T) {
	in := Instance{
		Name: "web1", Type: InstanceContainer, Pool: "racksail", Owner: "vm_01k3web1",
		Config: map[string]string{
			"limits.cpu": "2", "security.nesting": "true", InstanceOwnerKey: "vm_01k3web1", "user.racksail.note": "kept",
			"volatile.eth0.hwaddr": "10:66:6a:00:00:01", "image.os": "Debian",
			"security.privileged": "true", "raw.lxc": "lxc.apparmor.profile=unconfined", "raw.idmap": "both 0 0",
			"security.idmap.isolated": "false", "linux.kernel_modules": "zfs", "limits.memory": "lots",
		},
		Devices: map[string]Device{
			"root":      {"type": "disk", "path": "/", "pool": "racksail", "size": "8GiB"},
			"nic-eth0":  {"type": "nic", "nictype": "bridged", "parent": "rsbr0", "name": "eth0"},
			"disk-data": {"type": "disk", "pool": "racksail", "source": "web1-data", "path": "/data"},
			"theirs":    {"type": "disk", "pool": "racksail", "source": "web1-db", "path": "/db"},
			"hostfs":    {"type": "disk", "source": "/", "path": "/mnt/host"},
			"kmsg":      {"type": "unix-char", "source": "/dev/kmsg"},
			"eth1":      {"type": "nic", "nictype": "physical", "parent": "eth0"},
			"tunnel":    {"type": "proxy", "listen": "tcp:0.0.0.0:2222", "connect": "tcp:127.0.0.1:22"},
		},
		Volumes: []VolumeSpec{{Name: "web1-data", Size: "4GiB"}},
	}
	keys, devices := Unmanaged(in)
	if want := []string{"limits.memory", "linux.kernel_modules", "raw.idmap", "raw.lxc", "security.idmap.isolated", "security.privileged"}; !slices.Equal(keys, want) {
		t.Errorf("keys = %v, want %v", keys, want)
	}
	if want := []string{"eth1", "hostfs", "kmsg", "theirs", "tunnel"}; !slices.Equal(devices, want) {
		t.Errorf("devices = %v, want %v", devices, want)
	}
	vm := Instance{Name: "w", Type: InstanceVM, Pool: "racksail", Config: map[string]string{"raw.qemu": "-device x", "security.nesting": "true", "limits.cpu": "0-1"},
		Devices: map[string]Device{"root": {"type": "disk", "path": "/", "pool": "racksail"}, "cd0": {"type": "disk", "source": "/srv/racksail/vms/isos/a.iso"}, "tpm": {"type": "tpm", "path": "/dev/tpm0"}}}
	if keys, devices := Unmanaged(vm); !slices.Equal(keys, []string{"raw.qemu", "security.nesting"}) || len(devices) != 0 {
		t.Errorf("a virtual machine = %v %v", keys, devices)
	}
	if !RootDisk(in.Devices, "racksail") || RootDisk(map[string]Device{"cd0": {"type": "disk", "source": "/srv/racksail/vms/isos/a.iso"}}, "racksail") || RootDisk(in.Devices, "other") {
		t.Error("root disks")
	}
	for idmap, want := range map[string]bool{
		"":   false,
		"[]": false,
		`[{"Isuid":true,"Isgid":false,"Hostid":1000000,"Nsid":0,"Maprange":1000000000},{"Isuid":false,"Isgid":true,"Hostid":1000000,"Nsid":0,"Maprange":1000000000}]`: false,
		`[{"Isuid":true,"Isgid":true,"Hostid":0,"Nsid":0,"Maprange":65536}]`:                                                                                          true,
		`[{"Isuid":true,"Isgid":true,"Hostid":-5,"Nsid":0,"Maprange":10}]`:                                                                                            true,
		`not json`: true,
	} {
		if got := RootMapped(idmap); got != want {
			t.Errorf("RootMapped(%s) = %v", idmap, got)
		}
	}
	if !IncusConfig("volatile.idmap.next") || !IncusConfig("image.os") || IncusConfig("raw.lxc") {
		t.Error("Incus's own config")
	}
}

// An instance made from a backup says so, and names nothing else.
func TestBackupSource(t *testing.T) {
	s := vmSpec()
	s.Source = InstanceSource{Type: "backup"}
	if err := s.Validate(); err != nil {
		t.Errorf("a virtual machine from a backup: %v", err)
	}
	s.Type, s.Config = InstanceContainer, map[string]string{"limits.cpu": "1"}
	if err := s.Validate(); err != nil {
		t.Errorf("a container from a backup: %v", err)
	}
	s.Source.Image = "debian/13"
	if err := s.Validate(); err == nil {
		t.Error("a backup that names an image is allowed")
	}
}
