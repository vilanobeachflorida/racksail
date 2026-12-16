// Package remotetest serves the migration's sources to tests: a simulated
// machine with the migration's user, an agent that runs on it, and the
// synthetic servers of test/fixtures/migration reachable at addresses of
// their own.
package remotetest

import (
	"context"
	"io/fs"
	"net/netip"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
)

// Env is a simulated machine with an agent, from which sources are read.
type Env struct {
	Machine *sim.Machine
	Agent   agent.Client
}

// Packages are what migrations reach other servers with.
var Packages = []string{"sshpass", "rsync", "isync", "openssl", "curl"}

// New returns a simulated machine with the migration's user on it, and what
// reaching other servers takes.
func New(t testing.TB) *Env {
	t.Helper()
	m := sim.New(sim.Options{Packages: Packages})
	t.Cleanup(func() { _ = m.Close() })
	client := agent.NewLocal(m.Backend(), nil)
	if _, err := agent.EnsureUser.Call(context.Background(), client, agent.EnsureUserInput{
		Name: remote.User, System: true, Home: "/nonexistent", Locked: true,
	}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	return &Env{Machine: m, Agent: client}
}

// Source is a simulated server reachable from the machine.
type Source struct {
	Addr        netip.Addr
	Sim         *remote.SimSource
	Info        remote.SimFixture
	HostKey     string
	Fingerprint string
}

// Serve makes a fixture reachable at addr until the test ends.
func Serve(t testing.TB, addr string, fixture fs.FS, queries map[string]string) *Source {
	t.Helper()
	src, info, err := remote.LoadSimSource(fixture, queries)
	if err != nil {
		t.Fatal(err)
	}
	a := netip.MustParseAddr(addr)
	t.Cleanup(remote.SimulateSource(a, src))
	key, fp := remote.HostKeyFor(info.HostKeySeed)
	return &Source{Addr: a, Sim: src, Info: info, HostKey: key, Fingerprint: fp}
}

// Dial opens a session to a source as root, with its password.
func (e *Env) Dial(t testing.TB, src *Source, owner store.ID) *remote.Session {
	t.Helper()
	s, err := remote.Dial(context.Background(), e.Agent, owner, remote.Endpoint{
		Host: src.Addr.String(), User: "root", Fingerprint: src.Fingerprint, Password: src.Info.Passwords["root"],
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
