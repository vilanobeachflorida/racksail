package vms

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

func (te *testEnv) iso(t *testing.T, s ISOSpec) *store.Object[ISOSpec, ISOStatus] {
	t.Helper()
	id := store.NewID("iso")
	te.MustApply(t, changeset.Request{Title: "Add " + s.Name, Changes: []changeset.Change{
		{Op: changeset.OpCreate, Kind: ISO.Name(), ID: id, Scope: store.ServerScope(), Spec: spec(t, s)},
	}})
	obj, err := ISO.Get(ctx, te.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	return obj
}

func debianISO() ISOSpec {
	return ISOSpec{
		Name: "debian-13.1.0-amd64-netinst.iso", OS: "linux",
		Source: ISOSource{Type: "url", URL: SampleISO, Checksum: &ISOChecksum{Algorithm: "sha256", List: SampleISOChecksums}},
	}
}

// An image is downloaded and checked against the list of checksums beside
// it, and machines boot from it; one that doesn't match is refused, and
// one in a CD drive stays.
func TestISOLibrary(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	iso := te.iso(t, debianISO())
	if iso.Status.Phase != store.PhaseReady || iso.Status.Path != isoPath(iso.ID) || iso.Status.SizeBytes == 0 || len(iso.Status.SHA256) != 64 {
		t.Fatalf("status = %+v", iso.Status)
	}
	data, err := te.Machine.Backend().Files.ReadFile(ctx, iso.Status.Path, 0)
	if err != nil || !bytes.Contains(data, []byte("CD001")) {
		t.Fatalf("the image = %d bytes, %v", len(data), err)
	}

	bad := debianISO()
	bad.Name = "tampered.iso"
	bad.Source.Checksum = &ISOChecksum{Algorithm: "sha256", Value: strings.Repeat("0", 64)}
	cs, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: ISO.Name(), Scope: store.ServerScope(), Spec: spec(t, bad)}}})
	if err != nil || cs.State != changeset.StateFailed || !strings.Contains(cs.Error, "doesn't match its checksum") {
		t.Errorf("a download that doesn't match: %v %+v", err, cs)
	}
	te.Settle(t)

	s := debian("installer")
	s.Source = Source{Type: "empty"}
	s.Media = []Media{{ISO: iso.ID, Boot: true}}
	obj := te.create(t, s)
	in := instance(t, te.Machine, "installer")
	if in.Devices["cd0"]["source"] != iso.Status.Path || in.Devices["cd0"]["boot.priority"] != "10" {
		t.Errorf("devices = %v", in.Devices)
	}
	if _, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: ISO.Name(), ID: iso.ID}}}); !ErrISOInUse.Is(err) {
		t.Errorf("deleting an image in a CD drive: %v", err)
	}
	s.Media = nil
	te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Machine.Name(), ID: obj.ID, Spec: spec(t, s)}}})
	te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: ISO.Name(), ID: iso.ID}}})
	if _, err := te.Machine.Backend().Files.Stat(ctx, isoPath(iso.ID)); err == nil {
		t.Error("the image stayed after it was deleted")
	}
}

// An image uploaded in pieces is put together and checked when its
// resource is applied, and the pieces go.
func TestISOUpload(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	content := bytes.Repeat([]byte("racksail"), (uploadChunkBytes*2+1000)/8)
	sum := sha256.Sum256(content)
	id := "0123456789abcdef01234567"
	u := uploadManifest{ID: id, Name: "big.iso", SizeBytes: int64(len(content)), SHA256: hex.EncodeToString(sum[:]), Scope: store.ServerScope()}
	manifest, _ := json.Marshal(u)
	if _, err := agent.Execute(ctx, te.Agent, []agent.Step{
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: agent.UploadDir(id), Mode: 0o700, Parents: true}),
		agent.WriteFile.Step(agent.WriteFileInput{Path: manifestPath(id), Content: manifest, Mode: 0o600}),
	}, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	isoSpec := ISOSpec{Name: "big.iso", OS: "other", Source: ISOSource{Type: "upload", Upload: id, SizeBytes: u.SizeBytes, SHA256: u.SHA256}}
	streamer := te.Agent.(agent.Streamer)
	for i := range u.chunks() {
		if i == 1 {
			// Not every piece is there yet.
			_, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: ISO.Name(), Scope: store.ServerScope(), Spec: spec(t, isoSpec)}}})
			if !ErrUploadIncomplete.Is(err) {
				t.Errorf("an image of an upload missing pieces: %v", err)
			}
		}
		end := min((i+1)*uploadChunkBytes, len(content))
		if err := streamer.Upload(ctx, agent.UploadInput{Path: agent.UploadChunk(id, i), Mode: 0o600}, bytes.NewReader(content[i*uploadChunkBytes:end])); err != nil {
			t.Fatal(err)
		}
	}
	wrong := isoSpec
	wrong.Source.SizeBytes++
	if _, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: ISO.Name(), Scope: store.ServerScope(), Spec: spec(t, wrong)}}}); !ErrUploadMismatch.Is(err) {
		t.Errorf("an image of another size than its upload: %v", err)
	}
	theirs := te.Account(t)
	if _, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: ISO.Name(), Scope: theirs, Spec: spec(t, isoSpec)}}}); !ErrUploadMissing.Is(err) {
		t.Errorf("an account's image of the server's upload: %v", err)
	}
	iso := te.iso(t, isoSpec)
	if iso.Status.SHA256 != u.SHA256 || iso.Status.SizeBytes != u.SizeBytes {
		t.Errorf("status = %+v", iso.Status)
	}
	if _, err := te.Machine.Backend().Files.Stat(ctx, agent.UploadDir(id)); err == nil {
		t.Error("the upload's pieces stayed")
	}
}

// Windows media gets the virtio drivers put into it with distrobuilder,
// which is installed for it, and machines boot from the media with them.
func TestWindowsMedia(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	drivers := te.iso(t, ISOSpec{Name: VirtioDriversName, OS: "other", Source: ISOSource{Type: "url", URL: VirtioDriversURL, Checksum: &ISOChecksum{Algorithm: "sha256", Value: sha(t, te, VirtioDriversURL)}}})
	win := ISOSpec{Name: "Win11.iso", OS: "windows", Drivers: drivers.ID, WindowsVersion: "w11", Source: debianISO().Source}
	media := te.iso(t, win)
	if media.Status.Prepared != preparedPath(media.ID) {
		t.Fatalf("status = %+v", media.Status)
	}
	data, _ := te.Machine.Backend().Files.ReadFile(ctx, media.Status.Prepared, 0)
	if !bytes.Contains(data, []byte("virtio drivers")) || !bytes.Contains(data, []byte("Windows w11 on amd64")) {
		t.Errorf("the repacked media = %q", data[len(data)-120:])
	}
	if _, ok := firstInstalled(te, "distrobuilder"); !ok {
		t.Error("distrobuilder wasn't installed")
	}
	s := MachineSpec{
		Name: "windows11", Type: TypeVM, OS: "windows", Source: Source{Type: "empty"}, CPUs: 4, MemoryMB: 8192,
		Disks: []Disk{{Name: "root", SizeGB: 64}}, Firmware: Firmware{Type: "uefi", SecureBoot: true, TPM: true},
		Media: []Media{{ISO: media.ID, Boot: true}, {ISO: drivers.ID}}, State: StateRunning,
	}
	te.create(t, s)
	in := instance(t, te.Machine, "windows11")
	if in.Devices["cd0"]["source"] != media.Status.Prepared || in.Devices["cd1"]["source"] != drivers.Status.Path || in.Devices["tpm"]["type"] != "tpm" || in.Config["security.secureboot"] != "true" {
		t.Errorf("instance = %v %v", in.Devices, in.Config)
	}
}

// sha is the SHA-256 of what the simulated server downloads from url.
func sha(t *testing.T, te *testEnv, url string) string {
	t.Helper()
	body, err := te.Machine.Backend().Packages.Fetch(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	h := sha256.New()
	buf := new(bytes.Buffer)
	buf.ReadFrom(body)
	h.Write(buf.Bytes())
	return hex.EncodeToString(h.Sum(nil))
}

// fetched counts what the simulated server downloaded from a URL.
func (te *testEnv) fetched(url string) int {
	n := 0
	for _, c := range te.Machine.Calls() {
		if c.Area == "packages" && strings.HasPrefix(c.Op, "fetch") && c.Target == url {
			n++
		}
	}
	return n
}

// An image in the library is checked once: reconciling it again neither
// downloads its checksums nor reads it, so the list moving on to a newer
// release, or the server being offline, leaves it and its machines be.
func TestISOResync(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	iso := te.iso(t, debianISO())
	if iso.Status.ModTime.IsZero() {
		t.Fatalf("status = %+v", iso.Status)
	}
	s := debian("installer")
	s.Source = Source{Type: "empty"}
	s.Media = []Media{{ISO: iso.ID, Boot: true}}
	obj := te.create(t, s)
	before := te.fetched(SampleISOChecksums) + te.fetched(SampleISO)
	te.Machine.SetDownload(SampleISOChecksums, []byte(strings.Repeat("4", 64)+"  debian-13.1.0-amd64-netinst.iso\n"))
	te.resync(t, iso.ID, iso.ID, iso.ID, obj.ID)
	if n := te.fetched(SampleISOChecksums) + te.fetched(SampleISO) - before; n != 0 {
		t.Errorf("reconciling the image fetched %d times", n)
	}
	if got, err := ISO.Get(ctx, te.Store, iso.ID); err != nil || got.Status.Phase != store.PhaseReady {
		t.Errorf("the image after resyncs = %+v, %v", got.Status, err)
	}
	if got := te.machine(t, obj.ID); got.Status.Phase != store.PhaseReady {
		t.Errorf("the machine after resyncs = %+v", got.Status)
	}
}

// An account's image only comes from the public internet.
func TestAccountISO(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	acct := te.Account(t)
	for _, src := range []ISOSource{
		{Type: "url", URL: "https://10.0.0.1/a.iso", Checksum: &ISOChecksum{Algorithm: "sha256", Value: strings.Repeat("a", 64)}},
		{Type: "url", URL: "https://169.254.169.254/latest/a.iso", Checksum: &ISOChecksum{Algorithm: "sha256", Value: strings.Repeat("a", 64)}},
		{Type: "url", URL: SampleISO, Checksum: &ISOChecksum{Algorithm: "sha256", List: "https://[fd00::1]/SHA256SUMS"}},
	} {
		_, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: ISO.Name(), Scope: acct, Spec: spec(t, ISOSpec{Name: "a.iso", Source: src})}}})
		if err == nil {
			t.Errorf("an account's image from %s %v was allowed", src.URL, src.Checksum.List)
		}
	}
	id := store.NewID("iso")
	te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: ISO.Name(), ID: id, Scope: acct, Spec: spec(t, debianISO())}}})
	if got, err := ISO.Get(ctx, te.Store, id); err != nil || got.Status.Phase != store.PhaseReady {
		t.Errorf("an account's public image = %+v, %v", got, err)
	}
	if te.fetched(SampleISO) == 0 {
		t.Error("the image wasn't downloaded")
	}
}

// Windows media is made again when it is asked for another Windows.
func TestWindowsMediaChanges(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	drivers := te.iso(t, ISOSpec{Name: VirtioDriversName, OS: "other", Source: ISOSource{Type: "url", URL: VirtioDriversURL, Checksum: &ISOChecksum{Algorithm: "sha256", Value: sha(t, te, VirtioDriversURL)}}})
	win := ISOSpec{Name: "Win.iso", OS: "windows", Drivers: drivers.ID, WindowsVersion: "w11", Source: debianISO().Source}
	media := te.iso(t, win)
	win.WindowsVersion = "w10"
	te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: ISO.Name(), ID: media.ID, Spec: spec(t, win)}}})
	data, _ := te.Machine.Backend().Files.ReadFile(ctx, preparedPath(media.ID), 0)
	if !bytes.Contains(data, []byte("Windows w10 on amd64")) {
		t.Errorf("the media after the change = %q", data[max(0, len(data)-120):])
	}
	got, _ := ISO.Get(ctx, te.Store, media.ID)
	if !strings.HasPrefix(got.Status.PreparedFrom, "w10 amd64 ") {
		t.Errorf("status = %+v", got.Status)
	}
}
