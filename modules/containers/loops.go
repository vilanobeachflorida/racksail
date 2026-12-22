package containers

import (
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A container that keeps stopping, as one whose program can't start does,
// runs for a moment each time its engine starts it again, so an engine
// that answers "running" says little about whether it works. The watch
// counts how often each engine started its containers again on its own:
// one that should run and was started again loopRestarts times in
// loopWindow keeps stopping, which its owner's status says, with what it
// last wrote, until a whole window the watch looked at passes with fewer.

// How the watch tells a container that keeps stopping.
const (
	// loopRestarts is how often an engine starts a container again on its
	// own before it counts as one that keeps stopping: as it starts, and
	// in loopWindow once it ran.
	loopRestarts = 3
	// loopWindow is how far back the restarts that count go.
	loopWindow = 15 * time.Minute
	// loopMemory is how far back the watch keeps what it read.
	loopMemory = 30 * time.Minute
)

// restartMark is how often an engine had started a container again on its
// own when the watch looked.
type restartMark struct {
	at    time.Time
	count int
}

// restartLoop is a container that keeps stopping: what it last wrote when
// the watch found it does.
type restartLoop struct {
	said string
}

// restarted records how often the engine had started a container again
// when the watch looked, and returns how often it did in the last
// loopWindow, and whether the watch has looked at it for that long. An
// engine counts again from a start by hand, as Docker does.
func (w *watched) restarted(count int, now time.Time) (recent int, whole bool) {
	if n := len(w.restarts); n > 0 && count < w.restarts[n-1].count {
		w.restarts = nil
	}
	w.restarts = append(w.restarts, restartMark{at: now, count: count})
	for len(w.restarts) > 1 && now.Sub(w.restarts[0].at) > loopMemory {
		w.restarts = w.restarts[1:]
	}
	for _, mk := range w.restarts {
		if now.Sub(mk.at) <= loopWindow {
			recent = max(recent, count-mk.count)
		}
	}
	return recent, now.Sub(w.restarts[0].at) >= loopWindow
}

// looping says whether a container keeps stopping, from whether it did
// when the watch last looked and the restarts it counted since.
func looping(was bool, recent int, whole bool) bool {
	switch {
	case recent >= loopRestarts:
		return true
	case whole:
		return false
	}
	return was
}

// loopKey names a container of an engine in what the watch keeps.
func loopKey(e system.EngineRef, name string) string { return e.String() + "/" + name }

// loop reports whether the watch found that a container keeps stopping,
// and whether it has looked at the container since the panel started.
func (h *healthWatch) loop(e system.EngineRef, name string) (*restartLoop, bool) {
	h.loopMu.Lock()
	defer h.loopMu.Unlock()
	l, seen := h.loops[loopKey(e, name)]
	return l, seen
}

// setLoop records what the watch found of a container: nil while it stays
// up. Reconciles read it while the watch looks, so it has a lock of its
// own, and what the watch counted before an apply made the container
// again, which the watch finds only once it looks again, says nothing.
func (h *healthWatch) setLoop(key string, l *restartLoop) {
	h.loopMu.Lock()
	defer h.loopMu.Unlock()
	if !h.remadeKeys[key] {
		h.loops[key] = l
	}
}

// remade forgets what the watch counted of a container an apply made
// again, as when its settings changed: its restarts count from then on.
func (h *healthWatch) remade(e system.EngineRef, name string) {
	h.loopMu.Lock()
	defer h.loopMu.Unlock()
	key := loopKey(e, name)
	h.loops[key] = nil
	h.remadeKeys[key] = true
}

// takeRemade reports whether an apply made a container again since the
// watch last looked, forgetting that it did.
func (h *healthWatch) takeRemade(key string) bool {
	h.loopMu.Lock()
	defer h.loopMu.Unlock()
	remade := h.remadeKeys[key]
	delete(h.remadeKeys, key)
	return remade
}

// remadeBy reports whether a container was made, anew or again, as it was
// ensured.
func remadeBy(cr ContainerResult) bool {
	return slices.ContainsFunc(cr.Effects, func(e system.Effect) bool {
		return e.Type == system.EffectProcess && (e.Action == "create" || e.Action == "recreate")
	})
}

// forgetLoop forgets a container the watch no longer looks at.
func (h *healthWatch) forgetLoop(key string) {
	h.loopMu.Lock()
	defer h.loopMu.Unlock()
	delete(h.loops, key)
	delete(h.remadeKeys, key)
}

// restartingOf returns the container a status says keeps stopping, and
// what it last wrote, as a panel that ran before this one recorded it.
func restartingOf(st store.Status) (string, *restartLoop) {
	if st.Code != ErrRestarting.Code && st.Code != ErrRestartingSaid.Code {
		return "", nil
	}
	name, _ := st.Params["container"].(string)
	said, _ := st.Params["lines"].(string)
	return name, &restartLoop{said: said}
}

// restartLoopOf is what the watch says of a container that should run:
// whether it keeps stopping, and while the watch has yet to look at it
// since the panel started, what the status from before said.
func (h *healthWatch) restartLoopOf(e system.EngineRef, name string, before store.Status) *restartLoop {
	l, seen := h.loop(e, name)
	if !seen {
		if was, kept := restartingOf(before); was == name {
			return kept
		}
	}
	return l
}

// degradeRestarting says, of a status whose settings were applied, that
// the resource is degraded while one of the containers that should run
// keeps stopping, with what it last wrote. The watch has the owner
// reconciled again as soon as a container starts or stops doing so.
func degradeRestarting(status *store.Status, running bool, loops map[string]*restartLoop, names ...string) {
	if !running || status.Phase != store.PhaseReady {
		return
	}
	for _, name := range names {
		l := loops[name]
		if l == nil {
			continue
		}
		var e *i18n.Error
		if said := strings.TrimSpace(l.said); said != "" {
			e = i18n.From(ErrRestartingSaid.New("container", name, "lines", said))
		} else {
			e = i18n.From(ErrRestarting.New("container", name))
		}
		status.Phase, status.Message, status.Code, status.Params = store.PhaseDegraded, e.Message, e.Code, e.Params
		return
	}
}
