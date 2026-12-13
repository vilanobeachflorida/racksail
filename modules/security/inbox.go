package security

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// maxInboxFindings bounds the findings the inbox shows one by one.
const maxInboxFindings = 200

// signaturesStale is how old ClamAV's signatures may get before the inbox
// says so; freshclam fetches new ones several times a day.
const signaturesStale = 3 * 24 * time.Hour

// InboxSources implements modules.InboxProvider: web shells and malware
// nobody has dealt with yet, scans that failed, system files that changed
// since the baseline, and ClamAV signatures gone stale.
func (m *Module) InboxSources(svc *modules.Services) []inbox.Registration {
	m.use(svc)
	// What scans find and integrity changes are items of their own while
	// they are open, so the alerts of their events would only repeat them,
	// and outlast a finding quarantined or a baseline accepted.
	return []inbox.Registration{{Name: "security", Owner: "security", Source: inbox.SourceFunc(m.inboxItems),
		Covers: []string{EventFindingCreated, EventIntegrityChanged}}}
}

// reaches reports whether a query reaches scope.
func reaches(q inbox.Query, scope store.Scope) bool {
	if q.All {
		return true
	}
	for _, s := range q.Scopes {
		if s == scope || s.Level == store.ScopeServer {
			return true
		}
	}
	return false
}

// findingsReached reads the open findings of the owners a query reaches,
// newest first, so someone with a few accounts sees theirs however many
// the server holds.
func findingsReached(q inbox.Query) recordQuery {
	fq := recordQuery{Kind: recFinding, States: []string{StateOpen}, Limit: maxInboxFindings}
	if q.All {
		fq.All = true
		return fq
	}
	for _, s := range q.Scopes {
		switch s.Level {
		case store.ScopeServer:
			fq.All, fq.Accounts = true, nil
			return fq
		case store.ScopeAccount:
			fq.Accounts = append(fq.Accounts, string(s.ID))
		}
	}
	return fq
}

func (m *Module) inboxItems(ctx context.Context, q inbox.Query) ([]inbox.Item, error) {
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return nil, nil
	}
	now := q.Now
	if now.IsZero() {
		now = m.clock()
	}
	var out []inbox.Item
	rows, err := m.records().list(ctx, findingsReached(q))
	if err != nil {
		return nil, err
	}
	for _, f := range decodeRows[Finding](rows) {
		if !reaches(q, f.Scope) {
			continue
		}
		code, title := "web_shell_found", fmt.Sprintf("A web shell was found in %s", f.Path)
		if f.Engine == "clamav" {
			code, title = "malware_found", fmt.Sprintf("Malware was found in %s", f.Path)
		}
		item := inbox.Item{
			ID: "security.finding/" + f.ID, Category: inbox.CategoryAlert, Severity: severityOf(f.Severity), Code: code,
			Params: map[string]string{"path": f.Path, "rule": f.Title, "severity": string(f.Severity), "finding": f.ID, "account": string(f.Account)},
			Title:  title, Message: f.Title, Time: f.LastSeen, Scope: f.Scope, Version: f.SHA256 + f.Rule,
			Actions: []inbox.Action{{Type: inbox.ActionDocs, Title: "What to do about it", Target: "modules/security"}},
			Access:  inbox.Access{Permission: PermFindingRead, Scope: f.Scope},
		}
		if f.Scan != "" {
			item.Subject, item.Kind = f.Scan, Scan.Name()
			item.Actions = append([]inbox.Action{{Type: inbox.ActionOpenResource, Title: "Open the scan", Target: string(f.Scan)}}, item.Actions...)
		}
		out = append(out, item)
	}
	err = eachScan(ctx, svc.Store, func(s *store.Object[ScanSpec, ScanStatus]) bool {
		if !reaches(q, s.Scope) {
			return true
		}
		meta := s.Meta
		if s.Status.Waiting == waitingFiles {
			out = append(out, inbox.Item{
				ID: "security.waiting/" + string(s.ID), Category: inbox.CategoryAlert, Severity: events.SeverityWarning, Code: "scan_waiting",
				Params: map[string]string{"scan": s.Spec.Name},
				Title:  "The scan " + s.Spec.Name + " waits for Files and terminal", Message: ErrNoFiles.New().Error(), Time: s.UpdatedAt,
				Subject: s.ID, Kind: Scan.Name(), Scope: s.Scope, Version: waitingFiles,
				Actions: []inbox.Action{{Type: inbox.ActionOpenResource, Title: "Open the scan", Target: string(s.ID)}},
				Access:  inbox.Access{Resource: &meta},
			})
			return true
		}
		if s.Status.Last == nil || s.Status.Last.Outcome != "failed" {
			return true
		}
		last := s.Status.Last
		out = append(out, inbox.Item{
			ID: "security.run/" + string(s.ID), Category: inbox.CategoryAlert, Severity: events.SeverityError, Code: "scan_failed",
			Params: map[string]string{"scan": s.Spec.Name, "reason": last.Message},
			Title:  "The scan " + s.Spec.Name + " failed", Message: last.Message, Time: last.Finished, Subject: s.ID, Kind: Scan.Name(), Scope: s.Scope,
			Version: last.Run,
			Actions: []inbox.Action{{Type: inbox.ActionOpenResource, Title: "Open the scan", Target: string(s.ID)}},
			Access:  inbox.Access{Resource: &meta},
		})
		return true
	})
	if err != nil {
		return nil, err
	}
	if reaches(q, store.ServerScope()) {
		if objs, _, err := Integrity.List(ctx, svc.Store, store.Query{Limit: 1}); err == nil && len(objs) > 0 && !objs[0].Deleted() {
			in := objs[0]
			if last := in.Status.Last; last != nil && !last.Failed && !last.Accepted && (last.Rekeyed || last.Changed+last.Added+last.Removed > 0) {
				version := last.Digest
				if version == "" {
					version = last.At.Format(time.RFC3339Nano)
				}
				item := inbox.Item{
					ID: "security.integrity", Category: inbox.CategoryAlert, Severity: events.SeverityWarning, Code: "integrity_changed",
					Params: map[string]string{"count": strconv.Itoa(last.Changed + last.Added + last.Removed), "changed": strconv.Itoa(last.Changed), "added": strconv.Itoa(last.Added), "removed": strconv.Itoa(last.Removed)},
					Title:  fmt.Sprintf("%d system files differ from the baseline", last.Changed+last.Added+last.Removed),
					Time:   last.At, Subject: in.ID, Kind: Integrity.Name(), Scope: in.Scope,
					Version: version,
					Actions: []inbox.Action{{Type: inbox.ActionOpenResource, Title: "See what changed", Target: string(in.ID)}},
					Access:  inbox.Access{Permission: PermIntegrityRead, Scope: store.ServerScope()},
				}
				if last.Rekeyed {
					// Contents went uncompared, which matters more than the
					// count.
					item.Code = "integrity_rekeyed"
					item.Title = "The key system files are hashed with changed, so their contents can't be checked until a new baseline is accepted"
				}
				out = append(out, item)
			}
		}
		if info := m.clamAVInfo(); info != nil && info.Updated != nil && now.Sub(*info.Updated) > signaturesStale {
			days := int(now.Sub(*info.Updated).Hours() / 24)
			out = append(out, inbox.Item{
				ID: "security.signatures", Category: inbox.CategoryAlert, Severity: events.SeverityWarning, Code: "signatures_outdated",
				Params: map[string]string{"days": strconv.Itoa(days), "updated": info.Updated.Format(time.RFC3339)},
				Title:  fmt.Sprintf("ClamAV's malware signatures are %d days old", days), Time: *info.Updated, Scope: store.ServerScope(),
				Version: info.Signatures,
				Actions: []inbox.Action{{Type: inbox.ActionDocs, Title: "Keep the signatures current", Target: "modules/security"}},
				Access:  inbox.Access{Permission: PermSignatureUpdate, Scope: store.ServerScope()},
			})
		}
	}
	return out, nil
}
