package security

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// clamIdle is how long ClamAV's scanner may sit unused before it is
// stopped, giving its memory back.
const clamIdle = 10 * time.Minute

// clamInfoEvery is how often the scheduler asks after ClamAV's version
// and signatures.
const clamInfoEvery = time.Hour

// waitingFiles is why scans wait while Files and terminal is off.
const waitingFiles = "files"

// uploadEvent is the part of files.upload.finished the module reads.
type uploadEvent struct {
	Account store.ID `json:"account"`
	Paths   []string `json:"paths"`
}

// schedule runs until ctx ends: every minute it starts the scans and
// checks that are due, deletes expired quarantined files and stops an
// idle scanner, and in between it scans files as they are uploaded.
func (m *Module) schedule(ctx context.Context) {
	var uploads <-chan events.Event
	if svc := m.services(); svc != nil && svc.Events != nil {
		sub := svc.Events.Subscribe(events.Filter{Types: []string{"files.upload.finished"}}, 256)
		defer sub.Close()
		uploads = sub.C
	}
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	m.tick(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case e := <-uploads:
			m.uploaded(ctx, e)
		case <-tick.C:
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
	if scans, _, err := Scan.List(ctx, svc.Store, store.Query{Limit: 1000}); err == nil {
		for _, s := range scans {
			if s.Deleted() {
				continue
			}
			// Scans read files through Files and terminal; while it is off
			// they wait, saying so, rather than failing each minute.
			waiting := ""
			if filesErr != nil {
				waiting = waitingFiles
			}
			if s.Status.Waiting != waiting {
				m.writeScanStatus(ctx, s.ID, func(st *ScanStatus) { st.Waiting = waiting })
			}
			if waiting != "" || m.isRunning("scan:"+string(s.ID)) {
				continue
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
		}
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
	m.expireQuarantine(ctx, now)
	m.stopIdleClam(ctx, now)
	m.refreshClamInfo(ctx, now)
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

// purge deletes a quarantined file for good.
func (m *Module) purge(ctx context.Context, q QuarantinedFile, by string) error {
	svc := m.services()
	if _, err := Purge.Call(ctx, svc.Agent, PurgeInput{ID: q.ID}, agent.CallOptions{}); err != nil {
		return err
	}
	if err := m.records().remove(ctx, recQuarantine, q.ID); err != nil {
		return err
	}
	if row, err := m.records().get(ctx, recFinding, q.Finding); err == nil {
		var f Finding
		if json.Unmarshal(row.Doc, &f) == nil && f.Quarantine == q.ID {
			f.State, f.Quarantine, f.By = StateResolved, "", by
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
	if _, err := agent.StopUnit.Call(ctx, svc.Agent, agent.UnitInput{Name: clamdUnit}, agent.CallOptions{}); err != nil {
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
	if scans, _, err := Scan.List(ctx, svc.Store, store.Query{Limit: 1000}); err == nil {
		for _, s := range scans {
			if !s.Deleted() && s.Spec.Malware && s.Status.ClamAV != info.Version {
				m.writeScanStatus(ctx, s.ID, func(st *ScanStatus) { st.ClamAV = info.Version })
			}
		}
	}
}

// clamAVInfo returns what was last learned of ClamAV.
func (m *Module) clamAVInfo() *ClamInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.clamInfo
}

// uploaded scans files as they are uploaded, with each scan that reads
// the account's files and scans uploads.
func (m *Module) uploaded(ctx context.Context, e events.Event) {
	var up uploadEvent
	if json.Unmarshal(e.Data, &up) != nil || up.Account == "" || len(up.Paths) == 0 {
		return
	}
	m.scanNew(auth.WithActor(ctx, auth.System("security")), up.Account, up.Paths, "upload")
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
	scans, _, err := Scan.List(ctx, svc.Store, store.Query{Limit: 1000})
	if err != nil {
		return
	}
	for _, s := range scans {
		if s.Deleted() || !s.Spec.OnUpload || !covers(s, acct) {
			continue
		}
		var mine []string
		for _, p := range paths {
			clean, ok := cleanScanPath(p)
			if ok && clean != "" && underAny(clean, s.Spec.Paths) {
				mine = append(mine, clean)
			}
		}
		if len(mine) == 0 {
			continue
		}
		if _, err := m.enqueueScan(ctx, s, scanArgs{Trigger: trigger, Account: acct, Paths: mine}); err != nil {
			m.log().Warn("scanning new files", "scan", s.ID, "error", err)
		}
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
