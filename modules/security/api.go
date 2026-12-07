package security

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

const apiTag = "Security scanning"

// FindingList is a page of findings.
type FindingList struct {
	Items []Finding `json:"items" doc:"The findings, newest first"`
	Next  string    `json:"next,omitempty" doc:"The cursor of the next page; empty on the last"`
}

// QuarantineList is a page of the quarantine's files.
type QuarantineList struct {
	Items []QuarantinedFile `json:"items" doc:"The quarantined files, newest first"`
	Next  string            `json:"next,omitempty" doc:"The cursor of the next page; empty on the last"`
}

// RunList is a page of scans' runs.
type RunList struct {
	Items []Run  `json:"items" doc:"The runs, newest first"`
	Next  string `json:"next,omitempty" doc:"The cursor of the next page; empty on the last"`
}

// IntegrityReport is integrity monitoring's baseline and last check.
type IntegrityReport struct {
	Integrity store.ID         `json:"integrity,omitempty" doc:"Integrity monitoring's resource, once it is set up"`
	Failed    string           `json:"failed,omitempty" doc:"Why the last check couldn't finish, when it couldn't"`
	Baseline  *BaselineSummary `json:"baseline,omitempty" doc:"The baseline the files are checked against"`
	Paths     []string         `json:"paths,omitempty" doc:"The folders the baseline covers"`
	Note      string           `json:"note,omitempty" doc:"Why the baseline was recorded"`
	Check     *Check           `json:"check,omitempty" doc:"The last check, with the files that differ"`
}

// Summary counts what needs a look, of what the caller may see.
type Summary struct {
	Open int `json:"open" doc:"Findings nobody has dealt with yet"`
	// Severity counts the open findings by how sure their rule is.
	Severity map[string]int `json:"severity" doc:"The open findings by severity: critical, high and medium"`
	// Quarantined is left out for those who may not see the quarantine.
	Quarantined *int `json:"quarantined,omitempty" doc:"Files the quarantine holds, for those who may see it"`
}

// Engines describes what scans look with.
type Engines struct {
	Rules  []Rule    `json:"rules" doc:"Racksail's rules for PHP web shells"`
	ClamAV *ClamInfo `json:"clamav,omitempty" doc:"ClamAV's version, signatures and services, once a scan looks for malware"`
}

type findingsInput struct {
	State   string   `query:"state" enum:"open,quarantined,ignored,resolved," doc:"Only findings in this state"`
	Account store.ID `query:"account" doc:"Only findings in this account's files"`
	Scan    store.ID `query:"scan" doc:"Only what this scan found"`
	Folder  string   `query:"folder" maxLength:"1024" doc:"Only findings of files below this folder of the account's files, such as sites/blog; needs account or site"`
	Site    store.ID `query:"site" doc:"Only findings of this site's files, in its account's"`
	Limit   int      `query:"limit" minimum:"0" maximum:"500" doc:"How many to list; 100 when left out"`
	Cursor  string   `query:"cursor" maxLength:"200" doc:"Where to go on from: the previous page's next"`
}

// FindingStateRequest says what becomes of a finding.
type FindingStateRequest struct {
	State string `json:"state" enum:"open,ignored,resolved" doc:"ignored for a file that is safe, resolved once it is dealt with, open to look at it again"`
}

type findingStateInput struct {
	api.KeyedParams
	ID   string `path:"id" pattern:"^f[0-9a-f]{24}$" doc:"The finding"`
	Body FindingStateRequest
}

type findingQuarantineInput struct {
	api.KeyedParams
	ID string `path:"id" pattern:"^f[0-9a-f]{24}$" doc:"The finding"`
}

type quarantineListInput struct {
	Account store.ID `query:"account" doc:"Only files taken from this account"`
	Limit   int      `query:"limit" minimum:"0" maximum:"500" doc:"How many to list; 100 when left out"`
	Cursor  string   `query:"cursor" maxLength:"200" doc:"Where to go on from: the previous page's next"`
}

// RestoreRequest says where a quarantined file goes back to.
type RestoreRequest struct {
	Path string `json:"path,omitempty" maxLength:"4096" doc:"Where the file goes within the account's files; where it was when left out"`
}

type restoreInput struct {
	api.KeyedParams
	ID   string `path:"id" pattern:"^q[0-9a-f]{24}$" doc:"The quarantined file"`
	Body RestoreRequest
}

type purgeInput struct {
	api.KeyedParams
	ID string `path:"id" pattern:"^q[0-9a-f]{24}$" doc:"The quarantined file"`
}

type runsInput struct {
	Scan   store.ID `query:"scan" doc:"Only this scan's runs"`
	Limit  int      `query:"limit" minimum:"0" maximum:"500" doc:"How many to list; 50 when left out"`
	Cursor string   `query:"cursor" maxLength:"200" doc:"Where to go on from: the previous page's next"`
}

type signaturesInput struct {
	api.KeyedParams
}

type findingOutput struct {
	Status int
	Body   Finding
}
type findingListOutput struct{ Body FindingList }
type quarantinedOutput struct {
	Status int
	Body   QuarantinedFile
}
type quarantineListOutput struct{ Body QuarantineList }
type runListOutput struct{ Body RunList }
type integrityOutput struct{ Body IntegrityReport }
type summaryOutput struct{ Body Summary }
type enginesOutput struct{ Body Engines }

// SignatureUpdate is what asking ClamAV for new signatures did, or would
// do for a dry run: restart its signature updater.
type SignatureUpdate struct {
	agent.Result
}

type signaturesOutput struct {
	Status int
	Body   SignatureUpdate
}

// answer is a change's status: 200 for a dry run's preview, 202 once it
// is done.
func answer(dryRun bool) int {
	if dryRun {
		return http.StatusOK
	}
	return http.StatusAccepted
}

// reader answers whether the signed-in actor holds a permission where
// records belong, asking the authorizer once per owner.
type reader struct {
	ctx   context.Context
	svc   *modules.Services
	perm  auth.Permission
	actor *auth.Actor
	seen  map[store.Scope]bool
}

func newReader(ctx context.Context, svc *modules.Services, perm auth.Permission) (*reader, error) {
	actor, err := api.Actor(ctx)
	if err != nil {
		return nil, err
	}
	return &reader{ctx: ctx, svc: svc, perm: perm, actor: actor, seen: map[store.Scope]bool{}}, nil
}

func (r *reader) may(scope store.Scope) bool {
	if ok, done := r.seen[scope]; done {
		return ok
	}
	ok := r.svc.Authorizer != nil && r.svc.Authorizer.Authorize(r.ctx, r.actor, r.perm, auth.Target{Scope: scope}) == nil
	r.seen[scope] = ok
	return ok
}

// narrow limits a query of everyone's rows to the accounts the reader's
// grants cover, when the authorizer can list them, so a page fills from
// what the reader may see rather than from the whole server's rows. Rows
// are still checked one by one.
func (r *reader) narrow(q *recordQuery) {
	if !q.All {
		return
	}
	sa, ok := r.svc.Authorizer.(auth.ScopeAuthorizer)
	if !ok {
		return
	}
	scopes, all, err := sa.Scopes(r.ctx, r.actor, r.perm)
	if err != nil || all {
		return
	}
	var accounts []string
	server := false
	for _, s := range scopes {
		switch s.Level {
		case store.ScopeAccount:
			accounts = append(accounts, string(s.ID))
		case store.ScopeServer:
			server = true
		default:
			// A grant the authorizer couldn't list the accounts of.
			return
		}
	}
	q.All, q.Accounts, q.Server = false, accounts, server
}

// readsSomewhere checks that the signed-in actor holds perm on some scope,
// as anyone who reads an account's findings does.
func (m *Module) readsSomewhere(ctx context.Context, svc *modules.Services, perm auth.Permission) error {
	actor, err := api.Actor(ctx)
	if err != nil {
		return err
	}
	if sa, ok := svc.Authorizer.(auth.ScopeAuthorizer); ok {
		if scopes, all, err := sa.Scopes(ctx, actor, perm); err == nil && (all || len(scopes) > 0) {
			return nil
		}
	}
	return api.Authorize(ctx, svc.Authorizer, perm, auth.Target{Scope: store.ServerScope()})
}

// rowScope is who a row belongs to: its account, or the server.
func rowScope(r recordRow) store.Scope {
	if r.Account == "" {
		return store.ServerScope()
	}
	return store.AccountScope(store.ID(r.Account))
}

// page lists the rows of a query the reader may see, newest first, from a
// cursor. It reads on past rows the reader may not see until the page is
// full, and returns the cursor of the next page, empty after the last.
func (m *Module) page(ctx context.Context, rd *reader, q recordQuery, cursor string, limit int) ([]recordRow, string, error) {
	rd.narrow(&q)
	if cursor != "" {
		t, id, ok := parseCursor(cursor)
		if !ok {
			return nil, "", i18n.ErrBadRequest.New("reason", "the cursor isn't one a page of this list gave")
		}
		q.Before, q.BeforeID = t, id
	}
	batch := max(limit+1, 200)
	var out []recordRow
	for {
		q.Limit = batch
		rows, err := m.records().list(ctx, q)
		if err != nil {
			return nil, "", err
		}
		for _, r := range rows {
			if !rd.may(rowScope(r)) {
				continue
			}
			out = append(out, r)
			if len(out) > limit {
				last := out[limit-1]
				return out[:limit], cursorOf(last.At, last.ID), nil
			}
		}
		if len(rows) < batch {
			return out, "", nil
		}
		last := rows[len(rows)-1]
		q.Before, q.BeforeID = last.At, last.ID
	}
}

// countVisible counts the rows of a query the reader may see by a field of
// their records: in the database when the reader's grants narrow the query
// to whole accounts or cover the server, and row by row otherwise.
func (m *Module) countVisible(ctx context.Context, rd *reader, q recordQuery, field string) (map[string]int, error) {
	rd.narrow(&q)
	if !q.All || rd.may(store.ServerScope()) {
		if field == "" {
			n, err := m.records().count(ctx, q)
			return map[string]int{"": n}, err
		}
		return m.records().countBy(ctx, q, field)
	}
	out := map[string]int{}
	q.Limit = 1000
	for {
		rows, err := m.records().list(ctx, q)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			if !rd.may(rowScope(r)) {
				continue
			}
			v := ""
			if field != "" {
				var doc map[string]any
				if json.Unmarshal(r.Doc, &doc) == nil {
					v, _ = doc[field].(string)
				}
			}
			out[v]++
		}
		if len(rows) < q.Limit {
			return out, nil
		}
		last := rows[len(rows)-1]
		q.Before, q.BeforeID = last.At, last.ID
	}
}

// RegisterAPI implements modules.APIProvider: what scans found, the
// quarantine, the scans' runs, integrity monitoring's report and ClamAV.
func (m *Module) RegisterAPI(a huma.API, svc *modules.Services) {
	m.use(svc)
	op := func(id, method, p, summary, description, operation string, perm auth.Permission, risk store.Risk) huma.Operation {
		o := huma.Operation{OperationID: id, Method: method, Path: api.Prefix + p, Tags: []string{apiTag}, Security: api.Protected, Summary: summary, Description: description}
		info := api.Info{Kind: Scan.Name(), Operation: operation, Permission: string(perm), Risk: risk}
		if risk != store.RiskRead {
			info.DryRun = true
			// A change answers what it would do with 200 for a dry run,
			// and what it did with 202.
			var body reflect.Type
			switch id {
			case "setSecurityFindingState":
				body = reflect.TypeFor[Finding]()
			case "updateSecuritySignatures":
				body = reflect.TypeFor[SignatureUpdate]()
			default:
				body = reflect.TypeFor[QuarantinedFile]()
			}
			o.Responses = api.ChangeResponses(a, body, "What the change would do, for a dry run", "What it did")
		}
		if method == http.MethodDelete {
			info.Destructive = true
		}
		api.Describe(&o, info)
		return o
	}

	huma.Register(a, op("listSecurityFindings", http.MethodGet, "/security/findings", "List what scans found",
		"Lists the findings in the files the caller may see, newest first, a page at a time: each file a rule or ClamAV matched, how sure the "+
			"match is, and whether someone dealt with it.", "list findings", PermFindingRead, store.RiskRead),
		func(ctx context.Context, in *findingsInput) (*findingListOutput, error) {
			rd, err := newReader(ctx, svc, PermFindingRead)
			if err != nil {
				return nil, err
			}
			q := recordQuery{Kind: recFinding, All: true, Owner: string(in.Scan)}
			if in.State != "" {
				q.States = []string{in.State}
			}
			if in.Account != "" {
				q.All, q.Accounts = false, []string{string(in.Account)}
			}
			if in.Folder != "" {
				clean, ok := cleanScanPath(strings.TrimSuffix(in.Folder, "/"))
				if !ok || clean == "" || (in.Account == "" && in.Site == "") {
					return nil, i18n.Invalid(i18n.Field("query.folder", ErrBadFilePath, "path", in.Folder))
				}
				q.Folder = clean + "/"
			}
			if in.Site != "" {
				// Where a site's files are is web hosting's to say, so the
				// folder is worked out here rather than by each screen.
				acct, dir, ok := m.siteFolder(ctx, in.Site)
				dir += "/"
				switch {
				case !ok, in.Account != "" && in.Account != acct, !strings.HasPrefix(q.Folder, dir) && !strings.HasPrefix(dir, q.Folder):
					return &findingListOutput{Body: FindingList{Items: []Finding{}}}, nil
				case len(dir) > len(q.Folder):
					q.Folder = dir
				}
				q.All, q.Accounts = false, []string{string(acct)}
			}
			limit := in.Limit
			if limit == 0 {
				limit = 100
			}
			rows, next, err := m.page(ctx, rd, q, in.Cursor, limit)
			if err != nil {
				return nil, err
			}
			return &findingListOutput{Body: FindingList{Items: decodeRows[Finding](rows), Next: next}}, nil
		})

	huma.Register(a, op("getSecuritySummary", http.MethodGet, "/security/summary", "Count what needs a look",
		"Counts the open findings in the files the caller may see, by severity, and the files the quarantine holds when the caller may see "+
			"those, for the home screen and the module's overview.", "show summary", PermFindingRead, store.RiskRead),
		func(ctx context.Context, _ *struct{}) (*summaryOutput, error) {
			if err := m.readsSomewhere(ctx, svc, PermFindingRead); err != nil {
				return nil, err
			}
			rd, err := newReader(ctx, svc, PermFindingRead)
			if err != nil {
				return nil, err
			}
			bySeverity, err := m.countVisible(ctx, rd, recordQuery{Kind: recFinding, All: true, States: []string{StateOpen}}, "severity")
			if err != nil {
				return nil, err
			}
			out := Summary{Severity: map[string]int{}}
			for sev, n := range bySeverity {
				out.Severity[sev] += n
				out.Open += n
			}
			if m.readsSomewhere(ctx, svc, PermQuarantineRead) == nil {
				qrd, err := newReader(ctx, svc, PermQuarantineRead)
				if err != nil {
					return nil, err
				}
				held, err := m.countVisible(ctx, qrd, recordQuery{Kind: recQuarantine, All: true}, "")
				if err != nil {
					return nil, err
				}
				n := held[""]
				out.Quarantined = &n
			}
			return &summaryOutput{Body: out}, nil
		})

	huma.Register(a, op("setSecurityFindingState", http.MethodPost, "/security/findings/{id}/state", "Ignore or resolve a finding",
		"Marks a finding as ignored, for a file that is safe, which later scans and deploy checks leave alone until the file changes; as resolved, "+
			"once it was dealt with; or as open again.", "set finding state", PermFindingManage, store.RiskLow),
		func(ctx context.Context, in *findingStateInput) (*findingOutput, error) {
			f, err := m.authorizedFinding(ctx, svc, in.ID, PermFindingManage)
			if err != nil {
				return nil, err
			}
			if f.State == StateQuarantined {
				return nil, ErrFindingState.New("state", f.State)
			}
			return api.Keyed(ctx, "setSecurityFindingState", in.KeyedParams, func() (*findingOutput, error) {
				if in.DryRun {
					f.State = in.Body.State
					return &findingOutput{Status: answer(in.DryRun), Body: f}, nil
				}
				actor, _ := api.Actor(ctx)
				f.State, f.By, f.Changed = in.Body.State, actor.String(), m.clock()
				if err := m.putFinding(ctx, f); err != nil {
					return nil, err
				}
				m.audit(ctx, svc, "security.finding."+in.Body.State, f.Scope, f.Path+" marked "+in.Body.State, nil)
				m.refreshScan(ctx, f.Scan)
				return &findingOutput{Status: answer(in.DryRun), Body: f}, nil
			})
		})

	huma.Register(a, op("quarantineSecurityFinding", http.MethodPost, "/security/findings/{id}/quarantine", "Quarantine a finding's file",
		"Moves the file a finding is about out of the account's files into the quarantine, where nothing the account runs can reach it. A file that "+
			"changed since it was found is left alone.", "quarantine finding", PermFindingManage, store.RiskMedium),
		func(ctx context.Context, in *findingQuarantineInput) (*quarantinedOutput, error) {
			f, err := m.authorizedFinding(ctx, svc, in.ID, PermFindingManage)
			if err != nil {
				return nil, err
			}
			if f.State == StateQuarantined || f.State == StateResolved {
				return nil, ErrFindingState.New("state", f.State)
			}
			if f.Entry != "" {
				return nil, ErrInArchive.New("file", f.Entry, "path", f.Path)
			}
			return api.Keyed(ctx, "quarantineSecurityFinding", in.KeyedParams, func() (*quarantinedOutput, error) {
				if in.DryRun {
					// The agent checks the file is still there to move.
					qf, err := m.previewQuarantine(ctx, f)
					if err != nil {
						return nil, movedOr(err, f.Path)
					}
					return &quarantinedOutput{Status: answer(true), Body: qf}, nil
				}
				actor, _ := api.Actor(ctx)
				qf, err := m.quarantine(ctx, &f, actor.String())
				m.audit(ctx, svc, "security.file.quarantine", f.Scope, "Quarantined "+f.Path, err)
				if err != nil {
					return nil, movedOr(err, f.Path)
				}
				m.refreshScan(ctx, f.Scan)
				return &quarantinedOutput{Status: answer(in.DryRun), Body: qf}, nil
			})
		})

	huma.Register(a, op("listSecurityQuarantine", http.MethodGet, "/security/quarantine", "List quarantined files",
		"Lists the files the quarantine holds that the caller may see, newest first, a page at a time, with where each was and when it is deleted for good.",
		"list quarantine", PermQuarantineRead, store.RiskRead),
		func(ctx context.Context, in *quarantineListInput) (*quarantineListOutput, error) {
			rd, err := newReader(ctx, svc, PermQuarantineRead)
			if err != nil {
				return nil, err
			}
			q := recordQuery{Kind: recQuarantine, All: true}
			if in.Account != "" {
				q.All, q.Accounts = false, []string{string(in.Account)}
			}
			limit := in.Limit
			if limit == 0 {
				limit = 100
			}
			rows, next, err := m.page(ctx, rd, q, in.Cursor, limit)
			if err != nil {
				return nil, err
			}
			return &quarantineListOutput{Body: QuarantineList{Items: decodeRows[QuarantinedFile](rows), Next: next}}, nil
		})

	huma.Register(a, op("restoreSecurityQuarantined", http.MethodPost, "/security/quarantine/{id}/restore", "Put a quarantined file back",
		"Puts a quarantined file back into the account's files, where it was or at another path, owned by the account's user. It never replaces a "+
			"file that is there now. Its finding is marked as ignored, so scans leave the file alone until it changes.",
		"restore quarantined", PermQuarantine, store.RiskHigh),
		func(ctx context.Context, in *restoreInput) (*quarantinedOutput, error) {
			qf, err := m.authorizedQuarantined(ctx, svc, in.ID)
			if err != nil {
				return nil, err
			}
			dest := qf.Path
			if in.Body.Path != "" {
				clean, ok := cleanScanPath(in.Body.Path)
				if !ok || clean == "" {
					return nil, i18n.Invalid(i18n.Field("body.path", ErrBadFilePath, "path", in.Body.Path))
				}
				dest = clean
			}
			slug, err := slugOf(ctx, svc.Store, qf.Account)
			if err != nil {
				return nil, err
			}
			// The copy is kept on the server its account ran on, and goes
			// back into the account's files only while it runs there.
			if accountServer(ctx, svc.Store, qf.Account) != qf.Server {
				if qf.Server == "" {
					return nil, ErrMovedOffPanel.New("path", qf.Path)
				}
				return nil, ErrRestoreMoved.New("path", qf.Path, "server", serverName(ctx, svc, qf.Server))
			}
			client, err := agentOn(ctx, svc, qf.Server)
			if err != nil {
				return nil, err
			}
			return api.Keyed(ctx, "restoreSecurityQuarantined", in.KeyedParams, func() (*quarantinedOutput, error) {
				_, err := Release.Call(ctx, client, ReleaseInput{ID: qf.ID, Account: slug, Path: dest, Mode: qf.Mode}, agent.CallOptions{Check: in.DryRun})
				if taken(err) {
					err = ErrRestoreTaken.New("path", dest)
				}
				if !in.DryRun {
					m.audit(ctx, svc, "security.file.restore", qf.Scope, "Put "+qf.Path+" back at "+dest, err)
				}
				if err != nil {
					return nil, err
				}
				if in.DryRun {
					return &quarantinedOutput{Status: answer(true), Body: qf}, nil
				}
				_ = m.records().remove(ctx, recQuarantine, qf.ID)
				actor, _ := api.Actor(ctx)
				if row, err := m.records().get(ctx, recFinding, qf.Finding); err == nil {
					var f Finding
					if json.Unmarshal(row.Doc, &f) == nil {
						f.State, f.Quarantine, f.By, f.Changed = StateIgnored, "", actor.String(), m.clock()
						_ = m.putFinding(ctx, f)
					}
				}
				qf.Path = dest
				m.publish(ctx, events.Event{Type: EventReleased, Severity: events.SeverityNotice, Scope: qf.Scope, Actor: actor, Message: "Put " + dest + " back from quarantine"}, qf)
				return &quarantinedOutput{Status: answer(in.DryRun), Body: qf}, nil
			})
		})

	huma.Register(a, op("deleteSecurityQuarantined", http.MethodDelete, "/security/quarantine/{id}", "Delete a quarantined file for good",
		"Deletes a quarantined file for good, before its time is up. It can't be undone.", "delete quarantined", PermQuarantine, store.RiskMedium),
		func(ctx context.Context, in *purgeInput) (*quarantinedOutput, error) {
			qf, err := m.authorizedQuarantined(ctx, svc, in.ID)
			if err != nil {
				return nil, err
			}
			return api.Keyed(ctx, "deleteSecurityQuarantined", in.KeyedParams, func() (*quarantinedOutput, error) {
				if in.DryRun {
					return &quarantinedOutput{Status: answer(in.DryRun), Body: qf}, nil
				}
				actor, _ := api.Actor(ctx)
				err := m.purge(ctx, qf, actor.String())
				m.audit(ctx, svc, "security.file.purge", qf.Scope, "Deleted the quarantined copy of "+qf.Path, err)
				if err != nil {
					return nil, err
				}
				return &quarantinedOutput{Status: answer(in.DryRun), Body: qf}, nil
			})
		})

	huma.Register(a, op("listSecurityRuns", http.MethodGet, "/security/runs", "List scans' runs",
		"Lists the runs of the scans the caller may see, newest first, a page at a time: when each ran, what started it, what it read and what it found.",
		"list runs", PermFindingRead, store.RiskRead),
		func(ctx context.Context, in *runsInput) (*runListOutput, error) {
			rd, err := newReader(ctx, svc, PermFindingRead)
			if err != nil {
				return nil, err
			}
			limit := in.Limit
			if limit == 0 {
				limit = 50
			}
			rows, next, err := m.page(ctx, rd, recordQuery{Kind: recRun, All: true, Owner: string(in.Scan)}, in.Cursor, limit)
			if err != nil {
				return nil, err
			}
			return &runListOutput{Body: RunList{Items: decodeRows[Run](rows), Next: next}}, nil
		})

	huma.Register(a, op("getSecurityIntegrityReport", http.MethodGet, "/security/integrity/report", "Show the system files that changed",
		"Shows integrity monitoring's baseline and its last check, with each system file that changed, appeared or went since the baseline.",
		"show integrity", PermIntegrityRead, store.RiskRead),
		func(ctx context.Context, _ *struct{}) (*integrityOutput, error) {
			if err := api.Authorize(ctx, svc.Authorizer, PermIntegrityRead, auth.Target{Scope: store.ServerScope()}); err != nil {
				return nil, err
			}
			out := IntegrityReport{}
			objs, _, err := Integrity.List(ctx, svc.Store, store.Query{Limit: 1})
			if err != nil {
				return nil, err
			}
			if len(objs) > 0 && !objs[0].Deleted() {
				out.Integrity = objs[0].ID
				if last := objs[0].Status.Last; last != nil && last.Failed {
					out.Failed = last.Message
				}
				if b, ok := m.baselineOf(ctx, objs[0].ID); ok {
					summary := b.BaselineSummary
					out.Baseline, out.Paths, out.Note = &summary, b.Paths, b.Note
				}
				if c, ok := m.checkOf(ctx, objs[0].ID); ok {
					out.Check = &c
				}
			}
			return &integrityOutput{Body: out}, nil
		})

	huma.Register(a, op("getSecurityEngines", http.MethodGet, "/security/engines", "Show what scans look with",
		"Lists Racksail's rules for PHP web shells and, once a scan looks for malware, ClamAV's version, the age of its signatures and whether "+
			"its scanner and signature updater run.", "show engines", PermFindingRead, store.RiskRead),
		func(ctx context.Context, _ *struct{}) (*enginesOutput, error) {
			// Anyone who may read findings somewhere may see the rules;
			// ClamAV's state is the server's, for those who read its
			// findings.
			server := api.Authorize(ctx, svc.Authorizer, PermFindingRead, auth.Target{Scope: store.ServerScope()}) == nil
			if !server {
				if err := m.readsSomewhere(ctx, svc, PermFindingRead); err != nil {
					return nil, err
				}
			}
			out := Engines{Rules: Rules()}
			if malware, _ := malwareElsewhere(ctx, svc.Store, ""); server && malware && svc.Agent != nil {
				if info, err := ClamAVInfo.Call(ctx, svc.Agent, ClamInfoInput{}, agent.CallOptions{}); err == nil {
					out.ClamAV = &info
					m.mu.Lock()
					m.clamInfo, m.clamAt = &info, m.clock()
					m.mu.Unlock()
				}
			}
			return &enginesOutput{Body: out}, nil
		})

	huma.Register(a, op("updateSecuritySignatures", http.MethodPost, "/security/clamav/signatures", "Check for new malware signatures now",
		"Has ClamAV's signature updater check for new signatures now, as it does on its own several times a day.",
		"update signatures", PermSignatureUpdate, store.RiskLow),
		func(ctx context.Context, in *signaturesInput) (*signaturesOutput, error) {
			if err := api.Authorize(ctx, svc.Authorizer, PermSignatureUpdate, auth.Target{Scope: store.ServerScope()}); err != nil {
				return nil, err
			}
			if malware, err := malwareElsewhere(ctx, svc.Store, ""); err != nil || !malware {
				if err != nil {
					return nil, err
				}
				return nil, ErrClamAVOff.New()
			}
			return api.Keyed(ctx, "updateSecuritySignatures", in.KeyedParams, func() (*signaturesOutput, error) {
				res, err := agent.RestartUnit.Call(ctx, svc.Agent, agent.UnitInput{Name: freshclamUnit}, agent.CallOptions{Check: in.DryRun})
				if !in.DryRun {
					m.audit(ctx, svc, "security.signatures.update", store.ServerScope(), "Checked for new malware signatures", err)
					m.mu.Lock()
					m.clamAt = time.Time{}
					m.mu.Unlock()
				}
				if err != nil {
					return nil, err
				}
				return &signaturesOutput{Status: answer(in.DryRun), Body: SignatureUpdate{Result: res}}, nil
			})
		})
}

// movedOr reports a file the agent found missing, or not as it was found,
// as moved; anything else is returned as it is.
func movedOr(err error, path string) error {
	if notFound(err) || agent.ErrInvalidInput.Is(err) || errors.Is(err, system.ErrInvalid) {
		return ErrFileMoved.New("path", path)
	}
	return err
}

// notFound and taken report what an agent call found missing or already
// there. An agent reached over the network sends only its error's code,
// not the machine's error under it, so both are matched.
func notFound(err error) bool {
	return agent.ErrNotFound.Is(err) || errors.Is(err, system.ErrNotFound)
}

func taken(err error) bool {
	return agent.ErrConflict.Is(err) || errors.Is(err, system.ErrExists)
}

// authorizedFinding reads a finding the signed-in actor may act on with
// perm; one they may not is reported as not found.
func (m *Module) authorizedFinding(ctx context.Context, svc *modules.Services, id string, perm auth.Permission) (Finding, error) {
	actor, err := api.Actor(ctx)
	if err != nil {
		return Finding{}, err
	}
	row, err := m.records().get(ctx, recFinding, id)
	var f Finding
	if err != nil || json.Unmarshal(row.Doc, &f) != nil || svc.Authorizer == nil || svc.Authorizer.Authorize(ctx, actor, PermFindingRead, auth.Target{Scope: f.Scope}) != nil {
		return Finding{}, i18n.ErrNotFound.New("what", "The finding")
	}
	if err := api.Authorize(ctx, svc.Authorizer, perm, auth.Target{Scope: f.Scope}); err != nil {
		return Finding{}, err
	}
	return f, nil
}

// authorizedQuarantined reads a quarantined file the signed-in actor may
// put back or delete.
func (m *Module) authorizedQuarantined(ctx context.Context, svc *modules.Services, id string) (QuarantinedFile, error) {
	actor, err := api.Actor(ctx)
	if err != nil {
		return QuarantinedFile{}, err
	}
	row, err := m.records().get(ctx, recQuarantine, id)
	var q QuarantinedFile
	if err != nil || json.Unmarshal(row.Doc, &q) != nil || svc.Authorizer == nil || svc.Authorizer.Authorize(ctx, actor, PermQuarantineRead, auth.Target{Scope: q.Scope}) != nil {
		return QuarantinedFile{}, i18n.ErrNotFound.New("what", "The quarantined file")
	}
	if err := api.Authorize(ctx, svc.Authorizer, PermQuarantine, auth.Target{Scope: q.Scope}); err != nil {
		return QuarantinedFile{}, err
	}
	if svc.Agent == nil {
		return QuarantinedFile{}, i18n.ErrUnavailable.New("what", "The agent")
	}
	return q, nil
}

// refreshScan writes a scan's count of open findings again.
func (m *Module) refreshScan(ctx context.Context, id store.ID) {
	if id != "" {
		m.writeScanStatus(ctx, id, func(*ScanStatus) {})
	}
}

// audit records what someone did through the module's API.
func (m *Module) audit(ctx context.Context, svc *modules.Services, action string, scope store.Scope, summary string, err error) {
	if svc == nil || svc.Audit == nil {
		return
	}
	actor, aerr := api.Actor(ctx)
	if aerr != nil {
		return
	}
	r := events.AuditRecord{Actor: *actor, Action: action, Kind: Scan.Name(), Scope: scope, Outcome: events.OutcomeSuccess, Summary: summary}
	if err != nil {
		r.Outcome, r.Reason = events.OutcomeFailed, i18n.From(err).Message
	}
	if rerr := svc.Audit.Record(ctx, r); rerr != nil {
		m.log().Warn("recording an action in the audit log", "error", rerr)
	}
}
