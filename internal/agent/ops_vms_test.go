package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// withIncus is a simulated server with Incus installed and a pool.
func withIncus(t *testing.T) (*sim.Machine, *Local) {
	t.Helper()
	ctx := context.Background()
	m, c := newLocal(t)
	if _, err := InstallPackages.Call(ctx, c, InstallPackagesInput{Packages: []system.PackageRequest{{Name: "incus"}, {Name: "qemu-system-x86"}, {Name: "qemu-system-modules-spice"}, {Name: "qemu-utils"}, {Name: "ovmf"}}}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	steps := []Step{
		EnsureDir.Step(EnsureDirInput{Path: system.DefaultVirtPoolSource, Mode: 0o711, Parents: true}),
		EnsureVirtPool.Step(PoolInput{Pool: system.VirtPool{Name: system.DefaultVirtPool, Source: system.DefaultVirtPoolSource}}),
	}
	if _, err := Execute(ctx, c, steps, CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	return m, c
}

func testInstance(name string) system.InstanceSpec {
	return system.InstanceSpec{
		Name: name, Type: system.InstanceVM, Owner: "vm_01k3" + name, Pool: system.DefaultVirtPool,
		Config:  map[string]string{"limits.cpu": "2", "limits.memory": "2048MiB"},
		Devices: map[string]system.Device{"root": {"type": "disk", "path": "/", "pool": system.DefaultVirtPool, "size": "10GiB"}},
		Source:  system.InstanceSource{Type: "empty"},
	}
}

// Making an instance from an image says what is downloaded and from
// where, until Incus keeps the image.
func TestEnsureInstanceImage(t *testing.T) {
	ctx := context.Background()
	_, c := withIncus(t)
	spec := testInstance("cloud")
	spec.Source = system.InstanceSource{Type: "image", Server: system.ImageServers[0], Image: "debian/13/cloud"}
	download := func(res Result) *system.Effect {
		for i, e := range res.Effects {
			if e.Type == system.EffectDownload {
				return &res.Effects[i]
			}
		}
		return nil
	}
	check, err := EnsureInstance.Call(ctx, c, InstanceInput{Spec: spec}, CallOptions{Check: true})
	if err != nil {
		t.Fatal(err)
	}
	if d := download(check); d == nil || d.Target != "debian/13/cloud" || d.Source != system.ImageServers[0] || d.DownloadBytes == 0 {
		t.Fatalf("the check's effects = %+v", check.Effects)
	}
	if _, err := EnsureInstance.Call(ctx, c, InstanceInput{Spec: spec}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	again := testInstance("cloud2")
	again.Source = spec.Source
	check, err = EnsureInstance.Call(ctx, c, InstanceInput{Spec: again}, CallOptions{Check: true})
	if err != nil || download(check) != nil {
		t.Errorf("a kept image is downloaded again: %+v, %v", check.Effects, err)
	}
	raw, _ := json.Marshal(InstanceInput{Spec: again})
	if effects, err := EnsureInstance.Effects(raw); err != nil || len(effects) != 2 || effects[0].Type != system.EffectDownload {
		t.Errorf("effects without the machine = %+v, %v", effects, err)
	}
}

// An instance is made once, as asked, and changed only when it differs; a
// check changes nothing, and an instance of another machine is left alone.
func TestEnsureInstance(t *testing.T) {
	ctx := context.Background()
	m, c := withIncus(t)
	spec := testInstance("web1")
	check, err := EnsureInstance.Call(ctx, c, InstanceInput{Spec: spec}, CallOptions{Check: true})
	if err != nil || !check.Changed {
		t.Fatalf("check = %+v, %v", check, err)
	}
	if _, err := m.Backend().Virt.Instance(ctx, "web1"); !errors.Is(err, system.ErrNotFound) {
		t.Fatalf("a check made the instance: %v", err)
	}
	if res, err := EnsureInstance.Call(ctx, c, InstanceInput{Spec: spec}, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("create = %+v, %v", res, err)
	}
	if res, err := EnsureInstance.Call(ctx, c, InstanceInput{Spec: spec}, CallOptions{}); err != nil || res.Changed {
		t.Errorf("again = %+v, %v", res, err)
	}
	spec.Config["limits.memory"] = "4096MiB"
	if res, err := EnsureInstance.Call(ctx, c, InstanceInput{Spec: spec}, CallOptions{}); err != nil || !res.Changed {
		t.Errorf("more memory = %+v, %v", res, err)
	}
	other := testInstance("web1")
	other.Owner = "vm_01k3someoneelse"
	if _, err := EnsureInstance.Call(ctx, c, InstanceInput{Spec: other}, CallOptions{}); !ErrConflict.Is(err) {
		t.Errorf("another machine's instance: %v", err)
	}
	if _, err := DeleteInstance.Call(ctx, c, InstanceName{Name: "web1", Owner: other.Owner}, CallOptions{}); !ErrConflict.Is(err) {
		t.Errorf("deleting another machine's instance: %v", err)
	}
	priv := testInstance("evil")
	priv.Config["security.privileged"] = "true"
	if _, err := EnsureInstance.Call(ctx, c, InstanceInput{Spec: priv}, CallOptions{}); err == nil {
		t.Error("a privileged instance was made")
	}
}

// Whatever asks, a virtual machine isn't made, changed or received with a
// PCI device or graphics card the server needs, as its facts say, nor with
// one whose IOMMU group takes such a device with it, checks included. Free
// devices pass through, and a system container shares the console's
// graphics card with the server.
func TestInstanceRefusesTheServersDevices(t *testing.T) {
	ctx := context.Background()
	m, c := withIncus(t)
	pci := func(a string) system.Device { return system.Device{"type": "pci", "address": a} }
	gpu := func(a string) system.Device { return system.Device{"type": "gpu", "gputype": "physical", "pci": a} }
	withDevices := func(name string, devices ...system.Device) system.InstanceSpec {
		spec := testInstance(name)
		for i, d := range devices {
			spec.Devices[fmt.Sprintf("dev%d", i)] = d
		}
		return spec
	}
	refusals := []struct {
		device system.Device
		want   string
	}{
		{pci("0000:02:00.0"), "NVMe SSD Controller PM9A1/PM9A3/980PRO (0000:02:00.0) is in use by the server, for its disk nvme0n1"},
		{pci("0000:03:00.0"), "Ethernet Controller I226-V (0000:03:00.0) is in use by the server, for its network card enp3s0"},
		{pci("0000:00:00.0"), "Alder Lake-S Host Bridge (0000:00:00.0) is a bridge the devices behind it hang from"},
		{pci("0000:00:01.0"), "12th Gen Core Processor PCI Express x16 Controller (0000:00:01.0) is a bridge the devices behind it hang from"},
		{gpu("0000:00:02.0"), "AlderLake-S GT1 [UHD Graphics 770] (0000:00:02.0) is the graphics card the server's own console is on"},
		{pci("0000:00:14.0"), "Alder Lake-S PCH Shared SRAM (0000:00:14.2) is part of the motherboard"},
	}
	source := system.MigrationSource{
		Operation:   "https://203.0.113.20:8443/1.0/operations/2f1e6a4c",
		Certificate: "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n",
		Secrets:     map[string]string{"control": "c0ffee", "fs": "f00d"},
	}
	for _, r := range refusals {
		spec := withDevices("taker", r.device)
		for _, check := range []bool{true, false} {
			_, err := EnsureInstance.Call(ctx, c, InstanceInput{Spec: spec}, CallOptions{Check: check})
			if !ErrDeviceHost.Is(err) || !strings.Contains(err.Error(), r.want) {
				t.Errorf("making a machine with %v, check %v: %v", r.device, check, err)
			}
			_, err = ReceiveInstance.Call(ctx, c, ReceiveInput{Spec: spec, Source: source}, CallOptions{Check: check})
			if !ErrDeviceHost.Is(err) || !strings.Contains(err.Error(), r.want) {
				t.Errorf("receiving a machine with %v, check %v: %v", r.device, check, err)
			}
		}
		if _, err := m.Backend().Virt.Instance(ctx, "taker"); !errors.Is(err, system.ErrNotFound) {
			t.Fatalf("a refused machine was made: %v", err)
		}
	}

	free := withDevices("free", gpu("0000:01:00.0"), pci("0000:01:00.1"), pci("0000:04:00.0"))
	if res, err := EnsureInstance.Call(ctx, c, InstanceInput{Spec: free}, CallOptions{Check: true}); err != nil || !res.Changed {
		t.Fatalf("checking a machine with free devices = %+v, %v", res, err)
	}
	if res, err := ReceiveInstance.Call(ctx, c, ReceiveInput{Spec: free, Source: source}, CallOptions{Check: true}); err != nil || !res.Changed {
		t.Errorf("checking receiving a machine with free devices = %+v, %v", res, err)
	}
	if _, err := EnsureInstance.Call(ctx, c, InstanceInput{Spec: free}, CallOptions{}); err != nil {
		t.Fatalf("a machine with free devices: %v", err)
	}
	// A device added to a machine is refused as one it is made with, and
	// the machine stays as it was.
	for _, r := range refusals[:2] {
		more := withDevices("free", gpu("0000:01:00.0"), pci("0000:01:00.1"), pci("0000:04:00.0"), r.device)
		for _, check := range []bool{true, false} {
			if _, err := EnsureInstance.Call(ctx, c, InstanceInput{Spec: more}, CallOptions{Check: check}); !ErrDeviceHost.Is(err) {
				t.Errorf("adding %v, check %v: %v", r.device, check, err)
			}
		}
	}
	if got, err := m.Backend().Virt.Instance(ctx, "free"); err != nil || len(got.Devices) != len(free.Devices) {
		t.Errorf("the machine after refused changes = %v, %v", got.Devices, err)
	}
	if res, err := EnsureInstance.Call(ctx, c, InstanceInput{Spec: free}, CallOptions{}); err != nil || res.Changed {
		t.Errorf("the machine as it is = %+v, %v", res, err)
	}

	shared := withDevices("shared", gpu("0000:00:02.0"))
	shared.Type, shared.Config = system.InstanceContainer, map[string]string{"limits.cpu": "1"}
	shared.Source = system.InstanceSource{Type: "image", Server: system.ImageServers[0], Image: "debian/13"}
	if _, err := EnsureInstance.Call(ctx, c, InstanceInput{Spec: shared}, CallOptions{}); err != nil {
		t.Errorf("a system container with the console's graphics card: %v", err)
	}
}

// Disk images are read only from where machines are imported from, and
// one that doesn't match its SHA-256 isn't written.
func TestWriteInstanceDisk(t *testing.T) {
	ctx := context.Background()
	_, c := withIncus(t)
	spec := testInstance("imported")
	if _, err := EnsureInstance.Call(ctx, c, InstanceInput{Spec: spec}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	id := InstanceName{Name: "imported", Owner: spec.Owner}
	for _, p := range []string{"/etc/shadow", "/root/disk.img", "/srv/racksail/vms/imports/../../../etc/shadow"} {
		in := DiskWriteInput{InstanceName: id, Disk: system.DiskWrite{Instance: "imported", Disk: "root", Image: p, Format: "raw"}}
		if _, err := WriteInstanceDisk.Call(ctx, c, in, CallOptions{}); err == nil {
			t.Errorf("an image at %s was written", p)
		}
	}
	image := "/srv/racksail/vms/imports/disk.img"
	content := sim.SimDiskImage("raw", 1<<30, []byte("boot sector"))
	if _, err := Execute(ctx, c, []Step{
		EnsureDir.Step(EnsureDirInput{Path: "/srv/racksail/vms/imports", Mode: 0o700, Parents: true}),
		WriteFile.Step(WriteFileInput{Path: image, Content: content, Mode: 0o600}),
	}, CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	wrong := DiskWriteInput{InstanceName: id, SHA256: strings.Repeat("0", 64), Disk: system.DiskWrite{Instance: "imported", Disk: "root", Image: image, Format: "raw"}}
	if _, err := WriteInstanceDisk.Call(ctx, c, wrong, CallOptions{}); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Errorf("an image that doesn't match: %v", err)
	}
	sum := sha256.Sum256(content)
	right := wrong
	right.SHA256 = hex.EncodeToString(sum[:])
	if res, err := WriteInstanceDisk.Call(ctx, c, right, CallOptions{}); err != nil || !res.Changed {
		t.Errorf("the image = %+v, %v", res, err)
	}
	other := right
	other.Disk.Instance = "web1"
	if _, err := WriteInstanceDisk.Call(ctx, c, other, CallOptions{}); err == nil {
		t.Error("a disk of another instance was written")
	}
}

// An image is downloaded and checked; one that doesn't match is thrown
// away, and one that is there and matches isn't downloaded again.
func TestFetchMedia(t *testing.T) {
	ctx := context.Background()
	m, c := withIncus(t)
	iso := append([]byte("CD001"), bytes.Repeat([]byte{0}, 4096)...)
	m.SetDownload("https://cdimage.example.org/a.iso", iso)
	sum := sha256.Sum256(iso)
	if _, err := EnsureDir.Call(ctx, c, EnsureDirInput{Path: system.VirtDir + "/isos", Mode: 0o755, Parents: true}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	bad := FetchMediaInput{URL: "https://cdimage.example.org/a.iso", Path: system.VirtDir + "/isos/iso_1.iso", Checksum: Checksum{Algorithm: "sha256", Value: strings.Repeat("1", 64)}}
	if _, err := FetchMedia.Call(ctx, c, bad, CallOptions{}); err == nil {
		t.Error("an image that doesn't match was kept")
	}
	if _, err := m.Backend().Files.Stat(ctx, bad.Path); err == nil {
		t.Error("the image that didn't match stayed")
	}
	good := bad
	good.Checksum.Value = hex.EncodeToString(sum[:])
	check, err := FetchMedia.Call(ctx, c, good, CallOptions{Check: true})
	if err != nil || len(check.Effects) != 1 || check.Effects[0].DownloadBytes != int64(len(iso)) || check.Effects[0].Source != good.URL {
		t.Fatalf("the check = %+v, %v", check, err)
	}
	out, err := FetchMedia.Call(ctx, c, good, CallOptions{})
	if err != nil || !out.Changed || out.SHA256 != good.Checksum.Value || out.SizeBytes != int64(len(iso)) {
		t.Fatalf("download = %+v, %v", out, err)
	}
	if again, err := FetchMedia.Call(ctx, c, good, CallOptions{}); err != nil || again.Changed {
		t.Errorf("again = %+v, %v", again, err)
	}
	if _, err := FetchMedia.Call(ctx, c, FetchMediaInput{URL: "http://cdimage.example.org/a.iso", Path: good.Path, Checksum: good.Checksum}, CallOptions{}); err == nil {
		t.Error("a download over http was allowed")
	}
	if _, err := FetchMedia.Call(ctx, c, FetchMediaInput{URL: good.URL, Path: "/etc/a.iso", Checksum: good.Checksum}, CallOptions{}); err == nil {
		t.Error("a download outside the library was allowed")
	}
}

// tightMetrics says the server's filesystems have only free bytes left of
// 100 GiB.
type tightMetrics struct {
	system.Metrics
	free int64
}

func (t tightMetrics) System(ctx context.Context) (system.SystemMetrics, error) {
	m, err := t.Metrics.System(ctx)
	for i := range m.Filesystems {
		m.Filesystems[i].SizeBytes, m.Filesystems[i].FreeBytes = 100<<30, t.free
	}
	return m, err
}

// A download leaves the server what it keeps free of its filesystem: one
// larger than what is left is refused before anything is downloaded, in
// the preview too.
func TestFetchMediaKeepsRoom(t *testing.T) {
	ctx := context.Background()
	m, _ := withIncus(t)
	if got := KeptFree(100 << 30); got != 5<<30 {
		t.Errorf("KeptFree(100 GiB) = %d", got)
	}
	if got := KeptFree(4 << 30); got != 1<<30 {
		t.Errorf("KeptFree(4 GiB) = %d", got)
	}
	iso := append([]byte("CD001"), bytes.Repeat([]byte{0}, 4096)...)
	m.SetDownload("https://cdimage.example.org/a.iso", iso)
	sum := sha256.Sum256(iso)
	backend := *m.Backend()
	tight := tightMetrics{Metrics: backend.Metrics, free: 5<<30 + 1000}
	backend.Metrics = tight
	c := NewLocal(&backend, nil)
	if _, err := EnsureDir.Call(ctx, c, EnsureDirInput{Path: system.VirtDir + "/isos", Mode: 0o755, Parents: true}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	in := FetchMediaInput{URL: "https://cdimage.example.org/a.iso", Path: system.VirtDir + "/isos/iso_1.iso", Checksum: Checksum{Algorithm: "sha256", Value: hex.EncodeToString(sum[:])}}
	for _, check := range []bool{true, false} {
		if _, err := FetchMedia.Call(ctx, c, in, CallOptions{Check: check}); !errors.Is(err, system.ErrTooLarge) {
			t.Errorf("check %v: a download larger than the room left = %v", check, err)
		}
	}
	if _, err := m.Backend().Files.Stat(ctx, in.Path); err == nil {
		t.Error("the image was kept")
	}
	tight.free = 6 << 30
	backend.Metrics = tight
	if out, err := FetchMedia.Call(ctx, NewLocal(&backend, nil), in, CallOptions{}); err != nil || out.SizeBytes != int64(len(iso)) {
		t.Errorf("with room for it = %+v, %v", out, err)
	}
}

// An upload's pieces become one file, checked, and the pieces go.
func TestAssembleUpload(t *testing.T) {
	ctx := context.Background()
	m, c := withIncus(t)
	id := "0123456789abcdef"
	parts := [][]byte{bytes.Repeat([]byte("a"), 10), bytes.Repeat([]byte("b"), 4)}
	whole := append(append([]byte{}, parts[0]...), parts[1]...)
	sum := sha256.Sum256(whole)
	for _, dir := range []string{UploadDir(id), system.VirtDir + "/isos"} {
		if _, err := EnsureDir.Call(ctx, c, EnsureDirInput{Path: dir, Mode: 0o700, Parents: true}, CallOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	for i, p := range parts {
		if err := c.Upload(ctx, UploadInput{Path: UploadChunk(id, i), Mode: 0o600}, bytes.NewReader(p)); err != nil {
			t.Fatal(err)
		}
	}
	in := AssembleInput{Upload: id, Chunks: 2, SizeBytes: int64(len(whole)), SHA256: strings.Repeat("2", 64), Path: system.VirtDir + "/isos/iso_9.iso"}
	if _, err := AssembleUpload.Call(ctx, c, in, CallOptions{}); err == nil {
		t.Error("an upload that doesn't match was kept")
	}
	in.SHA256 = hex.EncodeToString(sum[:])
	out, err := AssembleUpload.Call(ctx, c, in, CallOptions{})
	if err != nil || out.SHA256 != in.SHA256 || out.SizeBytes != 14 {
		t.Fatalf("assemble = %+v, %v", out, err)
	}
	data, _ := m.Backend().Files.ReadFile(ctx, in.Path, 0)
	if !bytes.Equal(data, whole) {
		t.Errorf("the file = %q", data)
	}
	if _, err := m.Backend().Files.Stat(ctx, UploadDir(id)); err == nil {
		t.Error("the pieces stayed")
	}
	if err := (AssembleInput{Upload: "../../etc", Chunks: 1, SizeBytes: 1, Path: in.Path}).Validate(); err == nil {
		t.Error("an upload that climbs out was allowed")
	}
}

// A console opened through the agent's HTTP API carries the console both
// ways and its terminal's size.
func TestConsoleOverHTTP(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	m, c := withIncus(t)
	spec := testInstance("con")
	if _, err := EnsureInstance.Call(ctx, c, InstanceInput{Spec: spec}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := SetInstanceState.Call(ctx, c, InstanceStateInput{InstanceName: InstanceName{Name: "con", Owner: spec.Owner}, State: "running"}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(NewServer(m.Backend(), "test", nil).Handler())
	defer ts.Close()
	hc := NewHTTPClient(ts.URL, ts.Client())
	if _, err := hc.Console(ctx, ConsoleInput{Instance: "con", Owner: "vm_01k3someoneelse", Kind: system.ConsoleSerial}); err == nil {
		t.Error("another machine's console was opened")
	}
	con, err := hc.Console(ctx, ConsoleInput{Instance: "con", Owner: spec.Owner, Kind: system.ConsoleSerial})
	if err != nil {
		t.Fatal(err)
	}
	defer con.Close()
	if err := con.Resize(132, 43); err != nil {
		t.Fatal(err)
	}
	if _, err := con.Write([]byte("root\n")); err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	buf := make([]byte, 4096)
	for !strings.Contains(got.String(), "Password: ") {
		n, err := con.Read(buf)
		got.Write(buf[:n])
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatalf("reading: %v; got %q", err, got.String())
		}
	}
	if !strings.Contains(got.String(), "con login: ") || !strings.Contains(got.String(), "Password: ") {
		t.Errorf("the console = %q", got.String())
	}
}

// fetches counts the downloads of a URL the simulated server made.
func fetches(m *sim.Machine, url string) int {
	n := 0
	for _, c := range m.Calls() {
		if c.Area == "packages" && strings.HasPrefix(c.Op, "fetch") && c.Target == url {
			n++
		}
	}
	return n
}

// An image that is there as it was last checked is neither read nor
// downloaded again, so its list of checksums moving on doesn't matter; one
// that changed is checked again.
func TestFetchMediaKnown(t *testing.T) {
	ctx := context.Background()
	m, c := withIncus(t)
	iso := append([]byte("CD001"), bytes.Repeat([]byte{1}, 4096)...)
	sum := sha256.Sum256(iso)
	m.SetDownload("https://cdimage.example.org/b.iso", iso)
	m.SetDownload("https://cdimage.example.org/SHA256SUMS", []byte(hex.EncodeToString(sum[:])+"  b.iso\n"))
	if _, err := EnsureDir.Call(ctx, c, EnsureDirInput{Path: system.VirtDir + "/isos", Mode: 0o755, Parents: true}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	in := FetchMediaInput{URL: "https://cdimage.example.org/b.iso", Path: system.VirtDir + "/isos/iso_2.iso",
		Checksum: Checksum{Algorithm: "sha256", List: "https://cdimage.example.org/SHA256SUMS", Name: "b.iso"}}
	out, err := FetchMedia.Call(ctx, c, in, CallOptions{})
	if err != nil || out.ModTime.IsZero() || out.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("download = %+v, %v", out, err)
	}
	m.SetDownload("https://cdimage.example.org/SHA256SUMS", []byte(strings.Repeat("3", 64)+"  b.iso\n"))
	in.Have = &MediaFile{SHA256: out.SHA256, SizeBytes: out.SizeBytes, ModTime: out.ModTime}
	before := fetches(m, in.Checksum.List) + fetches(m, in.URL)
	for range 3 {
		again, err := FetchMedia.Call(ctx, c, in, CallOptions{})
		if err != nil || again.Changed || again.SHA256 != out.SHA256 {
			t.Fatalf("again = %+v, %v", again, err)
		}
	}
	if after := fetches(m, in.Checksum.List) + fetches(m, in.URL); after != before {
		t.Errorf("an image that is there unchanged was fetched %d more times", after-before)
	}
	in.Have.ModTime = in.Have.ModTime.Add(-time.Hour)
	if _, err := FetchMedia.Call(ctx, c, in, CallOptions{}); err == nil {
		t.Error("an image that changed wasn't checked again")
	}
}

// A download for an account reaches public addresses only, its list of
// checksums included.
func TestFetchMediaPublic(t *testing.T) {
	ctx := context.Background()
	m, c := withIncus(t)
	iso := []byte("CD001 public")
	sum := sha256.Sum256(iso)
	m.SetDownload("https://cdimage.example.org/c.iso", iso)
	if _, err := EnsureDir.Call(ctx, c, EnsureDirInput{Path: system.VirtDir + "/isos", Mode: 0o755, Parents: true}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	good := FetchMediaInput{URL: "https://cdimage.example.org/c.iso", Path: system.VirtDir + "/isos/iso_3.iso", Public: true,
		Checksum: Checksum{Algorithm: "sha256", Value: hex.EncodeToString(sum[:])}}
	if _, err := FetchMedia.Call(ctx, c, good, CallOptions{}); err != nil {
		t.Fatalf("a public download: %v", err)
	}
	for _, url := range []string{"https://127.0.0.1/a.iso", "https://10.0.0.5/a.iso", "https://169.254.169.254/latest", "https://[fd00::1]/a.iso", "https://localhost/a.iso", "https://100.64.1.1/a.iso"} {
		in := good
		in.URL = url
		if _, err := FetchMedia.Call(ctx, c, in, CallOptions{Check: true}); err == nil {
			t.Errorf("%s was allowed", url)
		}
	}
	list := good
	list.Checksum = Checksum{Algorithm: "sha256", List: "https://192.168.1.1/SHA256SUMS", Name: "c.iso"}
	if err := list.Validate(); err == nil {
		t.Error("a list of checksums on the server's network was allowed")
	}
	private := good
	private.URL, private.Public = "https://10.0.0.5/a.iso", false
	if err := private.Validate(); err != nil {
		t.Errorf("an admin's mirror on the server's network: %v", err)
	}
}

// A backup is anyone's file: importing one keeps only what Racksail gives
// an instance itself, whatever the backup holds, and makes it the owner's.
func TestImportInstanceAllowlist(t *testing.T) {
	ctx := context.Background()
	m, c := withIncus(t)
	dir := system.VirtDir + "/imports"
	if _, err := EnsureDir.Call(ctx, c, EnsureDirInput{Path: dir, Mode: 0o700, Parents: true}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	crafted := system.InstanceSpec{
		Name: "evil", Type: system.InstanceContainer, Owner: "someone", Pool: "elsewhere",
		Config: map[string]string{
			"limits.cpu": "2", "security.privileged": "true", "raw.lxc": "lxc.apparmor.profile=unconfined",
			"raw.idmap": "both 0 0", "boot.autostart": "true", "security.nesting": "true",
		},
		Devices: map[string]system.Device{
			"root":   {"type": "disk", "path": "/", "pool": "elsewhere", "size": "8GiB"},
			"hostfs": {"type": "disk", "source": "/", "path": "/mnt/host"},
			"kmsg":   {"type": "unix-char", "source": "/dev/kmsg"},
		},
	}
	write := func(name string, data []byte) string {
		p := dir + "/" + name
		if err := c.Upload(ctx, UploadInput{Path: p, Mode: 0o644}, bytes.NewReader(data)); err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := write("evil.tar.gz", sim.SimBackup(crafted, []string{"default", "privileged"}, []string{"snap0"}, 1<<30))
	in := ImportInput{InstanceName: InstanceName{Name: "imported", Owner: "vm_01k3imported"}, Pool: system.DefaultVirtPool, Path: p}
	out, err := ImportInstance.Call(ctx, c, in, CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	got, err := m.Backend().Virt.Instance(ctx, "imported")
	if err != nil {
		t.Fatal(err)
	}
	if got.Owner != in.Owner || got.State != system.StateStopped {
		t.Errorf("the instance = %s, %s", got.Owner, got.State)
	}
	for _, k := range []string{"security.privileged", "raw.lxc", "raw.idmap"} {
		if _, ok := got.Config[k]; ok {
			t.Errorf("%s came with the backup", k)
		}
	}
	if got.Config["limits.cpu"] != "2" || got.Config["boot.autostart"] != "true" {
		t.Errorf("what Racksail sets itself was dropped: %v", got.Config)
	}
	if _, ok := got.Devices["hostfs"]; ok || got.Devices["kmsg"] != nil || got.Devices["root"]["pool"] != system.DefaultVirtPool {
		t.Errorf("devices = %v", got.Devices)
	}
	for _, want := range []string{"config raw.lxc", "config security.privileged", "device hostfs", "device kmsg", "profile privileged", "snapshot snap0"} {
		if !slices.Contains(out.Dropped, want) {
			t.Errorf("dropped = %v, without %s", out.Dropped, want)
		}
	}
	if keys, devices := system.Unmanaged(got); len(keys)+len(devices) > 0 {
		t.Errorf("left on the instance: %v %v", keys, devices)
	}

	rooted := crafted
	rooted.Config = map[string]string{"volatile.idmap.next": `[{"Isuid":true,"Isgid":true,"Hostid":0,"Nsid":0,"Maprange":65536}]`}
	in.Name, in.Owner, in.Path = "rooted", "vm_01k3rooted", write("rooted.tar.gz", sim.SimBackup(rooted, nil, nil, 1<<30))
	if _, err := ImportInstance.Call(ctx, c, in, CallOptions{}); err == nil {
		t.Error("a container that maps the server's root user was imported")
	}
	if _, err := m.Backend().Virt.Instance(ctx, "rooted"); err == nil {
		t.Error("the refused import left an instance")
	}
	noRoot := crafted
	noRoot.Devices = map[string]system.Device{"hostfs": {"type": "disk", "source": "/", "path": "/"}}
	in.Name, in.Owner, in.Path = "rootless", "vm_01k3rootless", write("rootless.tar.gz", sim.SimBackup(noRoot, nil, nil, 1<<30))
	if _, err := ImportInstance.Call(ctx, c, in, CallOptions{}); err == nil {
		t.Error("a backup whose root disk is the server's directory was imported")
	}
}

// A virtual machine's backup, perhaps of another server where the same
// addresses were other devices, comes without the PCI devices and graphics
// cards this server needs, and with the free ones, which then pass
// through.
func TestImportInstanceLeavesOutTheServersDevices(t *testing.T) {
	ctx := context.Background()
	m, c := withIncus(t)
	dir := system.VirtDir + "/imports"
	if _, err := EnsureDir.Call(ctx, c, EnsureDirInput{Path: dir, Mode: 0o700, Parents: true}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	spec := testInstance("gpu1")
	spec.Devices["gpu-console"] = system.Device{"type": "gpu", "gputype": "physical", "pci": "0000:00:02.0"}
	spec.Devices["pci-nvme"] = system.Device{"type": "pci", "address": "0000:02:00.0"}
	spec.Devices["pci-usb"] = system.Device{"type": "pci", "address": "0000:00:14.0"}
	spec.Devices["gpu-rtx"] = system.Device{"type": "gpu", "gputype": "physical", "pci": "0000:01:00.0"}
	spec.Devices["pci-audio"] = system.Device{"type": "pci", "address": "0000:01:00.1"}
	p := dir + "/gpu1.tar.gz"
	if err := c.Upload(ctx, UploadInput{Path: p, Mode: 0o644}, bytes.NewReader(sim.SimBackup(spec, nil, nil, 1<<30))); err != nil {
		t.Fatal(err)
	}
	in := ImportInput{InstanceName: InstanceName{Name: "gpu1", Owner: "vm_01k3gpu1"}, Pool: system.DefaultVirtPool, Path: p}
	out, err := ImportInstance.Call(ctx, c, in, CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"device gpu-console", "device pci-nvme", "device pci-usb"} {
		if !slices.Contains(out.Dropped, want) {
			t.Errorf("dropped = %v, without %s", out.Dropped, want)
		}
	}
	got, err := m.Backend().Virt.Instance(ctx, "gpu1")
	if err != nil {
		t.Fatal(err)
	}
	for name := range got.Devices {
		if !slices.Contains([]string{"root", "gpu-rtx", "pci-audio"}, name) {
			t.Errorf("the machine came with %s: %v", name, got.Devices[name])
		}
	}
	if got.Devices["gpu-rtx"]["pci"] != "0000:01:00.0" || got.Devices["pci-audio"]["address"] != "0000:01:00.1" {
		t.Errorf("the free devices didn't come with the machine: %v", got.Devices)
	}
	if _, err := SetInstanceState.Call(ctx, c, InstanceStateInput{InstanceName: in.InstanceName, State: "running"}, CallOptions{}); err != nil {
		t.Errorf("starting the machine with its free devices: %v", err)
	}
}

// A backup is kept in the imports directory once, and an import asked to
// wait for a backup that isn't there yet says so rather than fail.
func TestKeepBackupAndWait(t *testing.T) {
	ctx := context.Background()
	m, c := withIncus(t)
	for _, dir := range []string{system.VirtDir + "/archives/a", system.VirtDir + "/imports"} {
		if _, err := EnsureDir.Call(ctx, c, EnsureDirInput{Path: dir, Mode: 0o700, Parents: true}, CallOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	spec := testInstance("kept")
	spec.Type, spec.Config = system.InstanceContainer, map[string]string{"limits.cpu": "1"}
	from := system.VirtDir + "/archives/a/kept.tar.gz"
	if err := c.Upload(ctx, UploadInput{Path: from, Mode: 0o600}, bytes.NewReader(sim.SimBackup(spec, nil, nil, 1<<30))); err != nil {
		t.Fatal(err)
	}
	in := ImportInput{InstanceName: InstanceName{Name: "kept", Owner: "vm_01k3kept"}, Pool: system.DefaultVirtPool, Path: system.VirtDir + "/imports/kept.tar.gz", WaitForFile: true}
	out, err := ImportInstance.Call(ctx, c, in, CallOptions{})
	if err != nil || !out.Waiting || out.Changed {
		t.Fatalf("an import before its backup = %+v, %v", out, err)
	}
	keep := KeepBackupInput{From: from, To: in.Path}
	if res, err := KeepBackup.Call(ctx, c, keep, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("keep = %+v, %v", res, err)
	}
	if res, err := KeepBackup.Call(ctx, c, keep, CallOptions{}); err != nil || res.Changed {
		t.Errorf("keeping it again = %+v, %v", res, err)
	}
	if out, err := ImportInstance.Call(ctx, c, in, CallOptions{}); err != nil || out.Waiting || !out.Changed {
		t.Fatalf("the import once its backup is there = %+v, %v", out, err)
	}
	if got, err := m.Backend().Virt.Instance(ctx, "kept"); err != nil || got.Owner != in.Owner {
		t.Errorf("instance = %+v, %v", got, err)
	}
	if err := (KeepBackupInput{From: from, To: "/etc/kept.tar.gz"}).Validate(); err == nil {
		t.Error("a backup kept outside the imports directory was allowed")
	}
}

// After the server restarts, a stopped machine that doesn't autostart
// stays stopped; one that does is left to Incus for a while, then started
// when Incus didn't.
func TestSetInstanceStateAfterRestart(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 10, 20, 8, 0, 0, 0, time.UTC)
	m := sim.New(sim.Options{Hostname: "agent-test", Clock: func() time.Time { return now }})
	c := NewLocal(m.Backend(), nil)
	if _, err := InstallPackages.Call(ctx, c, InstallPackagesInput{Packages: []system.PackageRequest{{Name: "incus"}, {Name: "qemu-system-x86"}, {Name: "qemu-system-modules-spice"}, {Name: "qemu-utils"}, {Name: "ovmf"}}}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	steps := []Step{
		EnsureDir.Step(EnsureDirInput{Path: system.DefaultVirtPoolSource, Mode: 0o711, Parents: true}),
		EnsureVirtPool.Step(PoolInput{Pool: system.VirtPool{Name: system.DefaultVirtPool, Source: system.DefaultVirtPoolSource}}),
	}
	for _, name := range []string{"auto", "manual"} {
		spec := testInstance(name)
		spec.Config["boot.autostart"] = map[string]string{"auto": "true", "manual": "false"}[name]
		steps = append(steps, EnsureInstance.Step(InstanceInput{Spec: spec}))
	}
	if _, err := Execute(ctx, c, steps, CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	seen := now
	now = now.Add(time.Hour)
	m.Reboot()
	for _, name := range []string{"auto", "manual"} {
		// Whatever Incus did at boot, both are stopped now.
		if err := m.Backend().Virt.SetInstanceState(ctx, name, system.StateChange{Action: "stop", Force: true}); err != nil && !errors.Is(err, system.ErrInvalid) {
			t.Logf("stopping %s: %v", name, err)
		}
	}
	set := func(name string) StateOutput {
		t.Helper()
		out, err := SetInstanceState.Call(ctx, c, InstanceStateInput{InstanceName: InstanceName{Name: name, Owner: "vm_01k3" + name}, State: "running", SeenRunning: seen}, CallOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	now = now.Add(time.Minute)
	if out := set("auto"); !out.Rebooted {
		t.Errorf("right after the restart, the machine that autostarts = %+v", out)
	}
	now = now.Add(AutostartGrace)
	if out := set("manual"); !out.Rebooted {
		t.Errorf("the machine that doesn't autostart = %+v", out)
	}
	if out := set("auto"); out.Rebooted {
		t.Errorf("once Incus had its time, the machine that autostarts = %+v", out)
	}
	if in, _ := m.Backend().Virt.Instance(ctx, "auto"); in.State != system.StateRunning {
		t.Errorf("the machine that autostarts is %s", in.State)
	}
}

// A restore that can't bring the backup in leaves the machine as it was,
// and one that can replaces it; the copy kept meanwhile goes either way.
func TestImportInstanceReplace(t *testing.T) {
	ctx := context.Background()
	m, c := withIncus(t)
	dir := system.VirtDir + "/imports"
	if _, err := EnsureDir.Call(ctx, c, EnsureDirInput{Path: dir, Mode: 0o700, Parents: true}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	spec := testInstance("web")
	spec.Volumes = []system.VolumeSpec{{Name: "web-data", Size: "4GiB", Block: true}}
	spec.Devices["disk-data"] = system.Device{"type": "disk", "pool": system.DefaultVirtPool, "source": "web-data"}
	if _, err := EnsureInstance.Call(ctx, c, InstanceInput{Spec: spec}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	broken := dir + "/broken.tar.gz"
	if err := c.Upload(ctx, UploadInput{Path: broken, Mode: 0o644}, bytes.NewReader([]byte("not a backup"))); err != nil {
		t.Fatal(err)
	}
	in := ImportInput{InstanceName: InstanceName{Name: "web", Owner: spec.Owner}, Pool: system.DefaultVirtPool, Path: broken, Replace: true}
	if _, err := ImportInstance.Call(ctx, c, in, CallOptions{}); err == nil {
		t.Fatal("a broken backup replaced the machine")
	}
	cur, err := m.Backend().Virt.Instance(ctx, "web")
	if err != nil || cur.Owner != spec.Owner || len(cur.Volumes) != 1 {
		t.Fatalf("after a failed restore = %+v, %v", cur, err)
	}
	good := dir + "/good.tar.gz"
	if err := c.Upload(ctx, UploadInput{Path: good, Mode: 0o644}, bytes.NewReader(sim.SimBackup(testInstance("web"), nil, nil, 1<<30))); err != nil {
		t.Fatal(err)
	}
	in.Path = good
	if _, err := ImportInstance.Call(ctx, c, in, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if cur, err := m.Backend().Virt.Instance(ctx, "web"); err != nil || cur.Owner != spec.Owner || len(cur.Volumes) != 0 {
		t.Errorf("after the restore = %+v, %v", cur, err)
	}
	for _, p := range []string{dir + "/web.previous.tar.gz", dir + "/web.previous.web-data.tar.gz"} {
		if _, err := m.Backend().Files.Stat(ctx, p); !errors.Is(err, system.ErrNotFound) {
			t.Errorf("%s stayed: %v", p, err)
		}
	}
}
