package events

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Denials bounds how many records of refused attempts one actor adds to the
// audit log. Without a bound a caller that keeps being refused, by mistake
// or on purpose, at the rate the API allows would push everyone else's
// records out of the log long before they are due to go.
type Denials struct {
	// Window is how long the refusals of an actor are counted together: a
	// refusal the same as one already recorded within it only adds to that
	// record's Repeats. The default is an hour.
	Window time.Duration
	// PerActor caps the different refusals recorded one by one for an actor
	// within a window; the rest count together on one record of the action
	// RefusalsAction. The default is 100.
	PerActor int
	// Strangers caps the different refusals recorded one by one within a
	// window for all people who haven't shown who they are together, since
	// one of them can come from as many addresses as they can get. Attempts
	// to sign in as someone there is have a cap apart from the rest, so
	// made-up names don't hide them. The default is 500.
	Strangers int
}

func (d Denials) withDefaults() Denials {
	if d.Window <= 0 {
		d.Window = time.Hour
	}
	if d.PerActor <= 0 {
		d.PerActor = 100
	}
	if d.Strangers <= 0 {
		d.Strangers = 500
	}
	return d
}

// RefusalsAction is the action of the audit record that counts an actor's
// refusals beyond those Denials records one by one, and FailuresAction that
// of the record that counts their failed attempts beyond those, which are
// bounded the same way, apart from the refusals: an actor who keeps sending
// changes the panel allows but can't make, such as ones whose settings
// aren't valid, would flood the log as much.
const (
	RefusalsAction = "core.refusals"
	FailuresAction = "core.failures"
)

// Strangers is the name of the actor on records that count what everyone who
// hasn't shown who they are was refused, or failed at, together.
const Strangers = "strangers"

// SignInAction is the action of an attempt to sign in. Its record names the
// user someone tried to sign in as, which doesn't make it the user's: they
// have shown it was them only once it worked.
const SignInAction = "auth.sign_in"

// bounded reports whether the audit log bounds records of an outcome as
// Denials says: refusals and failed attempts.
func bounded(o Outcome) bool { return o == OutcomeDenied || o == OutcomeFailed }

// denials remembers, per actor and window, which refusals have a record
// already, so repeats only count on it.
type denials struct {
	limits Denials
	// most bounds the records remembered across actors, and so the memory
	// they take: past it every window starts over, which only means some
	// repeats get records of their own.
	most int

	mu     sync.Mutex
	actors map[string]*actorDenials
	// tracked counts the records remembered.
	tracked int
}

// maxTracked is the records the log remembers refusals by.
const maxTracked = 250_000

func newDenials(limits Denials) *denials {
	return &denials{limits: limits.withDefaults(), most: maxTracked, actors: map[string]*actorDenials{}}
}

// actorDenials are the records of one actor's refusals in the current
// window, or what all strangers' come to.
type actorDenials struct {
	since   time.Time
	records map[denialSig]*denialRecord
	// alone is how many refusals of strangers have records of their own.
	alone int
	// overflow is the record that counts the refusals beyond the cap.
	overflow *denialRecord
}

// size is how many records the window remembers.
func (a *actorDenials) size() int {
	if a.overflow != nil {
		return len(a.records) + 1
	}
	return len(a.records)
}

// denialRecord is a record repeats count on. Until it is written, repeats
// count here and its writer adds them, so no one waits for another's write.
type denialRecord struct {
	id      store.ID
	written bool
	pending int
	last    time.Time
}

// denialKey names whose refusals, or failed attempts, count together: the
// actor when it is known, else the address the attempts come from, or the
// network one machine has for itself, with the outcome, so each outcome has
// a window and a cap of its own.
func denialKey(r *AuditRecord) string {
	a, outcome := r.Actor, string(r.Outcome)
	switch {
	case a.ID != "":
		return outcome + "|" + string(a.Type) + ":" + string(a.ID)
	case a.IP != "":
		from := a.IP
		if near, _ := auth.Networks(a.IP); near.IsValid() {
			from = near.String()
		}
		return outcome + "|" + string(a.Type) + "@" + from
	}
	return outcome + "|" + string(a.Type) + ":" + a.Name
}

// strangersKey names the strangers whose refusals count together too, or is
// empty when the actor is no stranger.
func strangersKey(r *AuditRecord) string {
	switch {
	case r.Action == SignInAction && r.Actor.ID != "":
		return string(r.Outcome) + "||users"
	case r.Action == SignInAction, r.Actor.ID == "" && r.Actor.Type != auth.ActorSystem:
		return string(r.Outcome) + "||strangers"
	}
	return ""
}

// denialSig tells refusals apart: the same actor, as far as the record says,
// refused the same thing on the same resource for the same reason is a
// repeat. It is a hash of all that, so remembering it takes little memory;
// each part goes in with its length, and the hash is a cryptographic one,
// so no refusal can be made to pass for another.
type denialSig [16]byte

func denialSignature(r *AuditRecord) denialSig {
	a := r.Actor
	h := sha256.New()
	for _, p := range []string{
		string(a.Type), string(a.ID), a.Name, string(a.User), string(a.Source), string(a.Impersonator), a.IP,
		r.Action, r.Kind, string(r.Subject), r.Scope.String(), string(r.ChangeSet), r.Summary, r.Reason,
	} {
		h.Write(binary.AppendUvarint(nil, uint64(len(p))))
		h.Write([]byte(p))
	}
	var sig denialSig
	copy(sig[:], h.Sum(nil))
	return sig
}

// plan says what to do with a refusal. It returns the record to write for
// it, when there is one, and the denialRecord to hand to wrote afterwards;
// or the denialRecord the refusal is a repeat on; or neither, when the
// refusal was counted on a record that is still being written.
func (d *denials) plan(r *AuditRecord) (on *denialRecord, write *AuditRecord) {
	d.mu.Lock()
	defer d.mu.Unlock()
	key, strangers, sig := denialKey(r), strangersKey(r), denialSignature(r)
	// Windows are only made for refusals that get a record, so the ones
	// strangers make beyond the cap leave nothing behind.
	own, all := d.current(key, r.Time), d.current(strangers, r.Time)
	full := all != nil && all.alone >= d.limits.Strangers
	switch {
	case own != nil && own.records[sig] != nil:
		on = own.records[sig]
	case full:
		on = all.overflow
	case own != nil && len(own.records) >= d.limits.PerActor:
		on = own.overflow
	}
	if on != nil {
		if !on.written {
			on.pending++
			on.last = later(on.last, r.Time)
			return nil, nil
		}
		return on, nil
	}
	// A record to remember: the refusal's own, or the one of those past a
	// cap.
	if d.tracked >= d.most {
		d.actors, d.tracked, full = map[string]*actorDenials{}, 0, false
	}
	d.tracked++
	if full {
		all.overflow = &denialRecord{id: store.NewID(AuditPrefix)}
		return all.overflow, d.overflowRecord(all.overflow.id, r, true)
	}
	if strangers != "" {
		d.window(strangers, r.Time).alone++
	}
	own = d.window(key, r.Time)
	if len(own.records) < d.limits.PerActor {
		on = &denialRecord{id: r.ID}
		own.records[sig] = on
		return on, r
	}
	own.overflow = &denialRecord{id: store.NewID(AuditPrefix)}
	return own.overflow, d.overflowRecord(own.overflow.id, r, false)
}

// current returns the window refusals count in at a moment, or nil when
// there is none, or the last one has ended. Callers stamp their refusals
// before they take turns, so one stamped a moment before the window began
// still counts in it; one a whole window earlier, as after the clock was set
// back, starts another.
func (d *denials) current(key string, at time.Time) *actorDenials {
	a := d.actors[key]
	if a != nil && at.Sub(a.since) < d.limits.Window && a.since.Sub(at) < d.limits.Window {
		return a
	}
	return nil
}

// window returns the current window, starting a new one when there is none.
func (d *denials) window(key string, at time.Time) *actorDenials {
	if a := d.current(key, at); a != nil {
		return a
	}
	if a := d.actors[key]; a != nil {
		d.tracked -= a.size()
	}
	a := &actorDenials{since: at, records: map[denialSig]*denialRecord{}}
	d.actors[key] = a
	return a
}

// overflowRecord is the record the refusals beyond a cap count on, starting
// with r: those of its actor, or of all strangers.
func (d *denials) overflowRecord(id store.ID, r *AuditRecord, strangers bool) *AuditRecord {
	who, actor, most := "one actor", r.Actor, d.limits.PerActor
	if strangers {
		who, most = "people who aren't signed in", d.limits.Strangers
		actor = auth.Actor{Type: r.Actor.Type, Name: Strangers, Source: r.Actor.Source}
	}
	details, _ := json.Marshal(map[string]any{"recordedOneByOne": most, "windowSeconds": int64(d.limits.Window / time.Second)})
	out := &AuditRecord{
		ID: id, Time: r.Time, Actor: actor, Action: RefusalsAction, Scope: store.ServerScope(), Outcome: OutcomeDenied,
		Summary:   "Further refusals, counted together",
		Reason:    "The audit log records only so many different refusals of " + who + " at a time one by one; the rest count on this record.",
		Details:   details,
		RequestID: r.RequestID,
	}
	if r.Outcome == OutcomeFailed {
		out.Action, out.Outcome = FailuresAction, OutcomeFailed
		out.Summary = "Further failed attempts, counted together"
		out.Reason = "The audit log records only so many different failed attempts of " + who + " at a time one by one; the rest count on this record."
	}
	return out
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// wrote marks the record of on as written, or forgets it when it couldn't
// be, and returns the repeats that counted on it meanwhile.
func (d *denials) wrote(r *AuditRecord, on *denialRecord, ok bool) (int, time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	n, last := on.pending, on.last
	on.pending = 0
	if ok {
		on.written = true
	} else {
		d.dropLocked(r, on)
	}
	return n, last
}

// gone forgets a record a repeat found missing, as when it was pruned or
// the transaction that wrote it rolled back, so the refusal is planned again
// without it.
func (d *denials) gone(r *AuditRecord, on *denialRecord) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.dropLocked(r, on)
}

func (d *denials) dropLocked(r *AuditRecord, on *denialRecord) {
	sig := denialSignature(r)
	for _, key := range []string{denialKey(r), strangersKey(r)} {
		a := d.actors[key]
		if a == nil {
			continue
		}
		if a.records[sig] == on {
			delete(a.records, sig)
			d.tracked--
		}
		if a.overflow == on {
			a.overflow = nil
			d.tracked--
		}
	}
}

// forget drops the windows that have ended.
func (d *denials) forget(now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for key, a := range d.actors {
		if now.Sub(a.since) >= d.limits.Window {
			d.tracked -= a.size()
			delete(d.actors, key)
		}
	}
}

// recordDenial writes a refusal, or counts it on the record of the same
// refusal or of the actor's others, as Denials says.
func (l *Log) recordDenial(ctx context.Context, r *AuditRecord) error {
	for range 2 {
		on, write := l.denials.plan(r)
		switch {
		case write != nil:
			err := l.storage.appendAudit(ctx, write)
			n, last := l.denials.wrote(r, on, err == nil)
			if err == nil && n > 0 {
				_, err = l.storage.repeatAudit(ctx, on.id, n, last)
			}
			return err
		case on == nil:
			return nil
		}
		found, err := l.storage.repeatAudit(ctx, on.id, 1, r.Time)
		if err != nil || found {
			return err
		}
		l.denials.gone(r, on)
	}
	return l.storage.appendAudit(ctx, r)
}
