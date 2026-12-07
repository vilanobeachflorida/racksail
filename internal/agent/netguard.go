package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

// A network change that could cut the panel off is applied with a deadline:
// unless it is confirmed in time, the agent puts the previous files back on
// its own, since by then nobody may be able to reach it to ask. The
// previous files are kept in the agent's state, so a restart in between
// still rolls back.

const (
	networkPendingFile = "network-pending.json"
	networkLastFile    = "network-last.json"
)

// lastNetwork is how the last change waiting for confirmation ended, so a
// confirmation sent twice is told apart from one that came too late, and
// the files a change put on probation, by the caller's fingerprint, aren't
// put on probation again unasked once they went back.
type lastNetwork struct {
	Token       string    `json:"token"`
	Outcome     string    `json:"outcome" enum:"confirmed,rolled_back"`
	Fingerprint string    `json:"fingerprint,omitempty"`
	Undone      bool      `json:"undone,omitempty"`
	Time        time.Time `json:"time"`
	// MovedOn is set once files of another fingerprint were in place for
	// good since, as when the caller undid the change: the caller asking
	// for the files that went back after that asks for them anew.
	MovedOn bool `json:"movedOn,omitempty"`
}

// NetworkOutcome is how the last network change waiting for confirmation
// ended.
type NetworkOutcome struct {
	Outcome     string    `json:"outcome" enum:"confirmed,rolled_back" doc:"Whether the change was confirmed or rolled back"`
	Fingerprint string    `json:"fingerprint,omitempty" doc:"The fingerprint ApplyNetworkConfig was given for the files the change put on probation"`
	Undone      bool      `json:"undone,omitempty" doc:"Whether someone rolled it back before its time ran out"`
	Time        time.Time `json:"time" doc:"When it ended"`
}

func (l *lastNetwork) outcome() *NetworkOutcome {
	if l == nil {
		return nil
	}
	return &NetworkOutcome{Outcome: l.Outcome, Fingerprint: l.Fingerprint, Undone: l.Undone, Time: l.Time}
}

// Outcomes of a change waiting for confirmation.
const (
	networkConfirmed  = "confirmed"
	networkRolledBack = "rolled_back"
)

// networkWentBack begins the reason ApplyNetworkConfig refuses the files
// whose change on probation was the last to go back.
const networkWentBack = "these files went back at"

// IsNetworkWentBack reports whether ApplyNetworkConfig refused files because
// their change on probation was the last to go back and the caller didn't
// ask again.
func IsNetworkWentBack(err error) bool {
	return ErrConflict.Is(err) && strings.Contains(err.Error(), networkWentBack)
}

func (rt *Runtime) loadLast(ctx context.Context) (*lastNetwork, error) {
	data, err := rt.readState(ctx, networkLastFile)
	if err != nil || data == nil {
		return nil, err
	}
	var l lastNetwork
	if err := json.Unmarshal(data, &l); err != nil {
		return nil, fmt.Errorf("reading the last network change: %w", err)
	}
	return &l, nil
}

func (rt *Runtime) saveLast(ctx context.Context, p *pendingNetwork, outcome string, undone bool) error {
	return rt.writeLast(ctx, &lastNetwork{Token: p.Token, Outcome: outcome, Fingerprint: p.Fingerprint, Undone: undone, Time: rt.now().UTC()})
}

func (rt *Runtime) writeLast(ctx context.Context, l *lastNetwork) error {
	data, err := json.Marshal(l)
	if err != nil {
		return err
	}
	return rt.writeState(ctx, networkLastFile, data)
}

// wentBack reports the change that went back last when the input would put
// its files on probation again unasked.
func (rt *Runtime) wentBack(ctx context.Context, in NetworkConfigInput) (*lastNetwork, error) {
	if in.Fingerprint == "" || in.Again {
		return nil, nil
	}
	last, err := rt.loadLast(ctx)
	if err != nil || last == nil || last.Outcome != networkRolledBack || last.MovedOn || last.Fingerprint != in.Fingerprint {
		return nil, err
	}
	return last, nil
}

// movedOn records that the files the input names are in place for good
// while no change waits, when they aren't the files that went back last:
// the caller has moved on from those, so asking for them later asks anew.
// Standalone files alone say nothing of what the caller holds.
func (rt *Runtime) movedOn(ctx context.Context, in NetworkConfigInput, pending *pendingNetwork) error {
	if pending != nil || in.StandaloneOnly || in.Fingerprint == "" {
		return nil
	}
	last, err := rt.loadLast(ctx)
	if err != nil || last == nil || last.Outcome != networkRolledBack || last.MovedOn || last.Fingerprint == in.Fingerprint {
		return err
	}
	last.MovedOn = true
	return rt.writeLast(ctx, last)
}

// pendingNetwork is a network change waiting for confirmation.
type pendingNetwork struct {
	Token    string            `json:"token"`
	Deadline time.Time         `json:"deadline"`
	Previous map[string]string `json:"previous"`
	// Fingerprint is the caller's name for the files on probation, which
	// the events of how it ended carry, so the caller records the outcome
	// against what was applied rather than what it holds by then.
	Fingerprint string `json:"fingerprint,omitempty"`
}

// NetworkChange describes an applied change waiting for confirmation.
type NetworkChange struct {
	Token       string    `json:"token" doc:"Pass to ConfirmNetworkConfig to keep the change"`
	Deadline    time.Time `json:"deadline" doc:"When the change is rolled back unless confirmed"`
	Fingerprint string    `json:"fingerprint,omitempty" doc:"The fingerprint ApplyNetworkConfig was given for the files on probation"`
}

func (p *pendingNetwork) change() *NetworkChange {
	if p == nil {
		return nil
	}
	return &NetworkChange{Token: p.Token, Deadline: p.Deadline, Fingerprint: p.Fingerprint}
}

func (rt *Runtime) loadPending(ctx context.Context) (*pendingNetwork, error) {
	data, err := rt.readState(ctx, networkPendingFile)
	if err != nil || data == nil {
		return nil, err
	}
	var p pendingNetwork
	if err := json.Unmarshal(data, &p); err != nil {
		return nil, fmt.Errorf("reading the pending network change: %w", err)
	}
	return &p, nil
}

// applyNetwork applies a configuration, reporting whether anything
// changed and the change waiting for confirmation, if any. Files already in
// place change nothing, whether they wait for confirmation or were kept, so
// applying the same configuration twice, as concurrent reconciles do, never
// conflicts with itself. A change of standalone files alone applies at
// once, and a change waiting meanwhile keeps them when it goes back. Any
// other change waits for confirmation when within isn't zero, and is
// refused while an earlier change still waits, since that change's rollback
// would otherwise undo it later. Files whose change on probation was the
// last to go back, by the caller's fingerprint, are refused too unless the
// caller asks again or other files were in place for good since: a caller
// that hasn't heard yet that they went back would otherwise put them on
// probation once more, cutting the server off again for as long.
func (rt *Runtime) applyNetwork(ctx context.Context, in NetworkConfigInput, within time.Duration) (*NetworkChange, bool, error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	pending, err := rt.loadPending(ctx)
	if err != nil {
		return nil, false, err
	}
	previous, err := rt.backend.Network.Config(ctx)
	if err != nil {
		return nil, false, err
	}
	files := in.target(previous)
	diff := differing(previous, files)
	switch {
	case len(diff) == 0:
		return pending.change(), false, rt.movedOn(ctx, in, pending)
	case !slices.ContainsFunc(diff, func(name string) bool { return !slices.Contains(in.Standalone, name) }):
		if err := rt.backend.Network.ApplyConfig(ctx, files); err != nil {
			if rerr := rt.backend.Network.ApplyConfig(ctx, previous); rerr != nil {
				rt.log.Error("putting the previous network configuration back", "error", rerr)
			}
			return nil, false, err
		}
		if pending != nil {
			for _, name := range diff {
				if data, ok := files[name]; ok {
					pending.Previous[name] = string(data)
				} else {
					delete(pending.Previous, name)
				}
			}
			if err := rt.savePending(ctx, pending); err != nil {
				return nil, false, err
			}
		}
		return pending.change(), true, rt.movedOn(ctx, in, pending)
	case pending != nil:
		return nil, false, ErrConflict.New("op", "ApplyNetworkConfig", "reason", "a network change is waiting to be confirmed until "+pending.Deadline.Format(time.RFC3339))
	case within == 0:
		if err := rt.backend.Network.ApplyConfig(ctx, files); err != nil {
			return nil, true, err
		}
		return nil, true, rt.movedOn(ctx, in, nil)
	}
	if last, err := rt.wentBack(ctx, in); err != nil || last != nil {
		if err == nil {
			err = ErrConflict.New("op", "ApplyNetworkConfig", "reason",
				networkWentBack+" "+last.Time.Format(time.RFC3339)+", so it is put on probation again only when asked to")
		}
		return nil, false, err
	}
	p := &pendingNetwork{Token: newToken(), Deadline: rt.now().Add(within).UTC(), Previous: map[string]string{}, Fingerprint: in.Fingerprint}
	for name, data := range previous {
		p.Previous[name] = string(data)
	}
	// The way back is saved before anything changes.
	if err := rt.savePending(ctx, p); err != nil {
		return nil, false, err
	}
	if err := rt.backend.Network.ApplyConfig(ctx, files); err != nil {
		if rerr := rt.backend.Network.ApplyConfig(ctx, previous); rerr != nil {
			rt.log.Error("putting the previous network configuration back", "error", rerr)
		}
		rt.removeState(ctx, networkPendingFile)
		return nil, false, err
	}
	rt.armRollback(p.Deadline)
	return p.change(), true, nil
}

func (rt *Runtime) savePending(ctx context.Context, p *pendingNetwork) error {
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return rt.writeState(ctx, networkPendingFile, data)
}

// differing lists the files that differ between two configurations, by
// name, including those only one of them has.
func differing(a, b map[string][]byte) []string {
	var out []string
	for name, data := range a {
		if other, ok := b[name]; !ok || !bytes.Equal(data, other) {
			out = append(out, name)
		}
	}
	for name := range b {
		if _, ok := a[name]; !ok {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// maxRollbackRetry is the longest wait between attempts at putting the
// previous network configuration back.
const maxRollbackRetry = 5 * time.Minute

// armRollback starts the timer. The caller holds rt.mu.
func (rt *Runtime) armRollback(deadline time.Time) {
	rt.scheduleRollback(max(deadline.Sub(rt.now()), 0), rt.rollbackRetry)
}

// scheduleRollback rolls the pending change back after wait. While putting
// the previous files back fails, such as when networkctl can't reach
// networkd for a moment, it tries again, waiting twice as long each time up
// to maxRollbackRetry: the change was never confirmed, so nobody may be
// able to reach the server to fix it. The caller holds rt.mu.
func (rt *Runtime) scheduleRollback(wait, retry time.Duration) {
	if rt.rollback != nil {
		rt.rollback.Stop()
	}
	rt.rollback = time.AfterFunc(wait, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		err := rt.rollbackNetwork(ctx)
		if err == nil {
			return
		}
		rt.log.Error("rolling back the network change failed; trying again", "error", err, "in", retry)
		rt.mu.Lock()
		defer rt.mu.Unlock()
		rt.scheduleRollback(retry, min(retry*2, maxRollbackRetry))
	})
}

// confirmNetwork keeps a pending change, reporting whether it was still
// waiting. Confirming a change that was already kept changes nothing; one
// that was rolled back, or anything without a change waiting, is a
// conflict, so a confirmation that came too late is never taken for one
// that worked. In check mode nothing changes.
func (rt *Runtime) confirmNetwork(ctx context.Context, token string, check bool) (bool, error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	pending, err := rt.loadPending(ctx)
	if err != nil {
		return false, err
	}
	if pending == nil {
		last, err := rt.loadLast(ctx)
		switch {
		case err != nil:
			return false, err
		case last != nil && last.Token == token && last.Outcome == networkConfirmed:
			return false, nil
		case last != nil && last.Token == token && last.Outcome == networkRolledBack:
			return false, ErrConflict.New("op", "ConfirmNetworkConfig", "reason",
				"the change wasn't confirmed in time and was rolled back at "+last.Time.Format(time.RFC3339))
		}
		return false, ErrConflict.New("op", "ConfirmNetworkConfig", "reason", "no network change is waiting to be confirmed")
	}
	if pending.Token != token {
		return false, ErrConflict.New("op", "ConfirmNetworkConfig", "reason", "the token is for another network change")
	}
	if !rt.now().Before(pending.Deadline) {
		// The rollback is due, or waiting to be tried again.
		return false, ErrConflict.New("op", "ConfirmNetworkConfig", "reason",
			"the time to confirm ran out at "+pending.Deadline.Format(time.RFC3339)+", so the change is being rolled back")
	}
	if check {
		return true, nil
	}
	if rt.rollback != nil {
		rt.rollback.Stop()
		rt.rollback = nil
	}
	if err := rt.saveLast(ctx, pending, networkConfirmed, false); err != nil {
		return false, err
	}
	if err := rt.removeState(ctx, networkPendingFile); err != nil {
		return false, err
	}
	rt.events.publish(Event{Type: EventNetworkConfirmed, Time: rt.now().UTC(), Token: pending.Token, Fingerprint: pending.Fingerprint})
	return true, nil
}

// rollbackNetwork puts the previous files back.
func (rt *Runtime) rollbackNetwork(ctx context.Context) error {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	pending, err := rt.loadPending(ctx)
	if err != nil || pending == nil {
		return err
	}
	previous := map[string][]byte{}
	for name, content := range pending.Previous {
		previous[name] = []byte(content)
	}
	if err := rt.backend.Network.ApplyConfig(ctx, previous); err != nil {
		return err
	}
	rt.rollback = nil
	if err := rt.saveLast(ctx, pending, networkRolledBack, false); err != nil {
		return err
	}
	if err := rt.removeState(ctx, networkPendingFile); err != nil {
		return err
	}
	rt.log.Warn("the network change wasn't confirmed in time, so the previous configuration is back")
	rt.events.publish(Event{
		Type: EventNetworkRolledBack, Time: rt.now().UTC(), Token: pending.Token, Fingerprint: pending.Fingerprint,
		Message: "The network change wasn't confirmed in time and was rolled back.",
	})
	return nil
}

// recoverNetwork handles a change left pending by an earlier run: one still
// within its time gets its timer back, and one past it is rolled back now,
// or retried until that works.
func (rt *Runtime) recoverNetwork(ctx context.Context) error {
	rt.mu.Lock()
	pending, err := rt.loadPending(ctx)
	if err != nil || pending == nil {
		rt.mu.Unlock()
		return err
	}
	if rt.now().Before(pending.Deadline) {
		rt.armRollback(pending.Deadline)
		rt.mu.Unlock()
		return nil
	}
	rt.mu.Unlock()
	if err := rt.rollbackNetwork(ctx); err != nil {
		rt.mu.Lock()
		rt.scheduleRollback(rt.rollbackRetry, min(rt.rollbackRetry*2, maxRollbackRetry))
		rt.mu.Unlock()
		return err
	}
	return nil
}

// networkStatus reports the pending change, if any, and how the last one
// ended.
func (rt *Runtime) networkStatus(ctx context.Context) (NetworkStatus, error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	pending, err := rt.loadPending(ctx)
	if err != nil {
		return NetworkStatus{}, err
	}
	last, err := rt.loadLast(ctx)
	if err != nil {
		return NetworkStatus{}, err
	}
	return NetworkStatus{Pending: pending.change(), Last: last.outcome()}, nil
}

// networkFiles converts the input files to what the adapter takes.
func networkFiles(files map[string]string) map[string][]byte {
	out := make(map[string][]byte, len(files))
	for name, content := range files {
		out[name] = []byte(content)
	}
	return out
}
