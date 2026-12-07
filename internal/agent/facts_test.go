package agent

import (
	"context"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The facts say where the racksail executable is, so what runs it, such
// as sites' wake proxies and accounts' shells, runs it from there: where
// its package puts it, or where the installer, install.sh and the cloud
// images do. With it in neither place they say nothing, and it is taken
// to be where the installer puts it.
func TestFactsSayWhereRacksailIs(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	facts, err := GetFacts.Call(ctx, c, Empty{}, CallOptions{})
	if err != nil || facts.RacksailBinary != system.PackagedRacksail || facts.Racksail() != system.PackagedRacksail {
		t.Errorf("with the package's executable, facts say %q (%v)", facts.RacksailBinary, err)
	}
	if err := m.MoveRacksail(system.InstalledRacksail); err != nil {
		t.Fatal(err)
	}
	facts, err = GetFacts.Call(ctx, c, Empty{}, CallOptions{})
	if err != nil || facts.RacksailBinary != system.InstalledRacksail {
		t.Errorf("with install.sh's executable, facts say %q (%v)", facts.RacksailBinary, err)
	}
	if err := m.Backend().Files.Remove(ctx, system.InstalledRacksail); err != nil {
		t.Fatal(err)
	}
	if err := m.Backend().Files.Mkdir(ctx, system.PackagedRacksail, 0o755, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	facts, err = GetFacts.Call(ctx, c, Empty{}, CallOptions{})
	if err != nil || facts.RacksailBinary != "" || facts.Racksail() != system.InstalledRacksail {
		t.Errorf("with no executable, facts say %q, taken as %q (%v)", facts.RacksailBinary, facts.Racksail(), err)
	}
}
