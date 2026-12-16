package security

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// clamIdle is how long ClamAV's scanner may sit unused before it is
// stopped, giving its memory back.
const clamIdle = 10 * time.Minute

// clamInfoEvery is how often the scheduler asks after ClamAV's version
// and signatures.
const clamInfoEvery = time.Hour

// waitingFiles is why scans wait while Files and terminal is off.
const waitingFiles = "files"

// What the module keeps of what is over: a scan's runs for runDays, and
// its newest maxRunsPerScan of them, and resolved findings for
// resolvedDays after they were resolved, and the newest maxResolved of
// them. Open, quarantined and ignored findings stay, since a scan or a
// deploy check acts on them. The rows are pruned every pruneEvery.
const (
	runDays        = 90
	maxRunsPerScan = 500
	resolvedDays   = 90
	maxResolved    = 10_000
	pruneEvery     = time.Hour
)

// filesEvent is the part of the events of new files the module reads: the
// account and the paths within its files, a folder standing for what is in
// it.
type filesEvent struct {
	Account store.ID `json:"account"`
	Paths   []string `json:"paths"`
}

// timeline is what the module reads of the events kept, to catch up on
// new files its subscription had no room for.
type timeline interface {
	EventsAfter(ctx context.Context, seq int64, limit int) ([]events.Event, error)
	LastSeq(ctx context.Context) (int64, error)
}

// fileFeed follows the files Files and terminal puts in accounts' files.
// A burst can outrun the subscription's buffer; the events it drops are
// read from the timeline, from the last one handled, so no file goes
// unscanned.
type fileFeed struct {
	sub     *events.Subscription
	log     timeline
	last    int64
	dropped int64
}

func followFiles(ctx context.Context, svc *modules.Services) *fileFeed {
	if svc == nil || svc.Events == nil {
		return nil
	}
	f := &fileFeed{}
	// The end of the timeline is read before subscribing. Read after it, it
	// could be past an event the subscription was just given, which would
	// then pass for handled.
	if log, ok := svc.Events.(timeline); ok {
		if last, err := log.LastSeq(ctx); err == nil {
			f.log, f.last = log, last
		}
	}
	f.sub = svc.Events.Subscribe(events.Filter{Types: slices.Sorted(maps.Keys(newFileEvents))}, 256)
	return f
}

// take reports whether an event the subscription delivered is still to be
// handled, which it isn't once the timeline was read past it.
func (f *fileFeed) take(e events.Event) bool {
	if f.log == nil || e.Seq == 0 {
		return true
	}
	if e.Seq <= f.last {
		return false
	}
	f.last = e.Seq
	return true
}

// catchUp hands over the events of new files the subscription dropped,
// read from the timeline after the last one handled.
func (f *fileFeed) catchUp(ctx context.Context, handle func(events.Event)) error {
	if f == nil || f.log == nil || f.sub.Dropped() == f.dropped {
		return nil
	}
	f.dropped = f.sub.Dropped()
	for {
		batch, err := f.log.EventsAfter(ctx, f.last, 200)
		if err != nil {
			return err
		}
		for _, e := range batch {
			f.last = max(f.last, e.Seq)
			if _, ok := newFileEvents[e.Type]; ok {
				handle(e)
			}
		}
		if len(batch) < 200 {
			return nil
		}
	}
}

func (m *Module) catchUpFiles(ctx context.Context, feed *fileFeed) {
	if err := feed.catchUp(ctx, func(e events.Event) { m.placed(ctx, e) }); err != nil {
		m.log().Warn("catching up on new files", "error", err)
	}
}

// eventUploadFinished is the event Files and terminal publishes once an
// upload is in place.
const eventUploadFinished = "files.upload.finished"

// newFileEvents are the events Files and terminal publishes once it put
// files in an account's files, with what started the scans of them: an
// upload, or the file manager saving, extracting, compressing, copying,
// moving or renaming files or bringing them back from the trash. Any of
// them can put a web shell where a site runs it.
var newFileEvents = map[string]string{
	eventUploadFinished:   "upload",
	"files.file.written":  "files",
	"files.file.restored": "files",
}

// failedEvents are the failures of changes and reconciles of any kind,
// after which the module takes what a release check of the resource
// refused, as its plan's failure carries only its message.
var failedEvents = []string{"*.*.failed"}

// schedule runs until ctx ends: every minute it starts the scans and
// checks that are due, takes what release checks refused, deletes expired
// quarantined files and stops an idle scanner, and in between it scans
// files as they are uploaded, notes the releases sites make live and takes
// what a release check refused once its plan fails.
func (m *Module) schedule(ctx context.Context, feed *fileFeed) {
	var placed <-chan events.Event
	if feed != nil {
		defer feed.sub.Close()
		placed = feed.sub.C
	}
	var failures <-chan events.Event
	if svc := m.services(); svc != nil && svc.Events != nil {
		sub := svc.Events.Subscribe(events.Filter{Types: failedEvents}, 64)
		defer sub.Close()
		failures = sub.C
	}
	var written <-chan store.Notice
	sites := m.watchSites(ctx)
	if sites != nil {
		defer sites.w.Close()
		written = sites.w.C
	}
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	m.tick(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case e := <-placed:
			if feed.take(e) {
				m.placed(ctx, e)
			}
			m.catchUpFiles(ctx, feed)
		case n, ok := <-written:
			if !ok {
				written = nil
				continue
			}
			m.siteWritten(ctx, sites, n)
		case e, ok := <-failures:
			if !ok {
				failures = nil
				continue
			}
			m.refusedPlanned(auth.WithActor(ctx, auth.System("security")), e)
		case <-tick.C:
			m.catchUpFiles(ctx, feed)
			m.catchUpSites(ctx, sites)
			m.checkNoticed(ctx, sites, m.clock())
			m.tick(ctx)
		}
	}
}

// tick does what is due now.
func (m *Module) tick(ctx context.Context) {
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return
	}
	ctx = auth.WithActor(ctx, auth.System("security"))
	now := m.clock()
	_, filesErr := capabilities.Files.Get(m.caps())
	err := eachScan(ctx, svc.Store, func(s *store.Object[ScanSpec, ScanStatus]) bool {
		// Scans read files through Files and terminal; while it is off they
		// wait, saying so, rather than failing each minute.
		waiting := ""
		if filesErr != nil {
			waiting = waitingFiles
		}
		if s.Status.Waiting != waiting {
			m.writeScanStatus(ctx, s.ID, func(st *ScanStatus) { st.Waiting = waiting })
		}
		if waiting != "" || m.isRunning("scan:"+string(s.ID)) {
			return true
		}
		var last time.Time
		if s.Status.Last != nil {
			last = s.Status.Last.Started
		}
		if due := s.Spec.Schedule.due(last, s.Spec.Hour, now); !due.IsZero() && !due.After(now) {
			if _, err := m.enqueueScan(ctx, s, scanArgs{Trigger: "schedule"}); err != nil {
				m.log().Warn("starting a scheduled scan", "scan", s.ID, "error", err)
			}
		}
		return true
	})
	if err != nil {
		m.log().Warn("reading the scans", "error", err)
	}
	if objs, _, err := Integrity.List(ctx, svc.Store, store.Query{Limit: 1}); err == nil && len(objs) > 0 && !objs[0].Deleted() && !m.isRunning("integrity") {
		in := objs[0]
		var last time.Time
		if in.Status.Last != nil {
			last = in.Status.Last.At
		} else if in.Status.Baseline != nil {
			last = in.Status.Baseline.Taken
		}
		due := in.Spec.Schedule.due(last, in.Spec.Hour, now)
		// The first baseline is recorded at once, and tried again hourly
		// while it fails.
		first := in.Status.Baseline == nil && (in.Status.Last == nil || !in.Status.Last.Failed || now.Sub(in.Status.Last.At) >= time.Hour)
		if first || (!due.IsZero() && !due.After(now)) {
			if _, err := m.enqueueIntegrity(ctx, in.Scope, integrityArgs{Integrity: in.ID}); err != nil {
				m.log().Warn("starting a check of the system files", "error", err)
			}
		}
	}
	m.collectRefusals(ctx, m.refusalServers(ctx))
	m.expireQuarantine(ctx, now)
	m.stopIdleClam(ctx, now)
	m.refreshClamInfo(ctx, now)
	m.mu.Lock()
	due := now.Sub(m.prunedAt) >= pruneEvery
	if due {
		m.prunedAt = now
	}
	m.mu.Unlock()
	if due {
		m.pruneRecords(ctx, now)
	}
}

// pruneRecords deletes the runs and resolved findings past what the module
// keeps.
func (m *Module) pruneRecords(ctx context.Context, now time.Time) {
	for _, rule := range []retention{
		{Kind: recRun, Before: now.AddDate(0, 0, -runDays), Keep: maxRunsPerScan, PerOwner: true},
		{Kind: recFinding, States: []string{StateResolved}, Before: now.AddDate(0, 0, -resolvedDays), Keep: maxResolved},
	} {
		n, err := m.records().prune(ctx, rule)
		if err != nil {
			m.log().Warn("deleting old records", "kind", rule.Kind, "error", err)
			continue
		}
		if n > 0 {
			m.log().Debug("deleted old records", "kind", rule.Kind, "count", n)
		}
	}
}

func (m *Module) isRunning(key string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.running[key]
}

// expireQuarantine deletes quarantined files whose time is up.
func (m *Module) expireQuarantine(ctx context.Context, now time.Time) {
	svc := m.services()
	if svc == nil || svc.Agent == nil {
		return
	}
	rows, err := m.records().list(ctx, recordQuery{Kind: recQuarantine, All: true})
	if err != nil {
		return
	}
	for _, q := range decodeRows[QuarantinedFile](rows) {
		if q.Expires.IsZero() || q.Expires.After(now) {
			continue
		}
		if err := m.purge(ctx, q, "expired"); err != nil {
			m.log().Warn("deleting an expired quarantined file", "id", q.ID, "error", err)
		}
	}
}

// purge deletes a quarantined file for good, on the server it is kept on.
func (m *Module) purge(ctx context.Context, q QuarantinedFile, by string) error {
	svc := m.services()
	client, err := agentOn(ctx, svc, q.Server)
	if err != nil {
		return err
	}
	if _, err := Purge.Call(ctx, client, PurgeInput{ID: q.ID}, agent.CallOptions{}); err != nil {
		return err
	}
	if err := m.records().remove(ctx, recQuarantine, q.ID); err != nil {
		return err
	}
	if row, err := m.records().get(ctx, recFinding, q.Finding); err == nil {
		var f Finding
		if json.Unmarshal(row.Doc, &f) == nil && f.Quarantine == q.ID {
			f.State, f.Quarantine, f.By, f.Changed = StateResolved, "", by, m.clock()
			_ = m.putFinding(ctx, f)
		}
	}
	m.publish(ctx, events.Event{Type: EventPurged, Severity: events.SeverityNotice, Scope: q.Scope, Message: "Deleted the quarantined copy of " + q.Path}, q)
	return nil
}

// stopIdleClam stops ClamAV's scanner once nothing has scanned for a
// while. It holds clamLock alone while it does, so no scan starts using
// the scanner between the check and the stop; a scan holding it skips the
// stop until the next tick.
func (m *Module) stopIdleClam(ctx context.Context, now time.Time) {
	if !m.clamLock.TryLock() {
		return
	}
	defer m.clamLock.Unlock()
	m.mu.Lock()
	last := m.lastScan
	m.mu.Unlock()
	if last.IsZero() || now.Sub(last) < clamIdle {
		return
	}
	svc := m.services()
	if svc == nil || svc.Agent == nil {
		return
	}
	// Without ClamAV installed there's no scanner to stop, which isn't
	// worth a warning every minute.
	if _, err := agent.StopUnit.Call(ctx, svc.Agent, agent.UnitInput{Name: clamdUnit}, agent.CallOptions{}); err != nil && !errors.Is(err, system.ErrNotFound) && !agent.ErrNotFound.Is(err) {
		m.log().Warn("stopping ClamAV's idle scanner", "error", err)
		return
	}
	m.mu.Lock()
	if m.lastScan.Equal(last) {
		m.lastScan = time.Time{}
	}
	m.mu.Unlock()
}

// refreshClamInfo asks after ClamAV's version and signatures while a scan
// looks for malware, for the scans' status and the attention inbox.
func (m *Module) refreshClamInfo(ctx context.Context, now time.Time) {
	svc := m.services()
	if svc == nil || svc.Agent == nil || svc.Store == nil {
		return
	}
	m.mu.Lock()
	fresh := !m.clamAt.IsZero() && now.Sub(m.clamAt) < clamInfoEvery
	m.mu.Unlock()
	if fresh {
		return
	}
	malware, err := malwareElsewhere(ctx, svc.Store, "")
	if err != nil || !malware {
		return
	}
	info, err := ClamAVInfo.Call(ctx, svc.Agent, ClamInfoInput{}, agent.CallOptions{})
	if err != nil {
		return
	}
	m.mu.Lock()
	m.clamInfo, m.clamAt = &info, now
	m.mu.Unlock()
	_ = eachScan(ctx, svc.Store, func(s *store.Object[ScanSpec, ScanStatus]) bool {
		if s.Spec.Malware && s.Status.ClamAV != info.Version {
			m.writeScanStatus(ctx, s.ID, func(st *ScanStatus) { st.ClamAV = info.Version })
		}
		return true
	})
}

// clamAVInfo returns what was last learned of ClamAV.
func (m *Module) clamAVInfo() *ClamInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.clamInfo
}

// placed scans files as Files and terminal puts them in an account's
// files, with each scan that reads the account's files and scans uploads.
func (m *Module) placed(ctx context.Context, e events.Event) {
	var up filesEvent
	trigger, ok := newFileEvents[e.Type]
	if !ok || json.Unmarshal(e.Data, &up) != nil || up.Account == "" || len(up.Paths) == 0 {
		return
	}
	m.scanNew(auth.WithActor(ctx, auth.System("security")), up.Account, up.Paths, trigger)
}

// scanNew starts a run of every scan that reads an account's new files.
func (m *Module) scanNew(ctx context.Context, acct store.ID, paths []string, trigger string) {
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return
	}
	if _, err := capabilities.Files.Get(m.caps()); err != nil {
		return
	}
	err := eachScan(ctx, svc.Store, func(s *store.Object[ScanSpec, ScanStatus]) bool {
		if !s.Spec.OnUpload || !covers(s, acct) {
			return true
		}
		var mine []string
		for _, p := range paths {
			clean, ok := cleanScanPath(p)
			if !ok {
				continue
			}
			for _, r := range within(clean, s.Spec.Paths) {
				if !slices.Contains(mine, r) {
					mine = append(mine, r)
				}
			}
		}
		if len(mine) == 0 {
			return true
		}
		if _, err := m.enqueueScan(ctx, s, scanArgs{Trigger: trigger, Account: acct, Paths: mine}); err != nil {
			m.log().Warn("scanning new files", "scan", s.ID, "error", err)
		}
		return true
	})
	if err != nil {
		m.log().Warn("reading the scans that scan new files", "error", err)
	}
}

// covers reports whether a scan reads an account's files.
func covers(s *store.Object[ScanSpec, ScanStatus], acct store.ID) bool {
	if s.Scope.Level == store.ScopeAccount {
		return s.Scope.ID == acct
	}
	if len(s.Spec.Accounts) == 0 {
		return true
	}
	for _, a := range s.Spec.Accounts {
		if a == acct {
			return true
		}
	}
	return false
}

// within is what a scan that reads roots reads of the files at p: all of
// them when p is below one of the roots, and otherwise the roots below p,
// as when an archive is extracted into a folder that holds the folder a
// scan reads. "" is the account's folder.
func within(p string, roots []string) []string {
	if underAny(p, roots) {
		return []string{p}
	}
	var out []string
	for _, r := range roots {
		if p == "" || strings.HasPrefix(r, p+"/") {
			out = append(out, r)
		}
	}
	return out
}

// underAny reports whether p is below one of roots; every path is when
// there are none.
func underAny(p string, roots []string) bool {
	if len(roots) == 0 {
		return true
	}
	for _, r := range roots {
		if r == "" || p == r || strings.HasPrefix(p, r+"/") {
			return true
		}
	}
	return false
}
