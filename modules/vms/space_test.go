package vms

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// An account's machines are never promised more disk than the server has
// to spare, while the server's own machines may be; a change that doesn't
// grow a machine's disks goes through on a full server.
func TestAccountDisksFitTheServer(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	free, ok, err := room(ctx, te.Services)
	if err != nil || !ok || free < 100<<30 {
		t.Fatalf("room = %d, %v, %v", free, ok, err)
	}
	acct := te.Account(t)
	big := debian("big")
	big.Disks = []Disk{{Name: "root", SizeGB: int(free>>30) / 2}}
	te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Machine.Name(), Scope: acct, Spec: spec(t, big)}}})
	made := accountMachine(t, te, acct, "big")
	// What big may still write is promised to it.
	left := int((free - (diskBytes(made.Spec) - made.Status.Usage.DiskBytes)) >> 30)
	sized := func(name string, gb int) MachineSpec {
		s := debian(name)
		s.Disks = []Disk{{Name: "root", SizeGB: gb}}
		return s
	}
	dry := func(scope store.Scope, s MachineSpec) error {
		_, err := te.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Machine.Name(), Scope: scope, Spec: spec(t, s)}}})
		return err
	}
	if err := dry(acct, sized("other", left+1)); !ErrNoSpace.Is(err) {
		t.Errorf("an account's disks beyond what the server has: %v", err)
	}
	if err := dry(acct, sized("other", left-1)); err != nil {
		t.Errorf("an account's disks within it: %v", err)
	}
	if err := dry(store.ServerScope(), sized("other", left+1)); err != nil {
		t.Errorf("the server's own machine: %v", err)
	}
	smaller := made.Spec
	smaller.MemoryMB = 1024
	if _, err := te.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Machine.Name(), ID: made.ID, Spec: spec(t, smaller)}}}); err != nil {
		t.Errorf("a change that doesn't grow its disks: %v", err)
	}
	grown := smaller
	grown.Disks = []Disk{{Name: "root", SizeGB: made.Spec.Disks[0].SizeGB + left + 1}}
	if _, err := te.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Machine.Name(), ID: made.ID, Spec: spec(t, grown)}}}); !ErrNoSpace.Is(err) {
		t.Errorf("growing its disk beyond the room: %v", err)
	}
}

// An account has a few uploads under way at most, and an upload needs room
// for its pieces and the file made of them.
func TestUploadsKeepRoom(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	acct := te.Account(t)
	srv := te.apiServer(t, te.Admin)
	start := func(scope store.Scope, name string, size int64) int {
		raw, _ := json.Marshal(map[string]any{"name": name, "sizeBytes": size})
		owner := ""
		if scope.Level != store.ScopeServer {
			owner = "?owner=" + string(scope.Level) + ":" + string(scope.ID)
		}
		var u Upload
		return call(t, http.MethodPost, srv.URL+"/api/v1/vms/uploads"+owner, strings.NewReader(string(raw)), &u)
	}
	for i := range maxScopeUploads {
		if code := start(acct, "disc"+jsonNumber(i)+".iso", 1<<20); code != http.StatusOK {
			t.Fatalf("upload %d = %d", i, code)
		}
	}
	if code := start(acct, "more.iso", 1<<20); code != http.StatusConflict {
		t.Errorf("one upload too many = %d", code)
	}
	if code := start(store.ServerScope(), "server.iso", 1<<20); code != http.StatusOK {
		t.Errorf("the server's own upload = %d", code)
	}
	// Each upload under way holds room for twice what it still has to
	// send, until there is none for another.
	free, _, _ := room(ctx, te.Services)
	refused := false
	for i := range int(free/(120<<30)) + 1 {
		if code := start(store.ServerScope(), "big"+jsonNumber(i)+".iso", 60<<30); code == http.StatusInsufficientStorage {
			refused = true
			break
		}
	}
	if !refused {
		t.Errorf("uploads beyond the %d bytes the server has to spare were started", free)
	}
}

// An account downloads a few images at once at most.
func TestAccountDownloads(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	acct := te.Account(t)
	view := store.NewOverlay(te.Store, te.Kinds)
	pending := func(name string, phase store.Phase) {
		raw, _ := json.Marshal(ISOSpec{Name: name, Source: ISOSource{Type: "url", URL: SampleISO, Checksum: &ISOChecksum{Algorithm: "sha256", Value: strings.Repeat("a", 64)}}})
		status, _ := json.Marshal(ISOStatus{Status: store.Status{Phase: phase}})
		view.Put(&store.Resource{Meta: store.Meta{ID: store.NewID("iso"), Kind: ISO.Name(), Scope: acct}, Spec: raw, Status: status})
	}
	ch := &changeset.ResourceChange{Op: changeset.OpCreate, Kind: ISO.Name(), ID: store.NewID("iso"), Scope: acct}
	next := debianISO()
	pending("one.iso", store.PhaseApplying)
	pending("broken.iso", store.PhaseFailed)
	if err := checkDownloads(ctx, view, ch, next); err != nil {
		t.Errorf("a second download: %v", err)
	}
	pending("two.iso", store.PhasePending)
	if err := checkDownloads(ctx, view, ch, next); !ErrTooMany.Is(err) {
		t.Errorf("a third download: %v", err)
	}
	server := *ch
	server.Scope = store.ServerScope()
	if err := checkDownloads(ctx, view, &server, next); err != nil {
		t.Errorf("the server's own: %v", err)
	}
}

// Plans see an account's machines, their disks and its ISO images.
func TestUsageMeters(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	acct := te.Account(t)
	for _, m := range (usage{}).Meters() {
		if err := m.Validate(); err != nil {
			t.Error(err)
		}
	}
	s := debian("shop")
	s.Disks = append(s.Disks, Disk{Name: "data", SizeGB: 10})
	te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Machine.Name(), Scope: acct, Spec: spec(t, s)}}})
	te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: ISO.Name(), Scope: acct, Spec: spec(t, debianISO())}}})
	te.create(t, debian("server"))
	got, err := (usage{}).Usage(ctx, te.Store, acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]int64{}
	for _, m := range got {
		values[m.Meter] = m.Value
	}
	if values["vms.machines"] != 1 || values["vms.disk"] != 30<<30 || values["vms.isos"] <= 0 {
		t.Errorf("usage = %v", values)
	}
}
