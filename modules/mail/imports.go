package mail

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/mail/mailauth"
)

// importPath keeps an account's imports of Maildir folders to the
// account's own files: a Maildir anywhere else, on a data disk or in
// another account's directory, takes someone who may change the server's
// mail, as does a copy from a server on a private network.
func (m *Module) importPath(ctx context.Context, c *hooks.Context) error {
	if c.Change == nil || c.Change.Scope.Level != store.ScopeAccount {
		return nil
	}
	var spec ImportSpec
	if err := json.Unmarshal(c.Change.After, &spec); err != nil {
		return nil
	}
	if spec.Source == "imap" {
		// What is behind this server is the admins' to reach.
		if spec.IMAP.PrivateNetwork && !mayServer(ctx, c.Actor, "update") {
			return invalid([]i18n.FieldError{field("spec.imap.privateNetwork", "only the server's admins may copy from a private network")})
		}
		return nil
	}
	if spec.Source != "maildir" {
		return nil
	}
	rd := m.reader(ctx)
	if rd == nil {
		return nil
	}
	if acct, err := account.Kind.Get(ctx, rd, c.Change.Scope.ID); err == nil {
		if strings.HasPrefix(spec.Path+"/", system.AccountDir(acct.Spec.Slug)+"/") {
			return nil
		}
	}
	az, ok := auth.AuthorizerFrom(ctx)
	if !ok || c.Actor == nil || c.Actor.Type == auth.ActorSystem {
		return nil
	}
	if err := az.Authorize(ctx, c.Actor, auth.KindPermission(kindServer, "update"), auth.Target{Scope: store.ServerScope()}); err != nil {
		return invalid([]i18n.FieldError{field("spec.path", "use a directory in the account's own files")})
	}
	return nil
}

// Importing mail: a mail.import resource says where a mailbox's mail
// comes from, and each run copies what the mailbox lacks, as a job that
// reports every folder's progress. A new import starts its first run on
// its own; running it again catches up before a domain's MX moves here.

// JobImport is the job that copies mail for an import.
const JobImport = "mail.import"

type importArgs struct {
	Import store.ID `json:"import"`
}

type importReconciler struct{ m *Module }

func (r *importReconciler) Plan(ctx context.Context, obj *store.Object[ImportSpec, ImportStatus], req reconcile.Request) (reconcile.Plan, error) {
	return reconcile.Plan{}, nil
}

func (r *importReconciler) Apply(ctx context.Context, obj *store.Object[ImportSpec, ImportStatus], plan reconcile.Plan, ex reconcile.Executor) (ImportStatus, error) {
	st := obj.Status
	if _, err := run(ctx, obj.Generation, plan, ex, &st.Status); err != nil {
		return st, err
	}
	if obj.Deleted() {
		return st, nil
	}
	if st.Runs == 0 && st.Job == "" {
		job, err := r.m.startImport(ctx, obj.ID, obj.Scope, nil)
		if err != nil {
			return st, err
		}
		st.Job = job
		waiting(&st.Status, obj.Generation, "Copying", "Copying mail.")
	}
	return st, nil
}

// MergeStatus implements reconcile.StatusMerger. A reconcile owns the
// fields every status has and the job it starts; a run records the rest
// when it ends, which can be before the reconcile that queued it has
// stored its status. What the run recorded then stays, and the import is
// reconciled again from it.
func (r *importReconciler) MergeStatus(_ context.Context, stored *store.Resource, applied json.RawMessage) (json.RawMessage, bool, error) {
	if stored.Deleted() {
		return applied, false, nil
	}
	var got ImportStatus
	if err := json.Unmarshal(applied, &got); err != nil {
		return nil, false, err
	}
	cur, err := Import.Decode(stored)
	if err != nil {
		return nil, false, err
	}
	before, err := runFields(got)
	if err != nil {
		return nil, false, err
	}
	now, err := runFields(cur.Status)
	if err != nil {
		return nil, false, err
	}
	if bytes.Equal(before, now) {
		return applied, false, nil
	}
	out, err := json.Marshal(cur.Status)
	return out, true, err
}

// runFields are what an import's runs record of how the last one went.
func runFields(st ImportStatus) ([]byte, error) {
	st.Status, st.Job = store.Status{}, ""
	return json.Marshal(st)
}

// mergingImports is the imports' reconciler as the runner sees it, with its
// actions, whose status is merged into the one stored (see MergeStatus).
type mergingImports struct {
	reconcile.Reconciler
	r *importReconciler
}

func (w mergingImports) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	return w.r.PlanAction(ctx, req)
}

func (w mergingImports) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	return w.r.ApplyAction(ctx, req)
}

func (w mergingImports) MergeStatus(ctx context.Context, stored *store.Resource, applied json.RawMessage) (json.RawMessage, bool, error) {
	return w.r.MergeStatus(ctx, stored, applied)
}

// PlanAction refuses a run while one is copying already.
func (r *importReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	obj, err := Import.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	if r.m.importRunning(ctx, obj.Status.Job) {
		return reconcile.ActionPlan{}, ErrImportRunning.New()
	}
	return reconcile.ActionPlan{}, nil
}

// ApplyAction starts a run.
func (r *importReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	actor, _ := auth.ActorFrom(ctx)
	job, err := r.m.startImport(ctx, req.Resource.ID, req.Resource.Scope, actor)
	if err != nil {
		return nil, err
	}
	return ImportRunOutput{Job: job}, nil
}

func (m *Module) importRunning(ctx context.Context, id store.ID) bool {
	svc := m.services()
	if id == "" || svc == nil || svc.Jobs == nil {
		return false
	}
	j, err := svc.Jobs.Get(ctx, id)
	return err == nil && (j.State == jobs.StateQueued || j.State == jobs.StateRunning)
}

// startImport queues a run of an import.
func (m *Module) startImport(ctx context.Context, id store.ID, scope store.Scope, actor *auth.Actor) (store.ID, error) {
	svc := m.services()
	if svc == nil || svc.Jobs == nil {
		return "", ErrNoSeed.New()
	}
	if actor == nil {
		actor = auth.System("mail")
	}
	j, err := svc.Jobs.Enqueue(ctx, JobImport, importArgs{Import: id}, jobs.Options{Title: "Copy mail", Actor: actor, Scope: scope, Resource: id})
	if err != nil {
		return "", err
	}
	return j.ID, nil
}

// handleImport runs an import: over IMAP folder by folder, or from a
// Maildir, and records how it went in the import's status.
func (m *Module) handleImport(ctx context.Context, job *jobs.Job, args json.RawMessage, rep jobs.Reporter) (any, error) {
	var a importArgs
	if err := json.Unmarshal(args, &a); err != nil {
		return nil, err
	}
	svc := m.services()
	if svc == nil {
		return nil, ErrNoSeed.New()
	}
	imp, err := Import.Get(ctx, svc.Store, a.Import)
	if err != nil {
		return nil, err
	}
	mb, err := Mailbox.Get(ctx, svc.Store, imp.Spec.Mailbox)
	if err != nil {
		return nil, err
	}
	address := mb.Spec.Address
	opts := agent.CallOptions{Owner: imp.ID}
	var result Copy
	switch imp.Spec.Source {
	case "imap":
		src := mailauth.IMAPSource{
			Host: imp.Spec.IMAP.Host, Port: imp.Spec.IMAP.Port, Security: orDefault(imp.Spec.IMAP.Security, "tls"),
			Username: imp.Spec.IMAP.Username, Insecure: imp.Spec.IMAP.Insecure, Private: imp.Spec.IMAP.PrivateNetwork,
		}
		if src.Port == 0 {
			src.Port = 993
		}
		if imp.Spec.IMAP.Password != "" {
			pw, err := svc.Secrets.Get(ctx, secrets.Ref(imp.Spec.IMAP.Password))
			if err != nil {
				return nil, err
			}
			src.Password = string(pw)
		}
		rep.Progress(0, 1, "Listing the folders at "+src.Host)
		list, err := ListIMAP.Call(ctx, svc.Agent, CopyIMAPInput{Source: src}, opts)
		if err != nil {
			return nil, m.importFailed(ctx, imp, err)
		}
		var folders []mailauth.FolderCopy
		for _, f := range list.Folders {
			if len(imp.Spec.Folders) == 0 || contains(imp.Spec.Folders, f.Name) || contains(imp.Spec.Folders, f.Source) {
				folders = append(folders, f)
			}
		}
		for i, f := range folders {
			rep.Progress(int64(i), int64(len(folders)), "Copying "+f.Name)
			c, err := CopyIMAP.Call(ctx, svc.Agent, CopyIMAPInput{Address: address, Source: src, Folders: []string{f.Source}}, opts)
			if err != nil {
				return nil, m.importFailed(ctx, imp, err)
			}
			result.Copied += c.Copied
			result.Skipped += c.Skipped
			result.Folders = append(result.Folders, c.Folders...)
			rep.Log(slog.LevelInfo, "copied a folder", "folder", f.Name, "copied", c.Copied, "skipped", c.Skipped)
		}
		rep.Progress(int64(len(folders)), int64(len(folders)), "Done")
	case "maildir":
		rep.Progress(0, 1, "Importing "+imp.Spec.Path)
		c, err := ImportMaildir.Call(ctx, svc.Agent, ImportMaildirInput{Address: address, Path: imp.Spec.Path, Folders: imp.Spec.Folders}, opts)
		if err != nil {
			return nil, m.importFailed(ctx, imp, err)
		}
		result = c
		rep.Progress(1, 1, "Done")
	default:
		return nil, fmt.Errorf("import source %q", imp.Spec.Source)
	}
	if err := m.importStatus(ctx, imp.ID, func(st *ImportStatus) {
		st.Runs++
		st.LastRun = time.Now().UTC()
		st.Copied, st.Skipped, st.Job = result.Copied, result.Skipped, ""
		st.Folders = nil
		for _, f := range result.Folders {
			st.Folders = append(st.Folders, FolderInfo{Name: f.Name, Messages: f.Messages, Copied: f.Copied, Skipped: f.Skipped, Error: f.Error})
		}
		st.Phase, st.Message, st.Code, st.Params = store.PhaseReady, "", "", nil
	}); err != nil {
		return nil, err
	}
	_ = svc.Events.Publish(ctx, events.Event{
		Type: EventImportFinished, Severity: events.SeverityInfo, Subject: imp.ID, Kind: kindImport, Scope: imp.Scope,
		Message: fmt.Sprintf("Copied %d messages into %s; %d were there already.", result.Copied, address, result.Skipped),
		Data:    eventData(ImportFinishedData{Mailbox: address, Copied: result.Copied, Skipped: result.Skipped}),
	})
	return result, nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// importFailed records a failed run.
func (m *Module) importFailed(ctx context.Context, imp *store.Object[ImportSpec, ImportStatus], cause error) error {
	svc := m.services()
	_ = m.importStatus(ctx, imp.ID, func(st *ImportStatus) {
		st.Job = ""
		st.Phase, st.Message = store.PhaseFailed, cause.Error()
	})
	if svc != nil {
		_ = svc.Events.Publish(ctx, events.Event{
			Type: EventImportFailed, Severity: events.SeverityError, Subject: imp.ID, Kind: kindImport, Scope: imp.Scope,
			Message: "Copying mail failed: " + cause.Error(),
		})
	}
	return cause
}

// importStatus changes an import's status.
func (m *Module) importStatus(ctx context.Context, id store.ID, change func(*ImportStatus)) error {
	svc := m.services()
	return svc.Store.Write(context.WithoutCancel(ctx), store.WriteMeta{Actor: "system:mail"}, func(tx store.Tx) error {
		r, err := tx.Get(ctx, id)
		if err != nil {
			return err
		}
		obj, err := Import.Decode(r)
		if err != nil {
			return err
		}
		change(&obj.Status)
		data, err := json.Marshal(obj.Status)
		if err != nil {
			return err
		}
		return tx.UpdateStatus(ctx, id, data)
	})
}
