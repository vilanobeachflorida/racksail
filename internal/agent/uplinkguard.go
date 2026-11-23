package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A change to the server's uplink made at its console waits to be kept,
// like a network change from the panel: unless the admin at the console
// keeps it in time, the previous files come back on their own. The way
// back is kept in the agent's state before anything changes, so the change
// never outlives its deadline because the console was signed out of,
// restarted or stopped: the runtime of the console's own process puts the
// files back at the deadline, a console started again picks the change up
// with RecoverUplink, and the agent's periodic check puts back what is
// still waiting well past its deadline, when no console was there to.

const (
	uplinkPendingFile = "uplink-pending.json"
	uplinkLastFile    = "uplink-last.json"
	// uplinkGrace is how long past its deadline a change waits before the
	// agent's periodic check puts the previous files back. Within it the
	// console that made the change does so itself, and nothing can keep
	// the change any more, so the two never disagree.
	uplinkGrace = 30 * time.Second
)

// pendingUplink is a change to the uplink waiting to be kept.
type pendingUplink struct {
	Token    string            `json:"token"`
	Deadline time.Time         `json:"deadline"`
	Previous map[string]string `json:"previous"`
	By       string            `json:"by,omitempty"`
	Summary  string            `json:"summary,omitempty"`
}

func (p *pendingUplink) change() *UplinkChange {
	if p == nil {
		return nil
	}
	return &UplinkChange{Token: p.Token, Deadline: p.Deadline, By: p.By, Summary: p.Summary}
}

// UplinkChange is a change to the server's uplink waiting to be kept.
type UplinkChange struct {
	Token    string    `json:"token" doc:"Pass to ConfirmUplink to keep the change, or to RollBackUplink to undo it now"`
	Deadline time.Time `json:"deadline" doc:"When the previous files come back unless the change is kept"`
	By       string    `json:"by,omitempty" doc:"The admin who made the change at the console"`
	Summary  string    `json:"summary,omitempty" doc:"What the change is, as the console describes it"`
}

// UplinkOutcome is how the last change to the uplink that waited to be
// kept ended.
type UplinkOutcome struct {
	Token   string    `json:"token" doc:"The change's token"`
	Outcome string    `json:"outcome" enum:"confirmed,rolled_back" doc:"confirmed when it was kept, rolled_back when the previous files came back"`
	Undone  bool      `json:"undone,omitempty" doc:"Whether someone put the previous files back before the time to keep the change ran out"`
	By      string    `json:"by,omitempty" doc:"The admin who made the change"`
	Time    time.Time `json:"time" doc:"When it ended"`
}

// UplinkStatus is the change to the uplink waiting to be kept, if any, and
// how the last one ended.
type UplinkStatus struct {
	Pending *UplinkChange  `json:"pending,omitempty" doc:"The change waiting to be kept"`
	Last    *UplinkOutcome `json:"last,omitempty" doc:"How the last change that waited to be kept ended"`
}

func (rt *Runtime) loadUplinkPending(ctx context.Context) (*pendingUplink, error) {
	data, err := rt.readState(ctx, uplinkPendingFile)
	if err != nil || data == nil {
		return nil, err
	}
	var p pendingUplink
	if err := json.Unmarshal(data, &p); err != nil {
		return nil, fmt.Errorf("reading the uplink change waiting to be kept: %w", err)
	}
	return &p, nil
}

func (rt *Runtime) loadUplinkLast(ctx context.Context) (*UplinkOutcome, error) {
	data, err := rt.readState(ctx, uplinkLastFile)
	if err != nil || data == nil {
		return nil, err
	}
	var l UplinkOutcome
	if err := json.Unmarshal(data, &l); err != nil {
		return nil, fmt.Errorf("reading how the last uplink change ended: %w", err)
	}
	return &l, nil
}

// endUplink records how the change waiting ended and forgets it. The
// caller holds rt.mu.
func (rt *Runtime) endUplink(ctx context.Context, p *pendingUplink, outcome string, undone bool) error {
	if rt.uplinkTimer != nil {
		rt.uplinkTimer.Stop()
		rt.uplinkTimer = nil
	}
	data, err := json.Marshal(UplinkOutcome{Token: p.Token, Outcome: outcome, Undone: undone, By: p.By, Time: rt.now().UTC()})
	if err != nil {
		return err
	}
	if err := rt.writeState(ctx, uplinkLastFile, data); err != nil {
		return err
	}
	return rt.removeState(ctx, uplinkPendingFile)
}

// applyUplink puts the uplink's files in place. With within, the previous
// files are kept first and come back at the deadline unless the change is
// kept; a change while another waits is refused, since that one's way back
// would undo it. Files already in place change nothing.
func (rt *Runtime) applyUplink(ctx context.Context, in UplinkInput, within time.Duration) (UplinkResult, error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	pending, err := rt.loadUplinkPending(ctx)
	if err != nil {
		return UplinkResult{}, err
	}
	current, err := readUplink(ctx, rt.backend)
	if err != nil {
		return UplinkResult{}, err
	}
	if maps.Equal(current, in.Files) {
		return UplinkResult{Previous: current, Pending: pending.change()}, nil
	}
	if pending != nil {
		return UplinkResult{}, ErrConflict.New("op", "ApplyUplink", "reason",
			"a change to the uplink is waiting to be kept until "+pending.Deadline.Format(time.RFC3339))
	}
	effects := uplinkEffects(current, in.Files)
	if within == 0 {
		if err := writeUplink(ctx, rt.backend, current, in.Files); err != nil {
			return UplinkResult{}, err
		}
		return UplinkResult{Result: Changed(effects...), Previous: current}, nil
	}
	p := &pendingUplink{Token: newToken(), Deadline: rt.now().Add(within).UTC(), Previous: current, By: in.By, Summary: in.Summary}
	data, err := json.Marshal(p)
	if err != nil {
		return UplinkResult{}, err
	}
	// The way back is kept before anything changes.
	if err := rt.writeState(ctx, uplinkPendingFile, data); err != nil {
		return UplinkResult{}, err
	}
	if err := writeUplink(ctx, rt.backend, current, in.Files); err != nil {
		if now, rerr := readUplink(ctx, rt.backend); rerr == nil {
			if rerr := writeUplink(ctx, rt.backend, now, current); rerr != nil {
				rt.log.Error("putting the previous uplink back", "error", rerr)
			}
		}
		if rerr := rt.removeState(ctx, uplinkPendingFile); rerr != nil {
			rt.log.Error("forgetting the uplink change that failed", "error", rerr)
		}
		return UplinkResult{}, err
	}
	rt.scheduleUplinkRollback(within, rt.rollbackRetry)
	return UplinkResult{Result: Changed(effects...), Previous: current, Pending: p.change()}, nil
}

// scheduleUplinkRollback puts the previous files back after wait, trying
// again while that fails, as a network rollback does. The caller holds
// rt.mu.
func (rt *Runtime) scheduleUplinkRollback(wait, retry time.Duration) {
	if rt.uplinkTimer != nil {
		rt.uplinkTimer.Stop()
	}
	rt.uplinkTimer = time.AfterFunc(wait, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		_, err := rt.rollbackUplink(ctx, 0)
		if err == nil {
			return
		}
		rt.log.Error("putting the previous uplink back failed; trying again", "error", err, "in", retry)
		rt.mu.Lock()
		defer rt.mu.Unlock()
		rt.scheduleUplinkRollback(retry, min(retry*2, maxRollbackRetry))
	})
}

// rollbackUplink puts the previous files back when a change waits and is
// at least grace past its deadline, or whenever one waits with no grace,
// as its own timer does. It reports whether it did.
func (rt *Runtime) rollbackUplink(ctx context.Context, grace time.Duration) (bool, error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	p, err := rt.loadUplinkPending(ctx)
	if err != nil || p == nil {
		return false, err
	}
	if grace > 0 && rt.now().Before(p.Deadline.Add(grace)) {
		return false, nil
	}
	current, err := readUplink(ctx, rt.backend)
	if err != nil {
		return false, err
	}
	if err := writeUplink(ctx, rt.backend, current, p.Previous); err != nil {
		return false, err
	}
	if err := rt.endUplink(ctx, p, networkRolledBack, false); err != nil {
		return false, err
	}
	rt.log.Warn("the change to the uplink wasn't kept in time, so the previous one is back", "by", p.By)
	rt.events.publish(Event{
		Type: EventUplinkRolledBack, Time: rt.now().UTC(), Token: p.Token, By: p.By,
		Message: "The change to the server's uplink made at its console wasn't kept in time, so the previous one is back.",
	})
	return true, nil
}

// confirmUplink keeps the change waiting, reporting whether it still
// waited. Keeping one that was kept already changes nothing; one that
// came back, or anything when no change waits, is a conflict. In check
// mode nothing changes.
func (rt *Runtime) confirmUplink(ctx context.Context, token string, check bool) (bool, error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	p, err := rt.loadUplinkPending(ctx)
	if err != nil {
		return false, err
	}
	if p == nil || p.Token != token {
		return false, rt.uplinkEnded(ctx, "ConfirmUplink", token, networkConfirmed)
	}
	if !rt.now().Before(p.Deadline) {
		return false, ErrConflict.New("op", "ConfirmUplink", "reason",
			"the time to keep the change ran out at "+p.Deadline.Format(time.RFC3339)+", so the previous uplink is coming back")
	}
	if check {
		return true, nil
	}
	return true, rt.endUplink(ctx, p, networkConfirmed, false)
}

// rollBackUplinkNow puts the previous files back before the deadline,
// reporting whether the change still waited. One that came back already
// changes nothing; one that was kept, or anything when no change waits, is
// a conflict. In check mode nothing changes.
func (rt *Runtime) rollBackUplinkNow(ctx context.Context, token string, check bool) (bool, error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	p, err := rt.loadUplinkPending(ctx)
	if err != nil {
		return false, err
	}
	if p == nil || p.Token != token {
		return false, rt.uplinkEnded(ctx, "RollBackUplink", token, networkRolledBack)
	}
	if check {
		return true, nil
	}
	current, err := readUplink(ctx, rt.backend)
	if err != nil {
		return false, err
	}
	if err := writeUplink(ctx, rt.backend, current, p.Previous); err != nil {
		return false, err
	}
	if err := rt.endUplink(ctx, p, networkRolledBack, true); err != nil {
		return false, err
	}
	rt.events.publish(Event{
		Type: EventUplinkRolledBack, Time: rt.now().UTC(), Token: p.Token, By: p.By, Undone: true,
		Message: "The change to the server's uplink made at its console was undone before it was kept.",
	})
	return true, nil
}

// uplinkEnded answers a token that names no change waiting: nil when the
// change already ended the way asked for, a conflict otherwise. The caller
// holds rt.mu.
func (rt *Runtime) uplinkEnded(ctx context.Context, op, token, want string) error {
	last, err := rt.loadUplinkLast(ctx)
	switch {
	case err != nil:
		return err
	case last != nil && last.Token == token && last.Outcome == want:
		return nil
	case last != nil && last.Token == token && last.Outcome == networkConfirmed:
		return ErrConflict.New("op", op, "reason", "the change was kept at "+last.Time.Format(time.RFC3339))
	case last != nil && last.Token == token:
		return ErrConflict.New("op", op, "reason", "the change wasn't kept in time and the previous uplink came back at "+last.Time.Format(time.RFC3339))
	}
	return ErrConflict.New("op", op, "reason", "no change to the uplink is waiting to be kept")
}

// uplinkStatus reports the change waiting and how the last one ended.
func (rt *Runtime) uplinkStatus(ctx context.Context) (UplinkStatus, error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	p, err := rt.loadUplinkPending(ctx)
	if err != nil {
		return UplinkStatus{}, err
	}
	last, err := rt.loadUplinkLast(ctx)
	if err != nil {
		return UplinkStatus{}, err
	}
	return UplinkStatus{Pending: p.change(), Last: last}, nil
}

// RecoverUplink picks up a change to the uplink an earlier process left
// waiting, as the console does when it starts: one still within its time
// gets its timer back, and one past it is rolled back now, or tried again
// until that works.
func (rt *Runtime) RecoverUplink(ctx context.Context) error {
	rt.mu.Lock()
	p, err := rt.loadUplinkPending(ctx)
	if err != nil || p == nil {
		rt.mu.Unlock()
		return err
	}
	if rt.now().Before(p.Deadline) {
		rt.scheduleUplinkRollback(p.Deadline.Sub(rt.now()), rt.rollbackRetry)
		rt.mu.Unlock()
		return nil
	}
	rt.mu.Unlock()
	if _, err := rt.rollbackUplink(ctx, 0); err != nil {
		rt.mu.Lock()
		rt.scheduleUplinkRollback(rt.rollbackRetry, min(rt.rollbackRetry*2, maxRollbackRetry))
		rt.mu.Unlock()
		return err
	}
	return nil
}

// checkUplink is the agent's own check of the uplink: a change still
// waiting well past its deadline had no console to put it back, so the
// agent does.
func (rt *Runtime) checkUplink(ctx context.Context) {
	done, err := rt.rollbackUplink(ctx, uplinkGrace)
	switch {
	case err != nil:
		rt.log.Error("putting back a change to the uplink nobody kept", "error", err)
	case done:
		rt.log.Warn("put back a change to the uplink that its console left waiting past its time")
	}
}

// uplinkEffects are what replacing the uplink's current files with files
// does.
func uplinkEffects(current, files map[string]string) []system.Effect {
	var effects []system.Effect
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if current[name] != files[name] {
			effects = append(effects, system.Effect{Type: system.EffectNetwork, Action: "write", Target: path.Join(system.NetworkdDir, name)})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(current)) {
		if _, keep := files[name]; !keep {
			effects = append(effects, system.Effect{Type: system.EffectNetwork, Action: "remove", Target: path.Join(system.NetworkdDir, name)})
		}
	}
	return effects
}

// writeUplink replaces the uplink's current files with files and reloads
// networkd.
func writeUplink(ctx context.Context, sys *system.Backend, current, files map[string]string) error {
	if err := mkdirAll(ctx, sys.Files, system.NetworkdDir); err != nil {
		return err
	}
	for name := range current {
		if _, keep := files[name]; !keep {
			if err := sys.Files.Remove(ctx, path.Join(system.NetworkdDir, name)); err != nil && !errors.Is(err, system.ErrNotFound) {
				return err
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if err := sys.Files.WriteFile(ctx, path.Join(system.NetworkdDir, name), []byte(files[name]), 0o644, system.Owner{}); err != nil {
			return err
		}
	}
	if _, err := sys.Exec.Run(ctx, system.Command{Path: progNetworkctl, Args: []string{"reload"}}); err != nil {
		return fmt.Errorf("reloading systemd-networkd: %w", err)
	}
	return nil
}
