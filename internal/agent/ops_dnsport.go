package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

const (
	resolvedUnit = "systemd-resolved.service"
	// resolvedDropIns has systemd-resolved's settings. Each user of port 53
	// has a file of its own there, so the port goes back to systemd-resolved
	// when the last of them is gone.
	resolvedDropIns = "/etc/systemd/resolved.conf.d"
	resolvConf      = "/etc/resolv.conf"
)

// Who may answer on port 53 in systemd-resolved's place.
const (
	DNSPortContainers = "containers"
	DNSPortKnot       = "knot"
)

// resolvedStubs are the addresses systemd-resolved answers programs on.
var resolvedStubs = []string{"127.0.0.53", "127.0.0.54"}

// ErrResolverFixed keeps a server from losing the resolver it was given by
// hand.
var ErrResolverFixed = i18n.Define("agent.resolver_fixed", http.StatusConflict,
	"Port 53 can't be taken on every address of this server: its {file} was written by hand and has it ask {address}, which systemd-resolved answers there. Give the service one of the server's addresses instead, or have that file name another DNS server.")

// DNSPortInput says who answers on port 53 of every address of the server.
type DNSPortInput struct {
	For   string `json:"for" enum:"containers,knot" doc:"Who answers there: containers or knot, the server's own zones"`
	Taken bool   `json:"taken" doc:"Whether it answers on port 53 of every address; systemd-resolved gets its own back once nothing does"`
}

// Validate implements Input.
func (in DNSPortInput) Validate() error {
	if in.For != DNSPortContainers && in.For != DNSPortKnot {
		return fmt.Errorf("nothing called %q answers on port 53", in.For)
	}
	return nil
}

func (in DNSPortInput) file() string { return resolvedDropIns + "/racksail-" + in.For + ".conf" }

func dnsPortSettings() []byte {
	return []byte("# Written by Racksail, since something else on this server answers on port 53\n" +
		"# of every address. Racksail removes it when nothing does any more.\n" +
		"[Resolve]\nDNSStubListener=no\n")
}

// TakeDNSPort lets something answer on port 53 of every address of the
// server, where systemd-resolved has it on two loopback addresses.
var TakeDNSPort = Register(Def[DNSPortInput, Result]{
	Name:    "TakeDNSPort",
	Summary: "Let something answer on port 53 of every address",
	Description: "Turns off the listener systemd-resolved has on port 53 of 127.0.0.53 and 127.0.0.54, which keeps everything else from " +
		"answering on that port of every address, or turns it on again. The server's own programs then ask the DNS servers of its " +
		"network directly. It is refused while a resolv.conf written by hand names that listener.",
	Effects: func(in DNSPortInput) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: "restart", Target: resolvedUnit}}
	},
	Run: func(ctx context.Context, env *Env, in DNSPortInput) (Result, error) {
		st, err := env.System.Units.Status(ctx, resolvedUnit)
		if err != nil {
			return Result{}, err
		}
		files := env.System.Files
		current, err := files.ReadFile(ctx, in.file(), 1<<20)
		if err != nil && !errors.Is(err, system.ErrNotFound) {
			return Result{}, err
		}
		there := err == nil
		effect := system.Effect{Type: system.EffectFile, Action: "write", Target: in.file()}
		switch {
		case in.Taken && (st.LoadState == "not-found" || there && bytes.Equal(current, dnsPortSettings())):
			return Unchanged(), nil
		case in.Taken:
			if address, err := fixedStub(ctx, files); err != nil {
				return Result{}, err
			} else if address != "" {
				return Result{}, ErrResolverFixed.New("file", resolvConf, "address", address)
			}
		case !there:
			return Unchanged(), nil
		default:
			effect.Action = "delete"
		}
		effects := []system.Effect{effect}
		if st.Active() {
			effects = append(effects, system.Effect{Type: system.EffectService, Action: "restart", Target: resolvedUnit})
		}
		if env.Check {
			return Changed(effects...), nil
		}
		if in.Taken {
			if err = mkdirParents(ctx, files, in.file()); err == nil {
				err = files.WriteFile(ctx, in.file(), dnsPortSettings(), 0o644, system.Owner{})
			}
		} else {
			err = files.Remove(ctx, in.file())
		}
		if err != nil {
			return Result{}, err
		}
		// A resolver that is stopped reads its settings when it starts.
		if st.Active() {
			if err := env.System.Units.Restart(ctx, resolvedUnit); err != nil {
				return Result{}, err
			}
		}
		return Changed(effects...), nil
	},
})

// fixedStub returns the address of systemd-resolved's listener that a
// resolv.conf someone wrote by hand names. The link Debian makes leads to a
// file systemd-resolved writes itself, and which names the network's DNS
// servers instead once the listener is off.
func fixedStub(ctx context.Context, files system.Files) (string, error) {
	info, err := files.Stat(ctx, resolvConf)
	if errors.Is(err, system.ErrNotFound) || err == nil && info.IsSymlink() {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	data, err := files.ReadFile(ctx, resolvConf, 1<<20)
	if err != nil {
		return "", err
	}
	for line := range strings.Lines(string(data)) {
		if f := strings.Fields(line); len(f) >= 2 && f[0] == "nameserver" && slices.Contains(resolvedStubs, f[1]) {
			return f[1], nil
		}
	}
	return "", nil
}
