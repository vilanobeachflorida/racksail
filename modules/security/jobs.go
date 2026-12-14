package security

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"path"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The module's jobs: a scan's run, and integrity monitoring's check or
// new baseline.
const (
	jobScan      = "security.scan"
	jobIntegrity = "security.integrity"
	jobRelease   = "security.release"
	jobForget    = "security.forget"
)

// scanArgs is what a scan's job is given.
type scanArgs struct {
	Scan    store.ID `json:"scan"`
	Trigger string   `json:"trigger"`
	Actor   string   `json:"actor,omitempty"`
	// Account and Paths narrow the run to files just uploaded or
	// deployed.
	Account store.ID `json:"account,omitempty"`
	Paths   []string `json:"paths,omitempty"`
}

// handleJobs registers the module's job types on the panel's queue, once
// per queue.
func (m *Module) handleJobs(svc *modules.Services) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if svc == nil || svc.Jobs == nil || m.queue == svc.Jobs {
		return nil
	}
	for _, t := range []jobs.Type{
		{Name: jobScan, Timeout: 12 * time.Hour, Resume: true, Run: m.runScan},
		{Name: jobIntegrity, Timeout: 2 * time.Hour, Resume: true, Run: m.runIntegrity},
		{Name: jobRelease, Timeout: 30 * time.Minute, Resume: true, Run: m.runReleaseCheck},
		{Name: jobForget, Timeout: time.Hour, Resume: true, Run: m.runForget},
	} {
		if err := svc.Jobs.Handle(t); err != nil {
			return err
		}
	}
	m.queue = svc.Jobs
	return nil
}

// actorFor is who a job acts as: who asked, or the module itself for
// what it starts on its own.
func actorFor(ctx context.Context) *auth.Actor {
	if a, ok := auth.ActorFrom(ctx); ok && a != nil {
		return a
	}
	return auth.System("security")
}

// enqueueScan starts a run of a scan. A whole run already waiting or
// running is returned rather than started twice.
func (m *Module) enqueueScan(ctx context.Context, obj *store.Object[ScanSpec, ScanStatus], args scanArgs) (store.ID, error) {
	svc := m.services()
	if svc == nil || svc.Jobs == nil {
		return "", i18n.ErrUnavailable.New("what", "Security scanning")
	}
	if err := m.handleJobs(svc); err != nil {
		return "", err
	}
	args.Scan = obj.ID
	if len(args.Paths) == 0 {
		for _, state := range []jobs.State{jobs.StateQueued, jobs.StateRunning} {
			list, _, err := svc.Jobs.List(ctx, jobs.Filter{Type: jobScan, State: state, Resource: obj.ID, Limit: 20})
			if err != nil {
				return "", err
			}
			for _, j := range list {
				var other scanArgs
				if json.Unmarshal(j.Args, &other) == nil && len(other.Paths) == 0 {
					return j.ID, nil
				}
			}
		}
	}
	title := "Scan " + obj.Spec.Name
	if len(args.Paths) > 0 {
		title = fmt.Sprintf("Scan %d new files with %s", len(args.Paths), obj.Spec.Name)
	}
	job, err := svc.Jobs.Enqueue(ctx, jobScan, args, jobs.Options{Title: title, Actor: actorFor(ctx), Scope: obj.Scope, Resource: obj.ID})
	if err != nil {
		return "", err
	}
	return job.ID, nil
}

// newQuarantineID names a quarantined file.
func newQuarantineID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "q" + hex.EncodeToString(b[:])
}

// findingID names the finding of one file, so finding it again updates
// the same record.
func findingID(acct store.ID, p string) string {
	sum := sha256.Sum256([]byte(string(acct) + "\x00" + p))
	return "f" + hex.EncodeToString(sum[:12])
}

// slugOf returns an account's short name, which names its folder and
// user on the server.
func slugOf(ctx context.Context, rd store.Reader, id store.ID) (string, error) {
	acct, err := account.Kind.Get(ctx, rd, id)
	if err != nil {
		return "", err
	}
	return acct.Spec.Slug, nil
}

// scanRun is one run of a scan as it goes.
type scanRun struct {
	m     *Module
	svc   *modules.Services
	scan  *store.Object[ScanSpec, ScanStatus]
	args  scanArgs
	files capabilities.AccountFiles
	r     jobs.Reporter
	s     settings
	run   Run
	// seen are the findings this run found again, by id; covered are the
	// accounts it read whole; unclammed are the accounts ClamAV didn't
	// read, as they run on another server of a cluster.
	seen      map[string]bool
	covered   map[store.ID]bool
	unclammed map[store.ID]bool
	actor     string
}

// runScan runs a scan: Racksail's rules over each PHP file and small file
// that holds PHP, then ClamAV over the same folders when the scan looks
// for malware. Each file something was found in becomes a finding, which
// goes into quarantine at once when the scan says so.
func (m *Module) runScan(ctx context.Context, job *jobs.Job, raw json.RawMessage, r jobs.Reporter) (any, error) {
	var args scanArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, err
	}
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return nil, i18n.ErrUnavailable.New("what", "Security scanning")
	}
	obj, err := Scan.Get(ctx, svc.Store, args.Scan)
	if err != nil {
		return nil, err
	}
	if obj.Deleted() {
		return nil, ErrNotFound.New("what", "The scan")
	}
	now := m.clock()
	sr := &scanRun{
		m: m, svc: svc, scan: obj, args: args, r: r, s: m.settingsOf(ctx),
		seen: map[string]bool{}, covered: map[store.ID]bool{}, unclammed: map[store.ID]bool{}, actor: args.Actor,
		run: Run{RunSummary: RunSummary{Run: string(store.NewID("secrun")), Started: now}, Scan: obj.ID, Scope: obj.Scope, Job: job.ID, Trigger: args.Trigger},
	}
	if sr.run.Trigger == "" {
		sr.run.Trigger = "manual"
	}
	files, err := capabilities.Files.Get(m.caps())
	if err != nil {
		// The run is kept as failed, so a scheduled scan waits for its next
		// time rather than starting again at once.
		noFiles := ErrNoFiles.New()
		sr.run.Finished, sr.run.Outcome, sr.run.Message = m.clock(), "failed", noFiles.Error()
		m.finishRun(ctx, sr)
		return sr.run, noFiles
	}
	sr.files = files
	key := "scan:" + string(obj.ID)
	if len(args.Paths) == 0 {
		m.mu.Lock()
		m.running[key] = true
		m.mu.Unlock()
		defer func() {
			m.mu.Lock()
			delete(m.running, key)
			m.mu.Unlock()
		}()
	}
	scanErr := sr.readAll(ctx)
	sr.run.Finished = m.clock()
	switch {
	case scanErr != nil && sr.run.Files == 0:
		sr.run.Outcome, sr.run.Message = "failed", scanErr.Error()
	case sr.run.Found > 0:
		sr.run.Outcome = "found"
	default:
		sr.run.Outcome = "ok"
	}
	if scanErr != nil && sr.run.Message == "" {
		sr.run.Message = scanErr.Error()
	}
	if len(args.Paths) == 0 && scanErr == nil {
		sr.resolveGone(ctx)
	}
	m.finishRun(ctx, sr)
	if sr.run.Outcome == "failed" {
		return sr.run, errors.New(sr.run.Message)
	}
	return sr.run, nil
}

// accounts returns the accounts a run reads.
func (sr *scanRun) accounts(ctx context.Context) ([]store.ID, error) {
	switch {
	case sr.args.Account != "":
		if sr.scan.Scope.Level == store.ScopeAccount && sr.scan.Scope.ID != sr.args.Account {
			return nil, nil
		}
		return []store.ID{sr.args.Account}, nil
	case sr.scan.Scope.Level == store.ScopeAccount:
		return []store.ID{sr.scan.Scope.ID}, nil
	case len(sr.scan.Spec.Accounts) > 0:
		return sr.scan.Spec.Accounts, nil
	}
	var out []store.ID
	err := each(ctx, sr.svc.Store, account.Kind, store.Query{}, func(o *store.Object[account.AccountSpec, account.AccountStatus]) bool {
		if !o.Deleted() {
			out = append(out, o.ID)
		}
		return true
	})
	return out, err
}

func (sr *scanRun) readAll(ctx context.Context) error {
	accts, err := sr.accounts(ctx)
	if err != nil {
		return err
	}
	var failures []string
	for i, acct := range accts {
		if err := ctx.Err(); err != nil {
			return err
		}
		sr.r.Progress(int64(i), int64(len(accts)), "Reading the files of "+string(acct))
		if err := sr.scanAccount(ctx, acct); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			failures = append(failures, fmt.Sprintf("%s: %v", acct, err))
			sr.r.Log(slog.LevelWarn, "couldn't read an account's files", "account", acct, "error", err)
		}
	}
	sr.r.Progress(int64(len(accts)), int64(len(accts)), "Done")
	if len(failures) > 0 {
		return errors.New(strings.Join(failures, "; "))
	}
	return nil
}

// roots are the paths within an account's files a run reads.
func (sr *scanRun) roots() []string {
	if len(sr.args.Paths) > 0 {
		return sr.args.Paths
	}
	if len(sr.scan.Spec.Paths) > 0 {
		return sr.scan.Spec.Paths
	}
	return []string{""}
}

func (sr *scanRun) scanAccount(ctx context.Context, acct store.ID) error {
	slug, err := slugOf(ctx, sr.svc.Store, acct)
	if store.ErrNotFound.Is(err) {
		// The account went since the scan named it.
		return nil
	}
	if err != nil {
		return err
	}
	scope := store.AccountScope(acct)
	var clam []string
	for _, root := range sr.roots() {
		info, err := sr.files.Stat(ctx, acct, root)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		visit := func(f capabilities.AccountFile) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if f.Dir || f.Link != "" || !f.Mode.IsRegular() {
				return nil
			}
			return sr.scanFile(ctx, acct, scope, f)
		}
		if info.Dir {
			err = sr.files.Walk(ctx, acct, root, visit)
		} else {
			err = visit(info)
		}
		if err != nil {
			return err
		}
		clam = append(clam, path.Join(system.AccountDir(slug), root))
	}
	if len(sr.args.Paths) == 0 {
		sr.covered[acct] = true
	}
	if sr.scan.Spec.Malware && len(clam) > 0 {
		if server := accountServer(ctx, sr.svc.Store, acct); server != "" {
			// ClamAV runs on the panel's own server, and the account's
			// files are on another.
			sr.r.Log(slog.LevelWarn, "ClamAV runs on the panel's own server alone, so the files of an account on another server of the cluster are read with the rules alone", "account", acct)
			sr.unclammed[acct] = true
			return nil
		}
		return sr.clamScan(ctx, acct, scope, slug, clam)
	}
	return nil
}

// scanFile runs the rules over one file.
func (sr *scanRun) scanFile(ctx context.Context, acct store.ID, scope store.Scope, f capabilities.AccountFile) error {
	sr.run.Files++
	if f.Size > int64(sr.s.MaxFileMB)<<20 {
		sr.run.Skipped++
		return nil
	}
	if !sr.scan.Spec.WebShells || !Scannable(f.Path, f.Size) {
		return nil
	}
	rc, err := sr.files.Open(ctx, acct, f.Path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	content, err := io.ReadAll(io.LimitReader(rc, MaxRuleBytes))
	rc.Close()
	if err != nil {
		return err
	}
	sr.run.Bytes += int64(len(content))
	matches := ScanContent(f.Path, content)
	if len(matches) == 0 {
		return nil
	}
	best := worst(matches)
	sum := sha256.Sum256(content)
	return sr.found(ctx, Finding{
		Scan: sr.scan.ID, Account: acct, Scope: scope, Path: f.Path, Engine: "rules", Rule: best.Rule, Title: best.Title,
		Severity: best.Severity, Line: best.Line, SHA256: hex.EncodeToString(sum[:]), Size: f.Size,
	})
}

// clamScan has ClamAV scan an account's folders.
func (sr *scanRun) clamScan(ctx context.Context, acct store.ID, scope store.Scope, slug string, paths []string) error {
	if sr.svc.Agent == nil {
		return i18n.ErrUnavailable.New("what", "The agent")
	}
	var hits []ClamHit
	var errs []string
	for len(paths) > 0 {
		batch := paths[:min(len(paths), maxClamPaths)]
		paths = paths[len(batch):]
		sr.m.useClam(true)
		out, err := ClamScan.Call(ctx, sr.svc.Agent, ClamScanInput{Paths: batch}, agent.CallOptions{Owner: sr.scan.ID})
		sr.m.useClam(false)
		if err != nil {
			return fmt.Errorf("ClamAV: %w", err)
		}
		hits, errs = append(hits, out.Hits...), append(errs, out.Errors...)
	}
	root := system.AccountDir(slug) + "/"
	for _, hit := range hits {
		rel, ok := strings.CutPrefix(hit.Path, root)
		if !ok {
			continue
		}
		f := Finding{Scan: sr.scan.ID, Account: acct, Scope: scope, Path: rel, Engine: "clamav", Rule: hit.Signature, Title: "Malware: " + hit.Signature, Severity: SeverityCritical}
		if info, err := sr.files.Stat(ctx, acct, rel); err == nil {
			f.Size = info.Size
			f.SHA256 = sr.hashOf(ctx, acct, rel)
		}
		if err := sr.found(ctx, f); err != nil {
			return err
		}
	}
	for _, e := range errs {
		sr.r.Log(slog.LevelWarn, "ClamAV couldn't scan a file", "detail", e)
	}
	return nil
}

func (sr *scanRun) hashOf(ctx context.Context, acct store.ID, rel string) string {
	rc, err := sr.files.Open(ctx, acct, rel)
	if err != nil {
		return ""
	}
	defer rc.Close()
	h := sha256.New()
	if _, err := io.Copy(h, rc); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

// found records a finding, keeping what people decided about the same
// file unless it changed since, and quarantines it when the scan says
// so.
func (sr *scanRun) found(ctx context.Context, f Finding) error {
	now := sr.m.clock()
	f.ID = f.key()
	f.FirstSeen, f.LastSeen, f.State, f.Changed = now, now, StateOpen, now
	rec := sr.m.records()
	if row, err := rec.get(ctx, recFinding, f.ID); err == nil {
		var old Finding
		if json.Unmarshal(row.Doc, &old) == nil {
			f.FirstSeen = old.FirstSeen
			if old.State == StateIgnored && old.SHA256 == f.SHA256 {
				f.State, f.By = StateIgnored, old.By
			}
			if old.State == f.State {
				f.Changed = old.Changed
			}
			if sr.seen[f.ID] {
				// ClamAV found what the rules found in this run already:
				// the finding says both, and counts once.
				if old.State == StateOpen && old.Engine == "rules" && f.Engine == "clamav" {
					old.Title, old.Rule, old.Engine = old.Title+"; "+f.Title, old.Rule+", "+f.Rule, "clamav"
					return sr.m.putFinding(ctx, old)
				}
				return nil
			}
		}
	}
	if sr.seen[f.ID] {
		return nil
	}
	sr.seen[f.ID] = true
	if f.State == StateOpen && sr.m.markedSafe(ctx, f.Account, f.SHA256) {
		// The same contents were marked as safe elsewhere in the account.
		f.State, f.By = StateIgnored, "marked as safe"
	}
	if f.State == StateIgnored {
		return sr.m.putFinding(ctx, f)
	}
	sr.run.Found++
	sr.r.Log(slog.LevelWarn, "found "+f.Title, "account", f.Account, "path", f.Path, "rule", f.Rule)
	if err := sr.m.putFinding(ctx, f); err != nil {
		return err
	}
	sr.m.publish(ctx, events.Event{
		Type: EventFindingCreated, Severity: severityOf(f.Severity), Subject: sr.scan.ID, Kind: Scan.Name(), Scope: f.Scope, Job: sr.run.Job,
		Message: fmt.Sprintf("Found %s in %s", f.Title, f.Path),
	}, f)
	sr.m.counts.add("found", 1)
	if sr.scan.Spec.Quarantine {
		if _, err := sr.m.quarantine(ctx, &f, "scan "+sr.scan.Spec.Name); err != nil {
			sr.r.Log(slog.LevelWarn, "couldn't quarantine a file", "path", f.Path, "error", err)
		} else {
			sr.run.Quarantined++
		}
	}
	return nil
}

// resolveGone marks resolved the open findings of the accounts a whole
// run read that it didn't find again: their files are gone or fixed.
func (sr *scanRun) resolveGone(ctx context.Context) {
	rows, err := sr.m.records().list(ctx, recordQuery{Kind: recFinding, All: true, States: []string{StateOpen}, Owner: string(sr.scan.ID)})
	if err != nil {
		return
	}
	for _, f := range decodeRows[Finding](rows) {
		if sr.seen[f.ID] || !sr.covered[f.Account] || !sr.underRoots(f.Path) {
			continue
		}
		// Only what this run's engines could have found again.
		if (f.Engine == "clamav" && (!sr.scan.Spec.Malware || sr.unclammed[f.Account])) || (f.Engine == "rules" && !sr.scan.Spec.WebShells) {
			continue
		}
		f.State, f.By, f.Changed = StateResolved, "scan "+sr.scan.Spec.Name, sr.m.clock()
		_ = sr.m.putFinding(ctx, f)
	}
}

func (sr *scanRun) underRoots(p string) bool {
	for _, root := range sr.roots() {
		if root == "" || p == root || strings.HasPrefix(p, root+"/") {
			return true
		}
	}
	return false
}

// finishRun keeps the run, writes the scan's status and tells observers.
func (m *Module) finishRun(ctx context.Context, sr *scanRun) {
	run := sr.run
	if row, err := encodeRow(recRun, run.Run, accountOf(run.Scope), run.Outcome, string(run.Scan), run.Started, run); err == nil {
		if err := m.records().put(ctx, row); err != nil {
			m.log().Warn("keeping a scan's run", "error", err)
		}
	}
	m.counts.add("runs_"+run.Outcome, 1)
	if len(sr.args.Paths) == 0 {
		m.writeScanStatus(ctx, sr.scan.ID, func(st *ScanStatus) {
			summary := run.RunSummary
			st.Last = &summary
		})
	} else {
		m.writeScanStatus(ctx, sr.scan.ID, func(*ScanStatus) {})
	}
	severity := events.SeverityInfo
	if run.Outcome == "failed" {
		severity = events.SeverityError
	}
	m.publish(ctx, events.Event{
		Type: EventRunFinished, Severity: severity, Subject: sr.scan.ID, Kind: Scan.Name(), Scope: run.Scope, Job: run.Job,
		Message: fmt.Sprintf("The scan %s read %d files: %s", sr.scan.Spec.Name, run.Files, run.Outcome),
	}, run)
	if svc := m.services(); svc != nil && svc.Hooks != nil {
		svc.Hooks.Notify(ctx, hooks.Point(PointRunAfter), auth.System("security"), RunAfter{Run: run, Findings: m.findingsOfRun(ctx, sr)})
	}
}

// findingsOfRun lists what a run found, for the hook after it.
func (m *Module) findingsOfRun(ctx context.Context, sr *scanRun) []Finding {
	var out []Finding
	for id := range sr.seen {
		if row, err := m.records().get(ctx, recFinding, id); err == nil {
			var f Finding
			if json.Unmarshal(row.Doc, &f) == nil && f.State != StateIgnored {
				out = append(out, f)
			}
		}
	}
	return out
}

// writeScanStatus changes a scan's status as the store has it now: what
// was last run, its open findings and when it runs next. The status is
// read in the write that changes it, so what a reconcile stored meanwhile
// stays.
func (m *Module) writeScanStatus(ctx context.Context, id store.ID, change func(*ScanStatus)) {
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return
	}
	open, now := m.openFindings(ctx, id), m.clock()
	err := svc.Store.Write(ctx, store.WriteMeta{Actor: "system:security"}, func(tx store.Tx) error {
		cur, err := Scan.Get(ctx, tx, id)
		if err != nil || cur.Deleted() {
			return err
		}
		st := cur.Status
		change(&st)
		st.Open = open
		var last time.Time
		if st.Last != nil {
			last = st.Last.Started
		}
		st.Next = nil
		if next := cur.Spec.Schedule.due(last, cur.Spec.Hour, now); !next.IsZero() {
			st.Next = &next
		}
		raw, err := json.Marshal(st)
		if err != nil {
			return err
		}
		return tx.UpdateStatus(ctx, id, raw)
	})
	if err != nil && !store.ErrNotFound.Is(err) {
		m.log().Warn("writing a scan's status", "scan", id, "error", err)
	}
}

// accountOf is the account a scope is, or "" for the server.
func accountOf(s store.Scope) string {
	if s.Level == store.ScopeAccount {
		return string(s.ID)
	}
	return ""
}

// forgetScan drops a deleted scan's runs and findings. A finding whose
// file the quarantine holds stays, without its scan, so the file can still
// be put back or deleted.
func (m *Module) forgetScan(ctx context.Context, id store.ID) error {
	rec := m.records()
	if err := rec.removeOf(ctx, recRun, "", string(id)); err != nil {
		return err
	}
	rows, err := rec.list(ctx, recordQuery{Kind: recFinding, All: true, Owner: string(id)})
	if err != nil {
		return err
	}
	for _, f := range decodeRows[Finding](rows) {
		if f.State == StateQuarantined {
			f.Scan = ""
			if err := m.putFinding(ctx, f); err != nil {
				return err
			}
			continue
		}
		if err := rec.remove(ctx, recFinding, f.ID); err != nil {
			return err
		}
	}
	return nil
}

// forgetArgs names the deleted account whose records go.
type forgetArgs struct {
	Account store.ID `json:"account"`
}

// runForget is the job that forgets a deleted account.
func (m *Module) runForget(ctx context.Context, _ *jobs.Job, raw json.RawMessage, r jobs.Reporter) (any, error) {
	var args forgetArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, err
	}
	if args.Account == "" {
		return nil, nil
	}
	r.Progress(0, 1, "Forgetting the account's findings and quarantined files")
	if err := m.forgetAccount(ctx, args.Account); err != nil {
		return nil, err
	}
	r.Progress(1, 1, "Done")
	return nil, nil
}

// forgetAccount drops what the module kept of a deleted account: its
// findings and runs, and its files in quarantine, which are deleted for
// good.
func (m *Module) forgetAccount(ctx context.Context, acct store.ID) error {
	rec := m.records()
	rows, err := rec.list(ctx, recordQuery{Kind: recQuarantine, Accounts: []string{string(acct)}})
	if err != nil {
		return err
	}
	svc := m.services()
	for _, q := range decodeRows[QuarantinedFile](rows) {
		if svc != nil && svc.Agent != nil {
			client, err := agentOn(ctx, svc, q.Server)
			if err != nil {
				return err
			}
			if _, err := Purge.Call(ctx, client, PurgeInput{ID: q.ID}, agent.CallOptions{}); err != nil {
				return err
			}
		}
		if err := rec.remove(ctx, recQuarantine, q.ID); err != nil {
			return err
		}
	}
	for _, kind := range []string{recFinding, recRun} {
		if err := rec.removeOf(ctx, kind, string(acct), ""); err != nil {
			return err
		}
	}
	return nil
}

// putFinding keeps a finding, listed by when something last happened to
// it.
func (m *Module) putFinding(ctx context.Context, f Finding) error {
	row, err := encodeRow(recFinding, f.ID, string(f.Account), f.State, string(f.Scan), f.touched(), f)
	if err != nil {
		return err
	}
	return m.records().put(ctx, row)
}

// openFindings counts a scan's findings nobody dealt with yet.
func (m *Module) openFindings(ctx context.Context, scan store.ID) int {
	rows, err := m.records().list(ctx, recordQuery{Kind: recFinding, All: true, States: []string{StateOpen}, Owner: string(scan)})
	if err != nil {
		return 0
	}
	return len(rows)
}

// quarantine moves a finding's file into quarantine.
func (m *Module) quarantine(ctx context.Context, f *Finding, by string) (QuarantinedFile, error) {
	svc := m.services()
	if svc == nil || svc.Agent == nil {
		return QuarantinedFile{}, i18n.ErrUnavailable.New("what", "The agent")
	}
	slug, err := slugOf(ctx, svc.Store, f.Account)
	if err != nil {
		return QuarantinedFile{}, err
	}
	// The file is on the server the account runs on, and its quarantined
	// copy is kept there.
	server := accountServer(ctx, svc.Store, f.Account)
	client, err := agentOn(ctx, svc, server)
	if err != nil {
		return QuarantinedFile{}, err
	}
	id := newQuarantineID()
	out, err := Quarantine.Call(ctx, client, QuarantineInput{ID: id, Account: slug, Path: f.Path, SHA256: f.SHA256}, agent.CallOptions{})
	if err != nil {
		return QuarantinedFile{}, err
	}
	now := m.clock()
	qf := QuarantinedFile{
		ID: id, Account: f.Account, Scope: f.Scope, Path: f.Path, Size: out.Size, SHA256: out.SHA256, Mode: out.Mode,
		Reason: f.Title, Finding: f.ID, At: now, By: by, Expires: now.AddDate(0, 0, m.settingsOf(ctx).QuarantineDays), Server: server,
	}
	row, err := encodeRow(recQuarantine, id, string(f.Account), "", f.ID, now, qf)
	if err != nil {
		return QuarantinedFile{}, err
	}
	if err := m.records().put(ctx, row); err != nil {
		return QuarantinedFile{}, err
	}
	f.State, f.Quarantine, f.By, f.Changed = StateQuarantined, id, by, now
	if err := m.putFinding(ctx, *f); err != nil {
		return QuarantinedFile{}, err
	}
	m.counts.add("quarantined", 1)
	m.publish(ctx, events.Event{Type: EventQuarantined, Severity: events.SeverityNotice, Scope: f.Scope, Message: "Moved " + f.Path + " into quarantine"}, qf)
	return qf, nil
}

// previewQuarantine says what quarantining a finding's file would do,
// changing nothing: the agent checks the file is still a regular file to
// move, and the quarantined copy would be kept for the days the settings
// say.
func (m *Module) previewQuarantine(ctx context.Context, f Finding) (QuarantinedFile, error) {
	svc := m.services()
	if svc == nil || svc.Agent == nil {
		return QuarantinedFile{}, i18n.ErrUnavailable.New("what", "The agent")
	}
	slug, err := slugOf(ctx, svc.Store, f.Account)
	if err != nil {
		return QuarantinedFile{}, err
	}
	server := accountServer(ctx, svc.Store, f.Account)
	client, err := agentOn(ctx, svc, server)
	if err != nil {
		return QuarantinedFile{}, err
	}
	out, err := Quarantine.Call(ctx, client, QuarantineInput{ID: newQuarantineID(), Account: slug, Path: f.Path, SHA256: f.SHA256}, agent.CallOptions{Check: true})
	if err != nil {
		return QuarantinedFile{}, err
	}
	now := m.clock()
	return QuarantinedFile{
		Account: f.Account, Scope: f.Scope, Path: f.Path, Size: out.Size, SHA256: f.SHA256, Mode: out.Mode,
		Reason: f.Title, Finding: f.ID, At: now, Expires: now.AddDate(0, 0, m.settingsOf(ctx).QuarantineDays), Server: server,
	}, nil
}

// useClam notes that a scan starts or stops using ClamAV's scanner. While
// one uses it, the scanner holds clamLock shared, so stopping it idle,
// which takes the lock alone, never cuts a scan short.
func (m *Module) useClam(busy bool) {
	if busy {
		m.clamLock.RLock()
	}
	m.mu.Lock()
	m.lastScan = m.now()
	m.mu.Unlock()
	if !busy {
		m.clamLock.RUnlock()
	}
}

// severityOf is how urgent a finding's event is.
func severityOf(s Severity) events.Severity {
	if s == SeverityCritical {
		return events.SeverityCritical
	}
	if s == SeverityHigh {
		return events.SeverityError
	}
	return events.SeverityWarning
}
