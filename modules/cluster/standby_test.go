package cluster

import (
	"bytes"
	"encoding/json"
	"flag"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

var update = flag.Bool("update", false, "rewrite golden files")

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	p := filepath.Join("testdata", name)
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("%v (run go test -update to create it)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from the golden file:\n--- got\n%s\n--- want\n%s", name, got, want)
	}
}

func TestLitestreamFiles(t *testing.T) {
	golden(t, "litestream.yml.golden", litestreamConfigFile("/var/lib/racksail/state.db", panelReplica("/var/lib/racksail"), PanelStandbySpec{}.sync()))
	unit, err := litestreamUnitFile("0.5.17")
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "litestream.service.golden", unit)
	if got := (PanelStandbySpec{SyncSeconds: 10}).sync(); got != 10*time.Second {
		t.Errorf("sync = %v", got)
	}
	for _, arch := range []string{"", "amd64", "arm64"} {
		a, err := litestreamArchive(arch)
		if err != nil || a.SHA256 == "" || a.URL == "" {
			t.Errorf("archive for %q = %+v, %v", arch, a, err)
		}
	}
	if _, err := litestreamArchive("riscv64"); !ErrArchitecture.Is(err) {
		t.Errorf("archive for riscv64 = %v", err)
	}
}

// A new backup policy also goes to the destinations standby pairs name,
// keeping what else it says, up to the eight destinations a policy has.
func TestAddStandbyDestination(t *testing.T) {
	raw := json.RawMessage(`{"name":"nightly","destinations":["dest_a"],"keep":{"daily":7}}`)
	got, err := addStandbyDestination(raw, []store.ID{"dest_a", "dest_b"})
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Name         string         `json:"name"`
		Destinations []store.ID     `json:"destinations"`
		Keep         map[string]int `json:"keep"`
	}
	if err := json.Unmarshal(got, &spec); err != nil {
		t.Fatal(err)
	}
	if spec.Name != "nightly" || spec.Keep["daily"] != 7 || !slices.Equal(spec.Destinations, []store.ID{"dest_a", "dest_b"}) {
		t.Errorf("spec = %+v", spec)
	}

	// Nothing to add leaves the spec as it was, byte for byte.
	same, err := addStandbyDestination(raw, []store.ID{"dest_a"})
	if err != nil || !bytes.Equal(same, raw) {
		t.Errorf("adding what is there = %s, %v", same, err)
	}

	full := `{"destinations":["d1","d2","d3","d4","d5","d6","d7","d8"]}`
	kept, err := addStandbyDestination(json.RawMessage(full), []store.ID{"d9"})
	if err != nil || string(kept) != full {
		t.Errorf("adding to a full policy = %s, %v", kept, err)
	}

	none, err := addStandbyDestination(json.RawMessage(`{"name":"x"}`), []store.ID{"dest_b"})
	if err != nil || string(none) != `{"destinations":["dest_b"],"name":"x"}` {
		t.Errorf("adding to a policy without destinations = %s, %v", none, err)
	}
	if _, err := addStandbyDestination(json.RawMessage(`[]`), []store.ID{"dest_b"}); err == nil {
		t.Error("a spec that isn't an object was accepted")
	}
}

// A path of the primary is found in the copy of the deepest subvolume
// that holds it.
func TestInCopy(t *testing.T) {
	subs := []CopiedSubvolume{
		{Source: "/srv/racksail", Copy: "/srv/racksail/cluster/standby/p/srv-1"},
		{Source: "/srv/racksail/accounts", Copy: "/srv/racksail/cluster/standby/p/accounts-1"},
	}
	for p, want := range map[string]string{
		"/srv/racksail/accounts/acme/site": "/srv/racksail/cluster/standby/p/accounts-1/acme/site",
		"/srv/racksail/accounts":           "/srv/racksail/cluster/standby/p/accounts-1",
		"/srv/racksail/vms/disk.img":       "/srv/racksail/cluster/standby/p/srv-1/vms/disk.img",
		"/srv/racksail-other/x":            "",
		"/var/lib/mysql":                   "",
	} {
		if got := inCopy(subs, p); got != want {
			t.Errorf("inCopy(%s) = %q, want %q", p, got, want)
		}
	}
}

// Records pointed at a server get its public addresses before its private
// ones, in the order they came.
func TestPublicFirst(t *testing.T) {
	addrs := []netip.Addr{
		netip.MustParseAddr("10.0.0.12"),
		netip.MustParseAddr("203.0.113.12"),
		netip.MustParseAddr("fd00::12"),
		netip.MustParseAddr("2001:db8::12"),
	}
	got := publicFirst(addrs)
	want := []netip.Addr{
		netip.MustParseAddr("203.0.113.12"),
		netip.MustParseAddr("2001:db8::12"),
		netip.MustParseAddr("10.0.0.12"),
		netip.MustParseAddr("fd00::12"),
	}
	if !slices.Equal(got, want) {
		t.Errorf("publicFirst = %v, want %v", got, want)
	}
}

func TestDefaultsAndPhases(t *testing.T) {
	if got := (MoveSpec{}).ttl(); got != 300 {
		t.Errorf("default TTL = %d", got)
	}
	if got := (MoveSpec{TTL: 60}).ttl(); got != 60 {
		t.Errorf("TTL = %d", got)
	}
	if got := (StandbySpec{}).every(); got != 15*time.Minute {
		t.Errorf("default every = %v", got)
	}
	if got := (StandbySpec{Keep: 5}).keep(); got != 5 {
		t.Errorf("keep = %d", got)
	}
	if got := (StandbySpec{}).keep(); got != 3 {
		t.Errorf("default keep = %d", got)
	}
	if got := (FailoverSpec{}).after(); got != 5*time.Minute {
		t.Errorf("default after = %v", got)
	}

	for _, tc := range []struct {
		st   MoveStatus
		want store.Phase
	}{
		{MoveStatus{Stage: StageCopying}, store.PhaseApplying},
		{MoveStatus{Stage: StageReady}, store.PhaseReady},
		{MoveStatus{Stage: StageFailed, Error: "no room"}, store.PhaseFailed},
	} {
		if got, _ := movePhase(tc.st); got != tc.want {
			t.Errorf("movePhase(%s) = %s, want %s", tc.st.Stage, got, tc.want)
		}
	}

	now := time.Now()
	for _, tc := range []struct {
		name string
		spec StandbySpec
		st   StandbyStatus
		want store.Phase
	}{
		{"before the first copy", StandbySpec{}, StandbyStatus{}, store.PhasePending},
		{"paused before any copy", StandbySpec{Paused: true}, StandbyStatus{}, store.PhaseReady},
		{"with a copy", StandbySpec{}, StandbyStatus{LastCopy: &now, State: StateStandingBy}, store.PhaseReady},
		{"failing over", StandbySpec{}, StandbyStatus{LastCopy: &now, State: StateFailingOver}, store.PhaseApplying},
		{"failed over", StandbySpec{}, StandbyStatus{LastCopy: &now, State: StateFailedOver}, store.PhaseDegraded},
		{"after an error", StandbySpec{}, StandbyStatus{LastCopy: &now, Error: "no space"}, store.PhaseDegraded},
	} {
		if got, _ := standbyPhase(tc.spec, tc.st); got != tc.want {
			t.Errorf("standbyPhase %s = %s, want %s", tc.name, got, tc.want)
		}
	}
}

// A copy is named by the millisecond it is made in, and always after the
// last copy, which a copy made right after it can share the millisecond
// with.
func TestCopyStamp(t *testing.T) {
	at := time.Date(2026, 11, 16, 23, 0, 0, 7_400_000, time.UTC)
	for _, c := range []struct{ last, want string }{
		{"", "20261116T230000007"},
		{"20261116T225959999", "20261116T230000007"},
		{"20261116T230000007", "20261116T230000008"},
		{"20261116T235959999", "20261117T000000000"},
		{"not a copy", "20261116T230000007"},
	} {
		if got := copyStamp(at, c.last); got != c.want {
			t.Errorf("copyStamp after %q = %s, want %s", c.last, got, c.want)
		}
	}
}
