package backups

import (
	"context"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// An account's people look after its backups themselves: they back it up
// now, as often as its plan allows, restore what they choose from its
// restore points, or the whole account from one of its backups, download
// an archive of it and import one.

type backUpAccountInput struct {
	Account store.ID `path:"account" doc:"The account"`
	api.KeyedParams
}

// AccountBackup is what backing an account up now started.
type AccountBackup struct {
	// Jobs are the backups started, one for each policy that takes the
	// account.
	Jobs []store.ID `json:"jobs" doc:"The backups started, one for each policy that takes the account; follow them as jobs"`
}

// AccountBackupOutput answers backing an account up now: 200 for a dry
// run, and 202 once the backups started.
type AccountBackupOutput struct {
	Status int
	Body   AccountBackup
}

type restoreAccountInput struct {
	Account store.ID `path:"account" doc:"The account"`
	api.ChangeParams
	Body AccountRestore
}

// accountOf reads an account the signed-in actor may read, as an account
// that doesn't exist for them.
func accountOf(ctx context.Context, svc *modules.Services, id store.ID) (*store.Object[account.AccountSpec, account.AccountStatus], error) {
	acct, err := account.Kind.Get(ctx, svc.Store, id)
	if err != nil {
		return nil, err
	}
	if err := api.AuthorizeRead(ctx, svc.Authorizer, acct.Meta); err != nil {
		return nil, err
	}
	return acct, nil
}

func (m *Module) registerAccounts(a huma.API, svc *modules.Services) {
	op := huma.Operation{
		OperationID: "backUpBackupsAccount", Method: http.MethodPost, Path: api.Prefix + "/backups/accounts/{account}/backup", Tags: []string{apiTag},
		Security: api.Protected,
		Summary:  "Back an account up now",
		Description: "Starts a backup of an account now, with each policy that takes it, to the policies' destinations, beside the scheduled ones. " +
			"An account on a hosting plan whose backup policy takes no backups can't be backed up. It answers with the backups' jobs. " +
			"A dry run checks that a policy takes the account and its plan allows it, and starts nothing.",
		Responses: api.ChangeResponses(a, reflect.TypeFor[AccountBackup](),
			"No jobs, once it was checked that the account can be backed up now, for a dry run",
			"The backups started, one for each policy that takes the account"),
	}
	api.Describe(&op, api.Info{Kind: Policy.Name(), Operation: "back-up-account", Permission: string(PermAccountBackup), Risk: store.RiskLow, DryRun: true})
	huma.Register(a, op, func(ctx context.Context, in *backUpAccountInput) (*AccountBackupOutput, error) {
		acct, err := accountOf(ctx, svc, in.Account)
		if err != nil {
			return nil, err
		}
		scope := store.AccountScope(acct.ID)
		if err := api.Authorize(ctx, svc.Authorizer, PermAccountBackup, auth.Target{Scope: scope}); err != nil {
			return nil, err
		}
		return api.Keyed(ctx, "backUpBackupsAccount", in.KeyedParams, func() (*AccountBackupOutput, error) {
			started, err := m.backUpAccount(ctx, svc, scope, in.DryRun)
			if err != nil {
				return nil, err
			}
			return &AccountBackupOutput{Status: answerStatus(in.DryRun), Body: AccountBackup{Jobs: started}}, nil
		})
	})

	restoreCreate := auth.KindPermission(Restore.Name(), "create")
	op = huma.Operation{
		OperationID: "restoreBackupsAccount", Method: http.MethodPost, Path: api.Prefix + "/backups/accounts/{account}/restore", Tags: []string{apiTag},
		Security: api.Protected,
		Summary:  "Restore a whole account from a backup",
		Description: "Restores an account as one of its backups has it, in one change: the resources deleted since are made again from the settings " +
			"the backup kept, by the modules that keep them, those still there get back the settings their modules put back, such as a zone's records, " +
			"and every resource's data is put back. What is there now is snapshotted first, so the " +
			"restore can be put back too.",
		Responses: api.ChangeSetResponses(a, "The restore, applied; its job puts the data back"),
	}
	api.Describe(&op, api.Info{Kind: Restore.Name(), Operation: "restore-account", Permission: string(restoreCreate), Risk: store.RiskHigh, DryRun: true,
		Reversible: true})
	huma.Register(a, op, func(ctx context.Context, in *restoreAccountInput) (*api.ChangeSetOutput, error) {
		acct, err := accountOf(ctx, svc, in.Account)
		if err != nil {
			return nil, err
		}
		scope := store.AccountScope(acct.ID)
		if err := api.Authorize(ctx, svc.Authorizer, restoreCreate, auth.Target{Scope: scope}); err != nil {
			return nil, err
		}
		return api.SubmitFunc(ctx, svc.Pipeline, in.ChangeParams, func() (changeset.Request, error) {
			if _, err := m.readablePoint(ctx, svc, in.Body.Point); err != nil {
				return changeset.Request{}, err
			}
			return m.accountRestoreRequest(ctx, svc, scope, in.Body)
		})
	})
}

// backUpAccount starts a backup of an account with each policy that takes
// it, as often as the account's plan allows, or checks it would on a dry
// run. A plan that backs an account up daily lets its people ask for one
// backup a day besides, and so on; whoever runs the server isn't held to
// it.
func (m *Module) backUpAccount(ctx context.Context, svc *modules.Services, scope store.Scope, dryRun bool) ([]store.ID, error) {
	var plan *capabilities.AccountPlan
	if plans, err := capabilities.Plans.Get(svc.Capabilities); err == nil {
		p, has, err := plans.Plan(ctx, svc.Store, scope.ID)
		if err != nil {
			return nil, err
		}
		if has && p.Backups.Frequency == capabilities.BackupNone {
			return nil, p.NotInPlan(featureBackups)
		}
		if has && !serverAdmin(ctx, svc) {
			plan = &p
		}
	}
	data, err := capabilities.Data.Get(svc.Capabilities)
	if err != nil {
		return nil, err
	}
	policies, err := listAll(ctx, svc.Store, Policy.Name(), nil)
	if err != nil {
		return nil, err
	}
	type due struct {
		pol  *store.Object[PolicySpec, PolicyStatus]
		freq string
	}
	var runs []due
	for _, res := range policies {
		pol, err := Policy.Decode(res)
		if err != nil || pol.Deleted() || pol.Spec.Paused {
			continue
		}
		work, err := newResolver(svc, data).resolve(ctx, pol.Spec.Target)
		if err != nil {
			return nil, err
		}
		i := slices.IndexFunc(work, func(w scopeWork) bool { return w.Scope == scope })
		if i < 0 {
			continue
		}
		freq := pol.Spec.Frequency
		if p, ok := m.planPolicies(ctx, svc, pol, work[i:i+1])[scope]; ok {
			if p.Frequency == capabilities.BackupNone {
				continue
			}
			freq = p.Frequency
		}
		runs = append(runs, due{pol, freq})
	}
	if len(runs) == 0 {
		return nil, ErrNoPolicy.New()
	}
	if plan != nil {
		every := frequencyEvery(plan.Backups.Frequency)
		var pols []store.ID
		for _, r := range runs {
			pols = append(pols, r.pol.ID)
		}
		last, err := m.lastAskedFor(ctx, scope, pols, m.clock().Add(-every))
		if err != nil {
			return nil, err
		}
		if !last.IsZero() {
			return nil, ErrTooSoon.New("plan", plan.Name, "frequency", plan.Backups.Frequency,
				"last", last.UTC().Format(whenFormat), "next", last.Add(every).UTC().Format(whenFormat))
		}
	}
	started := []store.ID{}
	if dryRun {
		return started, nil
	}
	actor, _ := api.Actor(ctx)
	for _, r := range runs {
		job, err := m.enqueueRunOf(ctx, svc, r.pol, r.freq, true, actor, []store.Scope{scope})
		if err != nil {
			return started, err
		}
		started = append(started, job.ID)
	}
	return started, nil
}

// whenFormat writes times in messages people read in any language.
const whenFormat = "2006-01-02 15:04 UTC"

// frequencyEvery is how long a plan's backup frequency waits between
// backups.
func frequencyEvery(freq string) time.Duration {
	switch freq {
	case capabilities.BackupHourly:
		return time.Hour
	case capabilities.BackupWeekly:
		return 7 * 24 * time.Hour
	}
	return 24 * time.Hour
}

// lastAskedFor is when someone last asked for a backup of the account
// that backed something up, with any of the policies, after a time, or
// zero when nobody did.
func (m *Module) lastAskedFor(ctx context.Context, scope store.Scope, policies []store.ID, since time.Time) (time.Time, error) {
	var last time.Time
	for _, pol := range policies {
		cursor := ""
		for {
			page, next, err := m.records().Runs(ctx, pol, 100, cursor)
			if err != nil {
				return time.Time{}, err
			}
			old := false
			for _, rec := range page {
				if !rec.Started.After(since) {
					old = true
					break
				}
				if rec.Manual && rec.Outcome != OutcomeFailed && rec.Outcome != OutcomeHeld && slices.Contains(rec.Scopes, scope) && rec.Started.After(last) {
					last = rec.Started
				}
			}
			if old || next == "" {
				break
			}
			cursor = next
		}
	}
	return last, nil
}

type archiveInput struct {
	ID store.ID `path:"id" doc:"The archive"`
}

type importInput struct {
	OwnerParam
	api.ChangeParams
	Body ImportRequest
}

// ImportResult is an archive's import: the change that makes its
// resources, what was left out and what comes over otherwise.
type ImportResult struct {
	ChangeSet *changeset.ChangeSet `json:"changeSet" doc:"The change that makes the archive's resources"`
	// Job puts the data in place once the change applied. A preview has
	// none: its job starts once it is applied.
	Job     store.ID                   `json:"job,omitempty" doc:"The job that puts the archive's data in place once the change applied; a preview's starts once it is applied"`
	Skipped []capabilities.SkippedItem `json:"skipped,omitempty" doc:"What of the archive wasn't imported, with why"`
	Notes   []capabilities.ItemNote    `json:"notes,omitempty" doc:"What of the archive comes over otherwise than it has it, with why"`
}

// ImportOutput answers an archive's import.
type ImportOutput struct {
	Status int
	Body   ImportResult
}

func (m *Module) registerArchives(a huma.API, svc *modules.Services) {
	op := huma.Operation{
		OperationID: "downloadBackupsArchive", Method: http.MethodGet, Path: api.Prefix + "/backups/archives/{id}/download", Tags: []string{apiTag},
		Security: api.Protected,
		Summary:  "Download an account archive",
		Description: "Sends an account archive that was made, as a zstd-compressed tar: its manifest.json, the files of its data and its secrets as " +
			"the archive keeps them. Any Racksail server imports it.",
		Responses: map[string]*huma.Response{"200": {Description: "The archive, as a .tar.zst file", Content: map[string]*huma.MediaType{
			"application/zstd": {Schema: &huma.Schema{Type: "string", Format: "binary"}},
		}}},
	}
	api.Describe(&op, api.Info{Kind: Archive.Name(), Operation: "download", Permission: string(auth.KindPermission(Archive.Name(), "read")), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *archiveInput) (*huma.StreamResponse, error) {
		arc, err := Archive.Get(ctx, svc.Store, in.ID)
		if err != nil {
			return nil, err
		}
		if err := api.AuthorizeRead(ctx, svc.Authorizer, arc.Meta); err != nil {
			return nil, err
		}
		made := factsOr(ctx, m.records(), arc.ID, archiveFactsOf(arc.Status))
		if made.State != StateDone || arc.Deleted() {
			return nil, ErrNotReady.New()
		}
		streamer, ok := svc.Agent.(agent.Streamer)
		if !ok {
			return nil, i18n.ErrUnavailable.New("what", "Downloads")
		}
		name := "archive-" + idPart(arc.ID) + ".tar.zst"
		if acct, err := account.Kind.Get(ctx, svc.Store, arc.Scope.ID); err == nil {
			name = acct.Spec.Slug + "-" + made.Made.Format("20060102-150405") + ".tar.zst"
		}
		return &huma.StreamResponse{Body: func(hc huma.Context) {
			hc.SetHeader("Content-Type", "application/zstd")
			hc.SetHeader("Content-Disposition", `attachment; filename="`+name+`"`)
			if made.SizeBytes > 0 {
				hc.SetHeader("Content-Length", strconv.FormatInt(made.SizeBytes, 10))
			}
			w := hc.BodyWriter()
			if err := streamer.Download(hc.Context(), archiveFile(arc.ID), w); err != nil && svc.Log != nil {
				svc.Log.Warn("sending an archive", "archive", arc.ID, "error", err)
			}
		}}, nil
	})

	op = huma.Operation{
		OperationID: "importBackupsArchive", Method: http.MethodPost, Path: api.Prefix + "/backups/imports", Tags: []string{apiTag}, Security: api.Protected,
		Summary: "Import an account archive",
		Description: "Imports an account archive, from Racksail or a migration, that is on the server, such as one uploaded into the account's files: " +
			"its manifest and every file are checked, each module makes again the things it keeps, as one change, and a job then puts their data in " +
			"place. Secrets encrypted to a key other than the backup key open with the age identity given, which isn't kept. A preview applied " +
			"later by its ID starts the job then, and a retry with the same Idempotency-Key answers with the same change, job and skipped items.",
		Responses: api.ChangeResponses(a, typeOfImportResult, "What the import would make, without making it", "The import, applied; its job puts the data in place"),
	}
	api.Describe(&op, api.Info{Kind: Archive.Name(), Operation: "import", Permission: string(auth.KindPermission(Archive.Name(), "create")), Risk: store.RiskMedium,
		DryRun: true, Reversible: true})
	huma.Register(a, op, func(ctx context.Context, in *importInput) (*ImportOutput, error) {
		scope, err := in.scope()
		if err != nil {
			return nil, err
		}
		if scope.Level != store.ScopeAccount {
			return nil, i18n.Invalid(i18n.Field("query.owner", i18n.ErrBadValue, "reason", "an archive is imported into an account: use account:<id>"))
		}
		if _, err := accountOf(ctx, svc, scope.ID); err != nil {
			return nil, err
		}
		if err := api.Authorize(ctx, svc.Authorizer, auth.KindPermission(Archive.Name(), "create"), auth.Target{Scope: scope}); err != nil {
			return nil, err
		}
		if earlier, err := api.Replayed(ctx, svc.Pipeline, in.ChangeParams); earlier != nil || err != nil {
			if err != nil {
				return nil, err
			}
			return m.replayImport(ctx, svc, earlier.Body, earlier.Status)
		}
		plan, err := m.planImport(ctx, svc, scope, in.Body)
		if err != nil {
			return nil, err
		}
		// The import is kept before its change set is submitted, so its job
		// starts however that change set comes to be applied.
		actor, _ := api.Actor(ctx)
		imp := newImportRecord(plan, scope, in.Body.Path, actor, m.clock())
		rec := m.records()
		if err := rec.PutImport(ctx, imp); err != nil {
			return nil, err
		}
		submitted, err := api.Submit(ctx, svc.Pipeline, in.ChangeParams, plan.Request)
		if err != nil {
			if dropErr := rec.DropImport(context.WithoutCancel(ctx), imp.ID); dropErr != nil && svc.Log != nil {
				svc.Log.Warn("backups: forgetting an import that wasn't made", "import", imp.ID, "error", dropErr)
			}
			return nil, err
		}
		out := &ImportOutput{Status: submitted.Status}
		out.Body.ChangeSet, out.Body.Skipped, out.Body.Notes = submitted.Body, plan.Skipped, plan.Notes
		if in.DryRun {
			// Its job starts once the preview is applied, by its ID.
			if _, err := rec.UpdateImport(ctx, imp.ID, func(_ context.Context, kept *importRecord) error {
				kept.ChangeSet = submitted.Body.ID
				return nil
			}); err != nil {
				return nil, err
			}
			return out, nil
		}
		started, err := m.startImport(ctx, svc, imp.ID, submitted.Body.ID, actor)
		if err != nil {
			return nil, err
		}
		out.Body.Job = started.Job
		return out, nil
	})
}

// typeOfImportResult documents what an import answers with.
var typeOfImportResult = reflect.TypeFor[ImportResult]()
