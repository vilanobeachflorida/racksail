package files

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// noYama is a kernel built without Yama.
type noYama struct{ system.Sysctl }

func (n noYama) Get(ctx context.Context, key string) (string, error) {
	if strings.HasPrefix(key, "kernel.yama.") {
		return "", fmt.Errorf("sysctl %s: %w", key, system.ErrNotFound)
	}
	return n.Sysctl.Get(ctx, key)
}

// touches reports whether effects name a change of target.
func touches(effects []system.Effect, typ system.EffectType, target string) bool {
	for _, e := range effects {
		if e.Type == typ && e.Target == target {
			return true
		}
	}
	return false
}

// A shell login's sign-ins run as the account's user outside its sandbox,
// so before there is one, the account's programs are kept from tracing
// what they didn't start, now and after a reboot: Yama's ptrace scope goes
// up to 1 and never down, and a kernel without Yama gets no shell login.
func TestShellLoginsRestrictTracing(t *testing.T) {
	e := newEnv(t)
	b := e.Machine.Backend()
	scope := func() string {
		t.Helper()
		v, err := b.Sysctl.Get(ctx, ptraceScope)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	login := e.slug + "-shell"
	shell := LoginInput{Account: e.slug, Login: login, Kind: LoginShell, Keys: []string{testKey}}

	// An SFTP login is kept to its jail and leaves tracing as it is.
	if _, err := EnsureLogin.Call(ctx, e.Agent, LoginInput{Account: e.slug, Login: e.slug + "-ftp", Kind: LoginSFTP, Keys: []string{testKey}}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if scope() != "0" || e.exists(ptraceFile) {
		t.Fatalf("an SFTP login set the scope to %s", scope())
	}

	// Without Yama nothing would keep them off, so there's no shell login.
	bare := *b
	bare.Sysctl = noYama{b.Sysctl}
	if _, err := EnsureLogin.Call(ctx, agent.NewLocal(&bare, nil), shell, agent.CallOptions{}); !ErrNoYama.Is(err) {
		t.Errorf("a kernel without Yama got a shell login: %v", err)
	}
	if _, err := b.Logins.Lookup(ctx, login); err == nil || e.exists(ptraceFile) {
		t.Error("the shell login was set up without Yama")
	}

	// A preview says what would change and changes nothing.
	res, err := EnsureLogin.Call(ctx, e.Agent, shell, agent.CallOptions{Check: true})
	if err != nil {
		t.Fatal(err)
	}
	if !touches(res.Effects, system.EffectKernel, ptraceScope) || !touches(res.Effects, system.EffectFile, ptraceFile) {
		t.Errorf("the preview says %+v", res.Effects)
	}
	if scope() != "0" || e.exists(ptraceFile) {
		t.Error("the preview changed the scope")
	}

	if _, err := EnsureLogin.Call(ctx, e.Agent, shell, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if scope() != "1" || e.file(t, ptraceFile) != string(ptraceContent) {
		t.Errorf("the scope is %s, and %s says %q", scope(), ptraceFile, e.file(t, ptraceFile))
	}
	res, err = EnsureLogin.Call(ctx, e.Agent, shell, agent.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if touches(res.Effects, system.EffectKernel, ptraceScope) || touches(res.Effects, system.EffectFile, ptraceFile) {
		t.Errorf("setting the login up again did %+v", res.Effects)
	}

	// A stricter scope an admin chose stays.
	if err := b.Sysctl.Set(ctx, ptraceScope, "2"); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureLogin.Call(ctx, e.Agent, shell, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if scope() != "2" {
		t.Errorf("the scope went down to %s", scope())
	}
}
