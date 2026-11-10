package dns

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// ledger remembers, for each zone, which version of every record the
// zone's file last published holds. A change set of many records, as an
// import makes, reconciles each of them, and building the zone's whole
// file for each would take time growing with the square of their number;
// the first reconcile publishes them all, and the ledger tells the others
// their record is served already.
//
// Every publish of a zone's file, whichever reconciler plans it, goes
// through the ledger: what a plan would write is expected, a write that
// succeeds is recorded, and one that fails, or a file that is removed,
// leaves the zone unknown, so its records' next reconciles build it again.
type ledger struct {
	mu sync.Mutex
	// zones holds the stamp of every record each zone's file was last
	// published with, by zone name.
	zones map[string]map[store.ID]string
	// expected holds the stamps of files plans would publish, by the
	// zone's name and the file's hash, until their steps run.
	expected map[string]map[store.ID]string
}

// maxExpected bounds the files waiting for their steps: a plan that is
// only previewed, as a dry run's is, never runs them.
const maxExpected = 64

// recordStamp is what of a record its zone's file depends on: its spec,
// which every write to it changes the revision of, and for an ALIAS
// record the addresses it was flattened to.
func recordStamp(rec *store.Object[RecordSpec, RecordStatus]) string {
	stamp := strconv.FormatInt(rec.Revision, 10)
	if rec.Spec.Type == TypeALIAS {
		stamp += "|" + strings.Join(rec.Status.Addresses, ",")
	}
	return stamp
}

func fileKey(in PublishZoneInput) string {
	sum := sha256.Sum256([]byte(in.Content))
	return in.Zone + "\x00" + string(sum[:])
}

// expect notes the records a planned file holds.
func (l *ledger) expect(in PublishZoneInput, stamps map[store.ID]string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.expected == nil || len(l.expected) >= maxExpected {
		l.expected = map[string]map[store.ID]string{}
	}
	l.expected[fileKey(in)] = stamps
}

// published records that a planned file is what the zone serves now.
func (l *ledger) published(in PublishZoneInput) {
	l.mu.Lock()
	defer l.mu.Unlock()
	key := fileKey(in)
	stamps, ok := l.expected[key]
	delete(l.expected, key)
	if !ok {
		delete(l.zones, in.Zone)
		return
	}
	if l.zones == nil {
		l.zones = map[string]map[store.ID]string{}
	}
	l.zones[in.Zone] = stamps
}

// forget leaves a zone's file unknown.
func (l *ledger) forget(zone string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.zones, zone)
}

// serves reports whether the zone's file was published with the record as
// it is now, or without it once it is deleted.
func (l *ledger) serves(zone string, rec *store.Object[RecordSpec, RecordStatus]) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	stamps, ok := l.zones[zone]
	if !ok {
		return false
	}
	stamp, in := stamps[rec.ID]
	if rec.Deleted() {
		return !in
	}
	return in && stamp == recordStamp(rec)
}

// publishInput reads a PublishZone step's input, which a plan kept in a
// job comes back with as JSON.
func publishInput(s agent.Step) (PublishZoneInput, bool) {
	if s.Op != PublishZone.Name() {
		return PublishZoneInput{}, false
	}
	if in, ok := s.Input.(PublishZoneInput); ok {
		return in, true
	}
	raw, err := json.Marshal(s.Input)
	if err != nil {
		return PublishZoneInput{}, false
	}
	var in PublishZoneInput
	if json.Unmarshal(raw, &in) != nil || in.Zone == "" {
		return PublishZoneInput{}, false
	}
	return in, true
}

// applySteps runs a plan's steps, keeping the ledger in step with the
// zone files they write or remove.
func (m *Module) applySteps(ctx context.Context, generation int64, plan reconcile.Plan, ex reconcile.Executor, st *store.Status) error {
	err := reconcile.ApplySteps(ctx, generation, plan, ex, st, time.Now())
	for _, s := range plan.Steps {
		if in, ok := publishInput(s); ok {
			if err != nil {
				m.ledger.forget(in.Zone)
			} else {
				m.ledger.published(in)
			}
			continue
		}
		if s.Op == RemoveZone.Name() {
			if in, ok := s.Input.(ZoneInput); ok {
				m.ledger.forget(in.Zone)
			} else {
				m.ledger.mu.Lock()
				m.ledger.zones = nil
				m.ledger.mu.Unlock()
			}
		}
	}
	return err
}
