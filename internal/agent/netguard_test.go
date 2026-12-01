package agent

import (
	"context"
	"errors"
	"testing"
)

// The agent keeps how the last change on probation ended, with the
// fingerprint its files were applied with, and refuses to put the same
// files on probation again once they went back unless asked to: a caller
// that hasn't heard yet would otherwise cut the server off once more.
func TestFilesThatWentBackWaitToBeAskedAgain(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	b := m.Backend()
	const fp, other = "aa11", "bb22"
	bad := NetworkConfigInput{Files: map[string]string{"50-racksail-enp1s0.network": "[Match]\nName=enp1s0\n[Network]\nAddress=203.0.113.9/24\n"}, ConfirmWithin: 600, Fingerprint: fp}
	if st, err := GetNetworkChange.Call(ctx, c, Empty{}, CallOptions{}); err != nil || st.Last != nil {
		t.Fatalf("status before any change = %+v, %v", st, err)
	}
	res, err := ApplyNetworkConfig.Call(ctx, c, bad, CallOptions{})
	if err != nil || res.Pending == nil {
		t.Fatalf("apply = %+v, %v", res, err)
	}
	if _, err := RollBackNetworkConfig.Call(ctx, c, RollBackNetworkInput{Token: res.Pending.Token}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	st, err := GetNetworkChange.Call(ctx, c, Empty{}, CallOptions{})
	if err != nil || st.Pending != nil || st.Last == nil || st.Last.Outcome != networkRolledBack || st.Last.Fingerprint != fp || !st.Last.Undone || st.Last.Time.IsZero() {
		t.Fatalf("status after undoing = %+v, %v", st, err)
	}
	before, err := b.Network.Config(ctx)
	if err != nil {
		t.Fatal(err)
	}

	_, err = ApplyNetworkConfig.Call(ctx, c, bad, CallOptions{})
	if !errors.Is(err, ErrConflict) || !IsNetworkWentBack(err) {
		t.Fatalf("applying the files that went back again: %v", err)
	}
	if after, _ := b.Network.Config(ctx); len(after) != len(before) || string(after["50-racksail-enp1s0.network"]) != string(before["50-racksail-enp1s0.network"]) {
		t.Errorf("the refused files were applied: %v", after)
	}
	if IsNetworkWentBack(errors.New("a network change is waiting to be confirmed")) {
		t.Error("another error taken for files that went back")
	}
	// Other files, or the same files applied for good, aren't held.
	otherFiles := NetworkConfigInput{Files: map[string]string{"50-racksail-enp1s0.network": "[Match]\nName=enp1s0\n[Network]\nDHCP=yes\n"}, ConfirmWithin: 600, Fingerprint: other}
	res, err = ApplyNetworkConfig.Call(ctx, c, otherFiles, CallOptions{})
	if err != nil || res.Pending == nil {
		t.Fatalf("applying other files = %+v, %v", res, err)
	}
	if _, err := ConfirmNetworkConfig.Call(ctx, c, ConfirmNetworkInput{Token: res.Pending.Token}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if st, _ := GetNetworkChange.Call(ctx, c, Empty{}, CallOptions{}); st.Last == nil || st.Last.Outcome != networkConfirmed || st.Last.Fingerprint != other || st.Last.Undone {
		t.Errorf("status after keeping = %+v", st.Last)
	}
	// Once another change ended since, the files are tried on probation
	// as any others.
	res, err = ApplyNetworkConfig.Call(ctx, c, bad, CallOptions{})
	if err != nil || res.Pending == nil {
		t.Fatalf("applying the files once another change was kept = %+v, %v", res, err)
	}

	// Asked again, the files that went back are put on probation again.
	rt := c.Runtime()
	if err := rt.rollbackNetwork(ctx); err != nil {
		t.Fatal(err)
	}
	if st, _ := GetNetworkChange.Call(ctx, c, Empty{}, CallOptions{}); st.Last == nil || st.Last.Fingerprint != fp || st.Last.Undone {
		t.Fatalf("status after the time ran out = %+v", st.Last)
	}
	if _, err := ApplyNetworkConfig.Call(ctx, c, bad, CallOptions{}); !IsNetworkWentBack(err) {
		t.Fatalf("applying the files that timed out again: %v", err)
	}
	again := bad
	again.Again = true
	res, err = ApplyNetworkConfig.Call(ctx, c, again, CallOptions{})
	if err != nil || res.Pending == nil || res.Pending.Fingerprint != fp {
		t.Fatalf("applying them again when asked = %+v, %v", res, err)
	}
	// Files without a fingerprint can't be told apart, so they aren't held.
	if _, err := RollBackNetworkConfig.Call(ctx, c, RollBackNetworkInput{Token: res.Pending.Token}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	unnamed := bad
	unnamed.Fingerprint = ""
	res, err = ApplyNetworkConfig.Call(ctx, c, unnamed, CallOptions{})
	if err != nil || res.Pending == nil {
		t.Fatalf("applying files without a fingerprint = %+v, %v", res, err)
	}
	if _, err := RollBackNetworkConfig.Call(ctx, c, RollBackNetworkInput{Token: res.Pending.Token}, CallOptions{}); err != nil {
		t.Fatal(err)
	}

	// Once the caller moved on, applying other files for good as undoing
	// the change does, asking for the files that went back asks anew.
	res, err = ApplyNetworkConfig.Call(ctx, c, again, CallOptions{})
	if err != nil || res.Pending == nil {
		t.Fatalf("applying them again when asked = %+v, %v", res, err)
	}
	if _, err := RollBackNetworkConfig.Call(ctx, c, RollBackNetworkInput{Token: res.Pending.Token}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	// Bridges alone, or the files that went back applied for good, say
	// nothing of that.
	bridge := NetworkConfigInput{Files: map[string]string{"50-racksail-rsbr0.netdev": "[NetDev]\nName=rsbr0\nKind=bridge\n"},
		Standalone: []string{"50-racksail-rsbr0.netdev"}, StandaloneOnly: true, Fingerprint: other}
	if res, err := ApplyNetworkConfig.Call(ctx, c, bridge, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("a bridge = %+v, %v", res, err)
	}
	if _, err := ApplyNetworkConfig.Call(ctx, c, bad, CallOptions{}); !IsNetworkWentBack(err) {
		t.Fatalf("applying the files that went back after a bridge: %v", err)
	}
	current, err := b.Network.Config(ctx)
	if err != nil {
		t.Fatal(err)
	}
	inPlace := NetworkConfigInput{Files: map[string]string{}, Fingerprint: other}
	for name, data := range current {
		inPlace.Files[name] = string(data)
	}
	same := inPlace
	same.Fingerprint = fp
	if res, err := ApplyNetworkConfig.Call(ctx, c, same, CallOptions{}); err != nil || res.Pending != nil {
		t.Fatalf("the files in place under the fingerprint that went back = %+v, %v", res, err)
	}
	if _, err := ApplyNetworkConfig.Call(ctx, c, bad, CallOptions{}); !IsNetworkWentBack(err) {
		t.Fatalf("applying the files that went back after the same fingerprint for good: %v", err)
	}
	if res, err := ApplyNetworkConfig.Call(ctx, c, inPlace, CallOptions{}); err != nil || res.Changed || res.Pending != nil {
		t.Fatalf("the files in place = %+v, %v", res, err)
	}
	res, err = ApplyNetworkConfig.Call(ctx, c, bad, CallOptions{})
	if err != nil || res.Pending == nil || res.Pending.Fingerprint != fp {
		t.Fatalf("applying the files that went back once others were in place for good = %+v, %v", res, err)
	}
	if st, _ := GetNetworkChange.Call(ctx, c, Empty{}, CallOptions{}); st.Last == nil || st.Last.Fingerprint != fp || !st.Last.Undone {
		t.Errorf("how the last change ended = %+v", st.Last)
	}
}
