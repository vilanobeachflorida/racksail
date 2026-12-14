package cluster

import (
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A server's release stands to the panel's by its major and minor
// release, and by the major version of the agent protocol its agent
// speaks: within one, an agent of an earlier minor version only lacks
// operations the panel falls back from, while across two the panel's
// calls could be refused or read differently, however close the releases.
func TestSkewOf(t *testing.T) {
	for _, tc := range []struct {
		panel, server, protocol, want string
	}{
		{"v1.4.2", "v1.4.0", "", SkewSame},
		{"v1.4.2", "1.4.9", "", SkewSame},
		{"v1.4.2", "v1.3.7", "", SkewBehind},
		{"v1.4.2", "v1.2.0", "", SkewUnsupported},
		{"v1.4.2", "v1.5.0", "", SkewAhead},
		{"v2.0.0", "v1.9.0", "", SkewUnsupported},
		{"v1.4.0-rc.1", "v1.4.0", "", SkewSame},
		{"dev", "dev", "", SkewSame},
		{"dev", "v1.4.0", "", SkewUnsupported},
		{"v1.4.0", "", "", ""},
		{"v1.4.2", "v1.4.0", "3.1.0", SkewSame},
		{"v1.4.2", "v1.3.7", "3.0.0", SkewBehind},
		{"v1.4.2", "v1.3.7", "3.2.0", SkewBehind},
		{"v0.1.0-alpha.nightly.20261220.1", "v0.1.0-alpha.nightly.20261213.54", "2.2.0", SkewUnsupported},
		{"v1.4.2", "v1.4.0", "4.0.0", SkewUnsupported},
		{"dev", "dev", "2.2.0", SkewUnsupported},
		{"v1.4.2", "v1.4.0", "not a version", SkewSame},
	} {
		got, reason := skewOf(tc.panel, "3.1.0", tc.server, tc.protocol)
		if got != tc.want {
			t.Errorf("skewOf(%q, %q, %q) = %q, want %q", tc.panel, tc.server, tc.protocol, got, tc.want)
		}
		if (got == SkewUnsupported || got == SkewAhead) && reason == "" {
			t.Errorf("skewOf(%q, %q, %q) gave no reason", tc.panel, tc.server, tc.protocol)
		}
		if strings.Contains(tc.protocol, ".") && tc.protocol[0] != '3' && !strings.Contains(reason, "agent protocol") {
			t.Errorf("skewOf(%q, %q, %q) says %q, not why", tc.panel, tc.server, tc.protocol, reason)
		}
	}
	if got, _ := SkewOf("v1.4.2", "v1.4.0", agent.ProtocolVersion); got != SkewSame {
		t.Errorf("a server whose agent speaks the panel's own protocol stands %q", got)
	}
	for skew, want := range map[string]bool{"": true, SkewSame: true, SkewBehind: true, SkewAhead: false, SkewUnsupported: false} {
		if Placeable(skew) != want {
			t.Errorf("Placeable(%q) = %v", skew, !want)
		}
	}
}

func gib(n int64) int64 { return n << 30 }

func TestRank(t *testing.T) {
	cands := []Candidate{
		{Name: "panel", Panel: true, Online: true, MemoryBytes: gib(16), MemoryAvailableBytes: gib(15), DiskBytes: gib(100), DiskFreeBytes: gib(90)},
		{ID: "srv_a", Name: "web-a", Roles: []string{RoleWeb}, Online: true, Accounts: 10,
			MemoryBytes: gib(16), MemoryAvailableBytes: gib(8), DiskBytes: gib(100), DiskFreeBytes: gib(50)},
		{ID: "srv_b", Name: "web-b", Roles: []string{RoleWeb}, Online: true, Accounts: 3,
			MemoryBytes: gib(16), MemoryAvailableBytes: gib(12), DiskBytes: gib(100), DiskFreeBytes: gib(80)},
		{ID: "srv_c", Name: "web-c", Roles: []string{RoleWeb}, Online: true, Accounts: 1,
			MemoryBytes: gib(16), MemoryAvailableBytes: gib(1), DiskBytes: gib(100), DiskFreeBytes: gib(80)},
		{ID: "srv_d", Name: "web-d", Roles: []string{RoleWeb}, Online: false},
		{ID: "srv_e", Name: "dns-e", Roles: []string{RoleDNS}, Online: true},
		{ID: "srv_f", Name: "web-f", Roles: []string{RoleWeb}, Online: true, Drain: true},
		{ID: "srv_g", Name: "web-g", Roles: []string{RoleWeb}, Online: true, Skew: SkewUnsupported},
		{ID: "srv_h", Name: "web-h", Roles: []string{RoleWeb}, Online: true, Accounts: 5, MaxAccounts: 5},
	}
	ranked := Rank(PlacementSpec{}, RoleWeb, cands)
	if len(ranked) != len(cands) {
		t.Fatalf("ranked %d of %d", len(ranked), len(cands))
	}
	order := []string{}
	for _, r := range ranked {
		if r.Eligible {
			order = append(order, r.Name)
		} else if r.Reason == "" {
			t.Errorf("%s isn't eligible but has no reason", r.Name)
		}
	}
	if got := strings.Join(order, ","); got != "web-b,web-a" {
		t.Errorf("balanced order = %s, want web-b,web-a", got)
	}
	reasons := map[string]string{}
	for _, r := range ranked {
		reasons[r.Name] = r.Reason
	}
	for name, want := range map[string]string{
		"panel": "panel's own server", "web-c": "memory", "web-d": "doesn't answer", "dns-e": "web role",
		"web-f": "drained", "web-g": "upgrade", "web-h": "as many as it may",
	} {
		if !strings.Contains(reasons[name], want) {
			t.Errorf("%s: reason %q, want it to mention %q", name, reasons[name], want)
		}
	}

	packed := Rank(PlacementSpec{Strategy: StrategyPacked}, RoleWeb, cands)
	if packed[0].Name != "web-a" {
		t.Errorf("packed puts the next account on %s, want the fullest with room, web-a", packed[0].Name)
	}

	withPanel := Rank(PlacementSpec{IncludePanel: true, Labels: map[string]string{"region": "eu"}}, RoleWeb, cands)
	for _, r := range withPanel {
		if r.Eligible {
			t.Errorf("%s has no region=eu label but is eligible", r.Name)
		}
	}
	if len(Rank(PlacementSpec{}, RoleWeb, nil)) != 0 {
		t.Error("an empty cluster ranks nothing")
	}
}

func TestTokens(t *testing.T) {
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	token, kept, expires, err := newToken(2*time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(token) != 64 || strings.Contains(kept, token) {
		t.Fatalf("token %q kept as %q", token, kept)
	}
	hash, exp, err := decodeToken(kept)
	if err != nil {
		t.Fatal(err)
	}
	if hash != hashToken(token) || !exp.Equal(expires) || !expires.Equal(now.Add(2*time.Hour)) {
		t.Errorf("decoded %s %v, want %s %v", hash, exp, hashToken(token), expires)
	}
	for _, bad := range []string{"", "v1:abc:1", "v2:" + strings.Repeat("a", 64) + ":1", "v1:" + strings.Repeat("a", 64) + ":x"} {
		if _, _, err := decodeToken(bad); err == nil {
			t.Errorf("decodeToken(%q) worked", bad)
		}
	}
	if lifetime(0) != TokenLifetime || lifetime(3) != 3*time.Hour {
		t.Error("token lifetimes")
	}
}

func TestSnapshotLabel(t *testing.T) {
	if got := snapshotLabel("1.4.0-rc.1"); got != "cluster_upgrade_1_4_0_rc_1" {
		t.Errorf("snapshotLabel = %q", got)
	}
	if got := snapshotLabel(strings.Repeat("9", 80)); len(got) > 64 {
		t.Errorf("snapshotLabel is %d long", len(got))
	}
}

func TestValidateServer(t *testing.T) {
	for _, tc := range []struct {
		spec ServerSpec
		ok   bool
	}{
		{ServerSpec{Name: "web2", Address: "10.0.0.12", Roles: []string{RoleWeb}, Labels: map[string]string{"region": "eu"}}, true},
		{ServerSpec{Name: "web2", Address: "127.0.0.1"}, false},
		{ServerSpec{Name: "web2", Address: "not an address"}, false},
		{ServerSpec{Name: "web2", Labels: map[string]string{"Bad Key": "x"}}, false},
		{ServerSpec{Name: "web2", Roles: []string{RoleWeb, RoleWeb}}, false},
	} {
		obj := &store.Object[ServerSpec, ServerStatus]{Spec: tc.spec}
		err := validateServer(t.Context(), obj, nil)
		if (err == nil) != tc.ok {
			t.Errorf("validateServer(%+v) = %v", tc.spec, err)
		}
	}
}

// With nothing to take an account, the reason names first the server that
// could but for its state, not the panel's own server the settings keep
// accounts off, and servers without the role only when none has it.
func TestNoCapacityReasonNamesTheServerToFix(t *testing.T) {
	cands := []Candidate{
		{Name: "panel", Panel: true, Online: true},
		{ID: "srv_b", Name: "web2", Roles: []string{RoleWeb}},
		{ID: "srv_c", Name: "db1", Roles: []string{RoleDatabase}, Online: true},
	}
	got := noCapacityReason(Rank(PlacementSpec{}, RoleWeb, cands))
	if !strings.HasPrefix(got, "web2: its agent doesn't answer") || !strings.Contains(got, "panel: the placement settings") ||
		strings.Contains(got, "db1") {
		t.Errorf("the reason is %q, want web2's first, then the panel's, and not db1's", got)
	}
	online := []Candidate{{ID: "srv_b", Name: "web2", Roles: []string{RoleWeb}, Online: true}, cands[2]}
	only := noCapacityReason(Rank(PlacementSpec{IncludePanel: true}, RoleVMs, online))
	if !strings.Contains(only, "web2: it doesn't have the vms role") || !strings.Contains(only, "db1: it doesn't have the vms role") {
		t.Errorf("with no server having the role, the reason is %q", only)
	}
	if got := noCapacityReason(nil); got != "the cluster has no server" {
		t.Errorf("an empty cluster's reason is %q", got)
	}
}
