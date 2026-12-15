package shares

import (
	"context"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Who the server is announced to, as ErrNotAnnounced names them.
const (
	toMacs    = "macs"
	toWindows = "windows"
)

// announcer is what announces the server to one kind of computer: the last
// steps of a share's plan set it up.
type announcer struct {
	to    string
	steps []agent.Step
}

// announceSteps keep the server announced to the computers around it
// while a share is reached over SMB: to Macs by Avahi, with the shares
// Time Machine backs up to, and to Windows by wsdd, each unless the
// settings turn it off. quiet stops what announces nothing, but an Avahi
// the module didn't install, that announces something else, or that
// another module uses keeps running without the shares' service. announce
// sets up the rest, which a share works without: a plan has it last, for
// cutAnnouncers to take off again.
func (m *Module) announceSteps(ctx context.Context, req reconcile.Request, w world) (quiet, announce []agent.Step, err error) {
	man := m.Manifest()
	if w.uses(smb) && w.Settings.announceMacs() {
		install, err := modules.InstallSteps(ctx, req.Read, man, upstreamAvahi, modules.Install{})
		if err != nil {
			return nil, nil, err
		}
		announce = append(announce, ClaimAvahi.Titled("Note whether Racksail installs Avahi", agent.Empty{}))
		announce = append(announce, install...)
		announce = append(announce,
			ApplyBonjour.Titled("Announce the shares to Macs", BonjourInput{TimeMachine: w.bonjourShares()}),
			agent.EnableUnits.Step(agent.UnitsInput{Names: []string{avahiUnit}}),
			agent.StartUnit.Titled("Start Avahi", agent.UnitInput{Name: avahiUnit}),
		)
	} else {
		quiet = append(quiet, RemoveBonjour.Titled("Stop announcing the shares to Macs", agent.Empty{}))
		used, err := m.usedElsewhere(ctx, req.Read, avahiUnit)
		if err != nil {
			return nil, nil, err
		}
		if !used {
			quiet = append(quiet, ReleaseAvahi.Titled("Stop Avahi, which announces nothing now", agent.Empty{}))
		}
	}
	if w.uses(smb) && w.Settings.announceWindows() {
		announce = append(announce,
			InstallWSDD.Titled("Install wsdd "+wsddRelease.Version, agent.Empty{}),
			agent.InstallPackages.Titled("Install Python, which runs wsdd", agent.InstallPackagesInput{Packages: []system.PackageRequest{{Name: pythonPackage}}}),
			StopServices.Titled("Keep a wsdd of Debian's stopped", UnitsInput{Units: []string{debianWSDDUnit}}),
			agent.EnsureUser.Titled("Make wsdd's user", agent.EnsureUserInput{
				Name: wsddUser, System: true, Locked: true, Home: "/nonexistent", Comment: "Racksail WS-Discovery",
			}),
			ApplyWSDD.Titled("Announce the server to Windows", WSDDInput{Workgroup: w.Settings.Workgroup}),
			agent.EnableUnits.Step(agent.UnitsInput{Names: []string{wsddUnit}}),
			agent.StartUnit.Titled("Start wsdd", agent.UnitInput{Name: wsddUnit}),
		)
	} else {
		quiet = append(quiet,
			agent.RemoveUnit.Titled("Stop announcing the server to Windows", agent.UnitInput{Name: wsddUnit}),
			agent.DeleteUser.Step(agent.DeleteUserInput{Name: wsddUser}),
		)
	}
	return quiet, announce, nil
}

// cutAnnouncers takes what announceSteps put last in a plan off its steps:
// Avahi's from ClaimAvahi on and wsdd's from InstallWSDD on.
func cutAnnouncers(steps []agent.Step) ([]agent.Step, []announcer) {
	var out []announcer
	for _, a := range []struct{ to, first string }{{toWindows, InstallWSDD.Name()}, {toMacs, ClaimAvahi.Name()}} {
		if i := slices.IndexFunc(steps, func(s agent.Step) bool { return s.Op == a.first }); i >= 0 {
			out = append(out, announcer{to: a.to, steps: steps[i:]})
			steps = steps[:i]
		}
	}
	slices.Reverse(out)
	return steps, out
}

// announceAgain is how long an announcer that couldn't be set up is left
// alone. Every share's plan sets up both, so without it a pass over the
// shares would wait for a download that doesn't come once for each share.
const announceAgain = 30 * time.Second

// failedAnnouncer is when and why an announcer couldn't be set up.
type failedAnnouncer struct {
	at  time.Time
	err error
}

// announce sets up what announces the server, each announcer on its own,
// and returns why those that couldn't be set up weren't, by who they
// announce it to. Shares are reached by the server's address all the same,
// so that is no error: one means the reconcile was stopped or the agent is
// out of reach, which says nothing about the announcers.
func (m *Module) announce(ctx context.Context, announcers []announcer, ex reconcile.Executor) (map[string]*i18n.Error, error) {
	why := map[string]*i18n.Error{}
	for _, a := range announcers {
		m.mu.Lock()
		failed, held := m.unannounced[a.to]
		m.mu.Unlock()
		if !held || time.Since(failed.at) >= announceAgain {
			_, err := ex.Run(ctx, a.steps)
			if err != nil && (ctx.Err() != nil || agent.ErrUnreachable.Is(err)) {
				return nil, err
			}
			failed = failedAnnouncer{at: time.Now(), err: err}
			m.mu.Lock()
			if err == nil {
				delete(m.unannounced, a.to)
			} else {
				m.unannounced[a.to] = failed
			}
			m.mu.Unlock()
			if svc := m.services(); err != nil && svc != nil && svc.Log != nil {
				svc.Log.Warn("the server couldn't be announced; its shares work without, and it is tried again", "to", a.to, "error", err)
			}
		}
		if failed.err != nil {
			why[a.to] = i18n.From(failed.err)
		}
	}
	return why, nil
}

// notAnnounced says who the server isn't announced to and why, from what
// announce returned, or returns nil when nobody is left out. The reasons
// keep their own codes, so the screens say all of it in the person's
// language.
func notAnnounced(why map[string]*i18n.Error) *i18n.Error {
	coded := func(e *i18n.Error) map[string]any {
		return map[string]any{"code": e.Code, "message": e.Message, "params": e.Params}
	}
	switch macs, windows := why[toMacs], why[toWindows]; {
	case macs != nil && windows != nil:
		e := ErrAnnouncedToNobody.New("macs", macs.Message, "windows", windows.Message)
		e.Params["macs"], e.Params["windows"] = coded(macs), coded(windows)
		return e
	case macs != nil:
		e := ErrNotAnnounced.New("to", toMacs, "reason", macs.Message)
		e.Params["reason"] = coded(macs)
		return e
	case windows != nil:
		e := ErrNotAnnounced.New("to", toWindows, "reason", windows.Message)
		e.Params["reason"] = coded(windows)
		return e
	}
	return nil
}
