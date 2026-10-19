package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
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
	if _, err := InstallPackages.Call(ctx, c, InstallPackagesInput{Packages: []system.PackageRequest{{Name: "incus"}, {Name: "qemu-system-x86"}, {Name: "qemu-utils"}, {Name: "ovmf"}}}, CallOptions{}); err != nil {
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
