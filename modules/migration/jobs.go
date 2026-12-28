package migration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/migration/htaccess"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

// The jobs migrations run, by the work they do.
const (
	JobScan     = "migration.scan"
	JobSync     = "migration.sync"
	JobLoad     = "migration.load"
	JobPrepare  = "migration.prepare_cutover"
	JobCutover  = "migration.cutover"
	JobCatchUp  = "migration.catch_up"
	JobFinish   = "migration.finish"
	JobRollback = "migration.rollback"
)

// jobOf is the job of each action.
var jobOf = map[string]string{
	ActionScan: JobScan, ActionSync: JobSync, ActionPrepareCutover: JobPrepare, ActionCutover: JobCutover,
	ActionCatchUp: JobCatchUp, ActionFinish: JobFinish, ActionRollback: JobRollback,
}

// ErrTransferMethod is a copy by a method this server's migrations can't
// make, which an add-on's importer may answer with.
var ErrTransferMethod = i18n.Define("migration.transfer_method", http.StatusUnprocessableEntity,
	"The source copies {item} by {method}, which this server doesn't copy by: it copies by {methods}, and by what a source copies itself.")

// jobArgs are what every migration job takes.
type jobArgs struct {
	Migration store.ID        `json:"migration"`
	Input     json.RawMessage `json:"input,omitempty"`
}

// loadArgs are what a load job takes.
type loadArgs struct {
	Migration store.ID `json:"migration"`
	ChangeSet store.ID `json:"changeSet"`
	// Modules keeps the load to the steps of these modules, as a mail
	// catch-up does; every module's when empty.
	Modules []string `json:"modules,omitempty"`
}

// handleJobs registers the module's jobs on the panel's queue, once.
func (m *Module) handleJobs(svc *modules.Services) error {
	if svc == nil || svc.Jobs == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.handled[svc.Jobs] {
		return nil
	}
	if m.handled == nil {
		m.handled = map[jobs.Queue]bool{}
	}
	ended := func(ctx context.Context, j *jobs.Job) { m.jobEnded(ctx, j) }
	types := []jobs.Type{
		{Name: JobScan, Timeout: 2 * time.Hour, Run: m.runScan, Ended: ended},
		// Copies take as long as the data is large, and copying again
		// only brings what changed, so a restart starts over safely.
		{Name: JobSync, Timeout: 72 * time.Hour, Resume: true, Run: m.runSync, Ended: ended},
		{Name: JobLoad, Timeout: 72 * time.Hour, Run: m.runLoad, Ended: ended},
		{Name: JobPrepare, Timeout: time.Hour, Run: m.runPrepare, Ended: ended},
		{Name: JobCutover, Timeout: 72 * time.Hour, Run: m.runCutover, Ended: ended},
		{Name: JobCatchUp, Timeout: 24 * time.Hour, Resume: true, Run: m.runCatchUp, Ended: ended},
		{Name: JobFinish, Timeout: time.Hour, Resume: true, Run: m.runFinish, Ended: ended},
		{Name: JobRollback, Timeout: 6 * time.Hour, Run: m.runRollback, Ended: ended},
	}
	for _, t := range types {
		if err := svc.Jobs.Handle(t); err != nil {
			return err
		}
	}
	m.handled[svc.Jobs] = true
	return nil
}

// startJob queues the job of an action and marks the migration busy with
// it.
func (m *Module) startJob(ctx context.Context, id store.ID, action string, input json.RawMessage, actor *auth.Actor) (store.ID, error) {
	svc := m.services()
	if svc == nil || svc.Jobs == nil {
		return "", errors.New("the migration module hasn't started")
	}
	if err := m.handleJobs(svc); err != nil {
		return "", err
	}
	typ, ok := jobOf[action]
	if !ok {
		return "", fmt.Errorf("a migration has no action %q", action)
	}
	if actor == nil {
		actor = auth.System(ID)
	}
	title := map[string]string{
		JobScan: "Scan the source", JobSync: "Copy the source's data", JobPrepare: "Lower the domains' TTLs",
		JobCutover: "Switch to this server", JobCatchUp: "Catch up mail", JobFinish: "Finish the migration", JobRollback: "Roll the migration back",
	}[typ]
	j, err := svc.Jobs.Enqueue(ctx, typ, jobArgs{Migration: id, Input: input}, jobs.Options{Title: title, Actor: actor, Scope: store.ServerScope(), Resource: id})
	if err != nil {
		return "", err
	}
	if err := m.setStatus(ctx, id, func(st *MigrationStatus) { st.Job, st.Work, st.Failed = j.ID, action, "" }); err != nil {
		return j.ID, err
	}
	// A job that ends at once, as a scan of half an upload does, may have
	// recorded its end before the migration was marked busy with it, which
	// undid that; it is recorded again.
	if now, err := svc.Jobs.Get(ctx, j.ID); err == nil && now.State.Done() {
		_, _, err := m.recordEnd(ctx, now)
		return j.ID, err
	}
	return j.ID, nil
}

// jobEnded clears the migration's job once it ended, records why it
// failed and says so.
func (m *Module) jobEnded(ctx context.Context, j *jobs.Job) {
	id, failed, err := m.recordEnd(ctx, j)
	if id == "" {
		return
	}
	if err != nil && !store.ErrNotFound.Is(err) {
		m.log().Warn("recording how a migration's job ended", "job", j.ID, "err", err)
	}
	if failed != "" {
		m.publish(ctx, id, EventJobFailed, events.SeverityError, "A migration's job failed: "+failed, JobFailedData{Job: j.ID, Work: j.Type, Error: failed})
	}
	if svc := m.services(); svc != nil && svc.Modules != nil {
		svc.Modules.Enqueue(id, "a migration job ended")
	}
}

// recordEnd clears the migration's job once it ended and records why it
// failed, if it did, which it returns with the migration's ID.
func (m *Module) recordEnd(ctx context.Context, j *jobs.Job) (store.ID, string, error) {
	if j.Resource == "" {
		return "", "", nil
	}
	var args struct {
		Migration store.ID `json:"migration"`
	}
	_ = json.Unmarshal(j.Args, &args)
	var load loadArgs
	if j.Type == JobLoad {
		_ = json.Unmarshal(j.Args, &load)
	}
	id := args.Migration
	if id == "" {
		id = j.Resource
	}
	failed := ""
	if j.State == jobs.StateFailed || j.State == jobs.StateCanceled {
		failed = "The job stopped."
		if j.Error != nil && j.Error.Message != "" {
			failed = j.Error.Message
		}
	}
	err := m.setStatus(ctx, id, func(st *MigrationStatus) {
		if st.Job == j.ID {
			st.Job, st.Work = "", ""
		}
		if failed != "" {
			st.Failed = failed
			// One canceled, or cut short as the panel stopped, couldn't say
			// so itself.
			if rec := importRecord(st, load.ChangeSet); rec != nil && rec.State == "loading" && len(load.Modules) == 0 {
				rec.State, rec.Error = "failed", failed
			}
		}
	})
	return id, failed, err
}

// migrationOf reads the migration a job works on.
func (m *Module) migrationOf(ctx context.Context, raw json.RawMessage) (*store.Object[MigrationSpec, MigrationStatus], jobArgs, error) {
	var args jobArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, args, err
	}
	mig, err := Migration.Get(ctx, m.services().Store, args.Migration)
	return mig, args, err
}

func (m *Module) runScan(ctx context.Context, job *jobs.Job, raw json.RawMessage, rep jobs.Reporter) (any, error) {
	mig, _, err := m.migrationOf(ctx, raw)
	if err != nil {
		return nil, err
	}
	rep.Progress(0, 3, "Connecting to the source")
	o, err := m.open(ctx, mig)
	if err != nil {
		return nil, err
	}
	var disc *source.Discovery
	if d, ok := o.inner.(source.Discoverer); ok {
		rep.Progress(1, 3, "Looking for sites and databases")
		if disc, err = d.Discover(ctx); err != nil {
			return nil, err
		}
	}
	rep.Progress(2, 3, "Reading what the source holds")
	inv, err := o.importer.Scan(ctx)
	if err != nil {
		return nil, err
	}
	found, err := m.foundBy(ctx, o, inv)
	if err != nil {
		return nil, err
	}
	summary := ScanData{Accounts: len(inv.Accounts), Warnings: len(inv.Warnings)}
	err = m.setStatus(ctx, mig.ID, func(st *MigrationStatus) {
		found.keep(st)
		st.Discovery = disc
		o.keepOpened(st)
		if st.Stage == "" || st.Stage == StageNew || st.Stage == StageRolledBack {
			st.Stage = StageScanned
		}
	})
	if err != nil {
		return nil, err
	}
	rep.Progress(3, 3, "Done")
	m.publish(ctx, mig.ID, EventScanCompleted, events.SeverityInfo,
		fmt.Sprintf("Read %s from %s.", countWords(len(inv.Accounts), len(inv.Items)), mig.Spec.Name), summary)
	return summary, nil
}

// countWords counts what a source has or an import brings: its accounts,
// or the items of a home server, which has none.
func countWords(accounts, items int) string {
	n, what := accounts, "accounts"
	if accounts == 0 && items > 0 {
		n, what = items, "items"
	}
	if n == 1 {
		what = strings.TrimSuffix(what, "s")
	}
	return strconv.Itoa(n) + " " + what
}

// found is what a scan found of a source, and what it makes of it.
type found struct {
	inv         *hooks.ImportInventory
	reports     map[string]htaccess.Result
	unsupported []UnsupportedTransfer
	software    []string
	plan        *Plan
	at          time.Time
}

// keep records what a scan found in a migration's status.
func (f *found) keep(st *MigrationStatus) {
	st.Inventory, st.Htaccess, st.ScannedAt, st.Plan = f.inv, f.reports, f.at, f.plan
	st.Unsupported, st.Software = f.unsupported, f.software
}

// foundBy works out what an opened source's inventory comes to: what
// can't be copied, which is known now, from how the source would copy each
// item, so the plan says so before anything is, and the plan.
func (m *Module) foundBy(ctx context.Context, o *opened, inv *hooks.ImportInventory) (*found, error) {
	f := &found{inv: inv}
	if h, ok := o.inner.(source.HtaccessReporter); ok {
		f.reports = h.Htaccess()
		addPasswordData(inv, f.reports)
	}
	o.mig.Status.Inventory = inv
	var err error
	if f.unsupported, f.software, err = o.unsupportedOf(ctx, inv); err != nil {
		return nil, err
	}
	f.at = time.Now().UTC()
	// The plan reads the store, so it is worked out before the status is
	// written, from the status the scan leaves.
	cur := *o.mig
	cur.Status.Inventory, cur.Status.Htaccess, cur.Status.Unsupported = inv, f.reports, f.unsupported
	if f.plan, err = computePlan(ctx, m.services().Store, m.services().Capabilities, &cur); err != nil {
		return nil, err
	}
	return f, nil
}

// withData keeps the items that have data to copy.
func withData(items []capabilities.ArchiveItem) []capabilities.ArchiveItem {
	var out []capabilities.ArchiveItem
	for _, it := range items {
		if len(it.Data) > 0 {
			out = append(out, it)
		}
	}
	return out
}

// copyAll copies what transfers say into the staging directory, from the
// source's pools taken in already but for those unmounted says why, item by
// item, and records how each went; a copy that fails doesn't stop the
// others. The archives downloads keep come first, then those the source
// copies itself, which may read them, then the archive transfers, archive
// by archive and those of one archive in one pass over it, then the rest.
func (m *Module) copyAll(ctx context.Context, o *opened, c chosen, transfers []hooks.ImportTransfer, unmounted map[string]error, rep jobs.Reporter) ([]TransferState, int) {
	mig := o.mig
	items := map[string]capabilities.ArchiveItem{}
	for _, it := range c.allItems() {
		items[it.Key] = it
	}
	copier, _ := o.inner.(source.Copier)
	ownCopy := func(t hooks.ImportTransfer) bool { return copier != nil && copier.Copies(t) }
	keeper, _ := o.inner.(source.OwnerKeeper)
	keepsOwners := func(t hooks.ImportTransfer) bool { return keeper != nil && keeper.KeepsOwners(t) }
	dests := make([]copyDest, len(transfers))
	states := make([]TransferState, len(transfers))
	for i, t := range transfers {
		if t.KeepsArchive() {
			dests[i].path = keptPath(o, t)
			continue
		}
		it := items[t.Item]
		d, _ := it.DataNamed(t.Data)
		acct := c.accountOf(t.Item)
		dests[i].path, dests[i].dir = dataPath(mig.ID, acct, t.Item, d)
		dests[i].decompress = t.Method == hooks.TransferArchive && !dests[i].dir && textData(d.Format)
		states[i] = TransferState{Item: t.Item, Data: t.Data, Method: string(t.Method), Account: acct}
	}
	set := archiveSet{open: map[string]*remote.Archive{}, errs: map[string]error{}}
	if o.env.Archive != nil {
		set.open[""] = o.env.Archive
	}
	target := func(i int) source.CopyTarget {
		return source.CopyTarget{
			Dest: dests[i].path, Directory: dests[i].dir, MaxBytes: o.room(ctx), BandwidthKiB: mig.Spec.BandwidthKiB, Archive: set.get,
			Open: func(ctx context.Context, p string) (*remote.Archive, error) {
				return remote.OpenArchive(ctx, m.services().Agent, mig.ID, p)
			},
			Write: func(ctx context.Context, data []byte) error {
				return remote.WriteFile(ctx, m.services().Agent, mig.ID, dests[i].path, data)
			},
		}
	}
	// The archives downloads keep, then those the source copies itself,
	// before anything is taken out of them. The source's own may read a
	// download's, so every download is had first, whatever the order the
	// source gave its transfers in.
	keptPass := func(t hooks.ImportTransfer) int {
		switch {
		case !t.KeepsArchive():
			return -1
		case t.Method == hooks.TransferDownload:
			return 0
		case ownCopy(t):
			return 1
		}
		return -1
	}
	for pass := range 2 {
		for i, t := range transfers {
			if keptPass(t) != pass {
				continue
			}
			rep.Progress(0, int64(len(transfers)), "Fetching "+t.ID)
			var err error
			if ownCopy(t) {
				_, err = copier.Copy(ctx, t, target(i))
			} else {
				_, err = o.fetch(ctx, *t.HTTP, dests[i].path)
			}
			if err == nil {
				set.open[t.ID], err = remote.OpenArchive(ctx, m.services().Agent, mig.ID, dests[i].path)
			}
			if err != nil {
				set.errs[t.ID] = err
				rep.Log(slog.LevelWarn, "an archive couldn't be had", "archive", t.ID, "err", err)
			}
		}
	}
	done := m.copyArchives(ctx, o, transfers, dests, states, set, ownCopy, rep)
	var own []netip.Addr
	var out []TransferState
	failed := 0
	for i, t := range transfers {
		if err := jobs.Stopped(ctx); err != nil {
			break
		}
		if t.KeepsArchive() {
			continue
		}
		it := items[t.Item]
		dest, dir := dests[i].path, dests[i].dir
		st := &states[i]
		rep.Progress(int64(i), int64(len(transfers)), "Copying "+midSentence(it.Title))
		var err error
		switch {
		case done[i]:
			// Taken out of its archive with the others of that archive.
		case ownCopy(t):
			var stats source.CopyStats
			stats, err = copier.Copy(ctx, t, target(i))
			st.SizeBytes, st.Files, st.Copied = stats.Bytes, stats.Files, stats.Files
		case t.Method == hooks.TransferRsync:
			var s *remote.Session
			if s, err = o.dial(ctx, t.SSH); err == nil {
				var stats remote.PullStats
				var as string
				if isPasswordData(t.Data) {
					stats, as, err = pullPasswordFile(ctx, s, mig, t, dest, o.room(ctx))
				} else if as, err = readAs(s, t, it.Title); err == nil {
					// rsync writes as the migration's user, whom the owners
					// the last copy kept would keep out.
					if keepsOwners(t) {
						_, err = remote.Reclaim(ctx, m.services().Agent, mig.ID, dest)
					}
					if err == nil {
						stats, err = s.Pull(ctx, as, t.Path, dest, dir, t.Exclude, mig.Spec.BandwidthKiB, o.room(ctx))
					}
					if err == nil && keepsOwners(t) {
						var owners remote.OwnersStats
						owners, err = s.KeepOwners(ctx, t.Path, dest)
						keptOwners(st, owners, rep)
					}
				}
				if as == "" {
					as = t.As
				}
				st.SizeBytes, st.Files, st.Copied = stats.Bytes, stats.Files, stats.Transferred
				st.ReadAs, st.Unreadable = as, stats.Unreadable
				if stats.Unreadable > 0 {
					rep.Log(slog.LevelWarn, "files the copy couldn't read stayed behind", "item", t.Item, "data", t.Data, "as", as,
						"files", stats.Unreadable, "first", stats.Skipped)
				}
			}
		case t.Method == hooks.TransferDump:
			var s *remote.Session
			if s, err = o.dial(ctx, t.SSH); err == nil {
				st.SizeBytes, err = s.Dump(ctx, t.Command, dest, mig.Spec.BandwidthKiB)
				st.Files, st.Copied = 1, 1
			}
		case t.Method == hooks.TransferIMAP:
			if own == nil {
				own, err = remote.OwnAddresses(ctx, m.services().Agent)
			}
			if err == nil {
				var n int
				n, err = m.pullMail(ctx, mig, t, dest, own)
				st.Files, st.Copied = int64(n), int64(n)
			}
		case t.Method == hooks.TransferDownload:
			var stats remote.FetchStats
			if stats, err = o.fetch(ctx, *t.HTTP, dest); err == nil {
				st.SizeBytes, st.Files = stats.SizeBytes, 1
				if stats.Fetched {
					st.Copied = 1
				}
			}
		case (t.Method == hooks.TransferMounted || t.Method == hooks.TransferAdopt) && unmounted[placeOf(t)] != nil:
			err = unmounted[placeOf(t)]
		case t.Method == hooks.TransferMounted:
			var stats remote.CopyStats
			if stats, err = m.copyMounted(ctx, o, t, dests[i]); err == nil {
				st.SizeBytes, st.Files, st.Copied = stats.Bytes, stats.Files, stats.Copied
				// The agent copies as root, so a copy again needs nothing
				// given back first.
				if keepsOwners(t) {
					var owners remote.OwnersStats
					owners, err = m.keepMountedOwners(ctx, o, t, dests[i])
					keptOwners(st, owners, rep)
				}
			}
		case t.Method == hooks.TransferAdopt:
			// The data stays where it is; the import reads it in place.
			st.InPlace, err = m.checkAdopted(ctx, o, t)
		default:
			err = ErrTransferMethod.New("item", it.Title, "method", string(t.Method), "methods", methodNames())
		}
		st.SyncedAt = time.Now().UTC()
		if err == nil && st.Error != "" {
			err = errors.New(st.Error)
		}
		if err != nil {
			failed++
			st.Error = err.Error()
			rep.Log(slog.LevelWarn, "a copy failed", "item", t.Item, "data", t.Data, "err", err)
		} else {
			rep.Log(slog.LevelInfo, "copied", "item", t.Item, "data", t.Data, "bytes", st.SizeBytes)
		}
		out = append(out, *st)
	}
	m.dropNested(ctx, o, transfers)
	return out, failed
}

// ErrReadAs says a copy reads as a user of the source that the migration
// doesn't sign in as, and can't read as, signing in as another than root.
var ErrReadAs = i18n.Define("migration.read_as", http.StatusUnprocessableEntity,
	"{item} is read as {user} on the old server, so that it brings nothing {user} couldn't read there, and the migration signs in as {login}. Sign in as root, or as {user}.")

// readAs is the user a copy reads as through runuser: none when the
// session signs in as the transfer's user already, and an error when it
// signs in as another user than root, which can't read as anyone else.
// Reading as the login instead could bring what the transfer's user had a
// link lead to, of the login's.
func readAs(s *remote.Session, t hooks.ImportTransfer, title string) (string, error) {
	switch {
	case t.As == "" || t.As == s.User():
		return "", nil
	case s.User() == "root":
		return t.As, nil
	}
	return "", ErrReadAs.New("item", title, "user", t.As, "login", s.User())
}

// pullMail copies a mailbox from an IMAP server into dest.
func (m *Module) pullMail(ctx context.Context, mig *store.Object[MigrationSpec, MigrationStatus], t hooks.ImportTransfer, dest string, own []netip.Addr) (int, error) {
	password, err := m.imapPassword(ctx, mig, t.IMAP)
	if err != nil {
		return 0, err
	}
	addr, err := remote.Address(ctx, t.IMAP.Host, own, m.resolve)
	if err != nil {
		return 0, err
	}
	starttls := t.IMAP.Port == 143
	if mail := mig.Spec.Settings.Mail; mail != nil && strings.EqualFold(mail.Host, t.IMAP.Host) {
		starttls = mail.STARTTLS
	}
	name := ""
	if _, err := netip.ParseAddr(t.IMAP.Host); err != nil {
		name = t.IMAP.Host
	}
	out, err := remote.PullMail.Call(ctx, m.services().Agent, remote.PullMailInput{
		Addr: addr, Name: name, Port: t.IMAP.Port, STARTTLS: starttls, Username: t.IMAP.Username, Password: password, Dest: dest,
	}, agent.CallOptions{Owner: mig.ID})
	return out.Messages, err
}

// ErrCopiesFailed says some of a migration's copies failed.
var ErrCopiesFailed = i18n.Define("migration.copies_failed", http.StatusBadGateway,
	"{failed} of {total} copies failed. Each one's error is on the migration's Copies tab; copy again once it's fixed.")

// ErrImportStopped says why an import's changes stopped part way.
var ErrImportStopped = i18n.Define("migration.import_stopped", http.StatusBadGateway,
	"The import stopped part way: {error} What it made so far stays. Try it again to go on from there, or roll back to remove it.")

// ErrImportFailed says what is left to import is what a failed import was
// bringing.
var ErrImportFailed = i18n.Define("migration.import_failed", http.StatusConflict,
	"The last import stopped part way. Try it again to go on from there, or roll back first.")

// ErrImportUndone says an import's changes were undone before its data was
// put in place.
var ErrImportUndone = i18n.Define("migration.import_undone", http.StatusConflict,
	"The import's changes were undone, so nothing of it is left to put in place. Import what comes over again.")

// ErrNoMailPassword says a mailbox copied over IMAP has no password.
var ErrNoMailPassword = i18n.Define("migration.no_mail_password", http.StatusUnprocessableEntity,
	"{user}'s mail can't be copied without its password: type it on the mapping screen.")

// imapPassword is the password a mailbox is copied with: the secret
// setting's value, or, when that is a JSON object, its entry for the
// mailbox's user, as the mapping screen keeps the passwords people type;
// for the mapping screen's setting, the passwords the migration kept from
// what people typed before too.
func (m *Module) imapPassword(ctx context.Context, mig *store.Object[MigrationSpec, MigrationStatus], ep *hooks.IMAPEndpoint) (string, error) {
	if ep.Password == "" {
		return "", ErrNoMailPassword.New("user", ep.Username)
	}
	typed := ep.Password == source.SettingMailPasswords
	v, err := m.secret(ctx, mig, ep.Password)
	switch {
	case err != nil && !typed:
		return "", err
	case err == nil:
		var byUser map[string]string
		if json.Unmarshal([]byte(v), &byUser) != nil {
			return v, nil
		}
		if pw, ok := byUser[ep.Username]; ok {
			if pw == "" {
				return "", ErrNoMailPassword.New("user", ep.Username)
			}
			return pw, nil
		}
	}
	if typed {
		if pw := m.keptMailPasswords(ctx, mig.ID)[ep.Username]; pw != "" {
			return pw, nil
		}
	}
	return "", ErrNoMailPassword.New("user", ep.Username)
}

// mailPasswordsRef keeps the passwords people typed for mailboxes, from
// every value of the mapping screen's setting they gave.
func mailPasswordsRef(id store.ID) secrets.Ref { return secrets.NewRef(id, "mail-passwords") }

func (m *Module) keptMailPasswords(ctx context.Context, id store.ID) map[string]string {
	out := map[string]string{}
	if raw, err := m.services().Secrets.Get(ctx, mailPasswordsRef(id)); err == nil {
		_ = json.Unmarshal(raw, &out)
	}
	return out
}

// mergeMailPasswords merges what the mapping screen's setting holds now
// into the passwords the migration keeps: a mailbox's password replaces
// the one kept and an empty one forgets it, while the others stay, so
// typing one password never drops the rest. Merging the same value again
// changes nothing.
func (m *Module) mergeMailPasswords(ctx context.Context, mig *store.Object[MigrationSpec, MigrationStatus]) error {
	svc := m.services()
	kept := m.keptMailPasswords(ctx, mig.ID)
	if mail := mig.Spec.Settings.Mail; mail != nil && mail.Passwords != "" {
		v, err := m.secret(ctx, mig, source.SettingMailPasswords)
		if err != nil {
			return err
		}
		var typed map[string]string
		if err := json.Unmarshal([]byte(v), &typed); err == nil {
			changed := false
			for user, pw := range typed {
				if pw == "" {
					if _, ok := kept[user]; ok {
						delete(kept, user)
						changed = true
					}
				} else if kept[user] != pw {
					kept[user], changed = pw, true
				}
			}
			if changed {
				raw, err := json.Marshal(kept)
				if err != nil {
					return err
				}
				if err := svc.Secrets.Put(ctx, mailPasswordsRef(mig.ID), raw); err != nil {
					return err
				}
			}
		}
	}
	users := slices.Sorted(maps.Keys(kept))
	if slices.Equal(users, mig.Status.MailPasswords) {
		return nil
	}
	return m.setStatus(ctx, mig.ID, func(st *MigrationStatus) { st.MailPasswords = users })
}

func secretsRef(id store.ID) secrets.Ref { return secrets.NewRef(id, "source-secrets") }

// keepSecrets keeps the secrets items need, those the importer read and
// hashes of the passwords people typed for mailboxes copied over IMAP.
func (m *Module) keepSecrets(ctx context.Context, o *opened, items []capabilities.ArchiveItem, transfers []hooks.ImportTransfer) error {
	svc := m.services()
	keys := map[string]bool{}
	for _, it := range items {
		keys[it.Key] = true
	}
	var found []capabilities.ArchiveSecret
	if r, ok := o.inner.(source.SecretReader); ok {
		list, err := r.Secrets(ctx, items)
		if err != nil {
			return err
		}
		f := capabilities.ArchiveSecretsFile{Format: capabilities.ArchiveFormat, Secrets: list}
		man := capabilities.ArchiveManifest{Format: capabilities.ArchiveFormat, Items: items, Secrets: &capabilities.ArchiveSecrets{Encryption: capabilities.SecretsNone}}
		if err := man.ValidateSecrets(f); err != nil {
			return fmt.Errorf("the source's secrets aren't valid: %w", err)
		}
		found = append(found, list...)
	}
	for _, t := range transfers {
		if t.Method != hooks.TransferIMAP || !keys[t.Item] {
			continue
		}
		if slices.ContainsFunc(found, func(s capabilities.ArchiveSecret) bool { return s.Item == t.Item && s.Name == "passwordHash" }) {
			continue
		}
		pw, err := m.imapPassword(ctx, o.mig, t.IMAP)
		if err != nil {
			continue
		}
		h, err := source.MailHash(ctx, pw)
		if err != nil {
			return err
		}
		found = append(found, capabilities.ArchiveSecret{Item: t.Item, Name: "passwordHash", Value: h})
	}
	// The secrets of items no module here imports aren't kept.
	provs := archiveProviders(svc.Capabilities)
	types := map[string]capabilities.ItemType{}
	for _, it := range items {
		types[it.Key] = it.Type
	}
	found = slices.DeleteFunc(found, func(s capabilities.ArchiveSecret) bool {
		id, _ := provs.moduleFor(types[s.Item])
		return id == ""
	})
	raw, err := json.Marshal(found)
	if err != nil {
		return err
	}
	return svc.Secrets.Put(ctx, secretsRef(o.mig.ID), raw)
}

// sourceSecrets reads the secrets a sync kept.
func (m *Module) sourceSecrets(ctx context.Context, id store.ID) []capabilities.ArchiveSecret {
	raw, err := m.services().Secrets.Get(ctx, secretsRef(id))
	if err != nil {
		return nil
	}
	var out []capabilities.ArchiveSecret
	_ = json.Unmarshal(raw, &out)
	return out
}

// forgetSecrets deletes the secrets a migration kept of its source.
func (m *Module) forgetSecrets(ctx context.Context, id store.ID) {
	if svc := m.services(); svc != nil && svc.Secrets != nil {
		_ = svc.Secrets.Delete(context.WithoutCancel(ctx), secretsRef(id))
		_ = svc.Secrets.Delete(context.WithoutCancel(ctx), mailPasswordsRef(id))
	}
}

// mergeTransfers puts what the latest copies did over what earlier ones
// did, keeping the copies of items the latest didn't copy.
func mergeTransfers(old, latest []TransferState) []TransferState {
	out := slices.Clone(latest)
	for _, o := range old {
		if !slices.ContainsFunc(latest, func(l TransferState) bool { return l.Item == o.Item && l.Data == o.Data }) {
			out = append(out, o)
		}
	}
	slices.SortFunc(out, func(a, b TransferState) int { return strings.Compare(a.Item+" "+a.Data, b.Item+" "+b.Data) })
	return out
}

// sync copies the data of the chosen items, or of those keep keeps, and
// keeps the secrets they need. The source's disks are taken in before
// anything is read from them; when the source takes them in whole, it is
// read again with them here, as only they say where each item's data is.
func (m *Module) sync(ctx context.Context, mig *store.Object[MigrationSpec, MigrationStatus], keep func(capabilities.ArchiveItem) bool, rep jobs.Reporter) ([]TransferState, int, error) {
	var c chosen
	var items []capabilities.ArchiveItem
	pick := func() error {
		c, items = choose(mig.Spec, mig.Status.Inventory), nil
		for _, it := range c.allItems() {
			if keep == nil || keep(it) {
				items = append(items, it)
			}
		}
		if len(items) == 0 {
			return ErrNothingToCopy.New()
		}
		return nil
	}
	if err := pick(); err != nil {
		return nil, 0, err
	}
	o, err := m.open(ctx, mig)
	if err != nil {
		return nil, 0, err
	}
	transfers, data, err := m.copiesOf(ctx, o, items, rep)
	if err != nil {
		return nil, 0, err
	}
	take, _ := o.takesPools()
	if take {
		rep.Progress(0, 1, "Taking the old server's disks in")
	}
	unmounted := m.adoptPools(ctx, o, items, transfers)
	// What is imported stays as it was read, as it does for a scan.
	if take && keep == nil && !mig.Status.Stage.atLeast(StageImported) {
		rep.Progress(0, 1, "Reading the old server again with its disks here")
		if o, err = m.readAgain(ctx, mig); err != nil {
			return nil, 0, err
		}
		if err = pick(); err != nil {
			return nil, 0, err
		}
		if transfers, data, err = m.copiesOf(ctx, o, items, rep); err != nil {
			return nil, 0, err
		}
	}
	sizes := map[string]int64{}
	for _, it := range data {
		for _, d := range it.Data {
			sizes[it.Key+" "+d.Name] = d.SizeBytes
		}
	}
	if err := m.stagingRoom(ctx).fits(toCopy(sizes, transfers, mig.Status.Transfers), ErrNoRoomToCopy); err != nil {
		return nil, 0, err
	}
	states, failed := m.copyAll(ctx, o, c, transfers, unmounted, rep)
	for _, st := range o.poolStates(items, unmounted) {
		if st.Error != "" {
			failed++
			rep.Log(slog.LevelWarn, "a pool couldn't be taken in", "item", st.Item, "err", st.Error)
		}
		states = append(states, st)
	}
	if o.upload != nil || o.fetched != nil {
		if err := m.setStatus(ctx, mig.ID, o.keepOpened); err != nil {
			return states, failed, err
		}
	}
	if err := jobs.Stopped(ctx); err != nil {
		return states, failed, err
	}
	if keep == nil {
		if err := m.keepSecrets(ctx, o, items, transfers); err != nil {
			return states, failed, err
		}
	}
	return states, failed, nil
}

// readAgain opens the source anew and reads what it holds as a scan does,
// in place of what the last scan found.
func (m *Module) readAgain(ctx context.Context, mig *store.Object[MigrationSpec, MigrationStatus]) (*opened, error) {
	o, err := m.open(ctx, mig)
	if err != nil {
		return nil, err
	}
	inv, err := o.importer.Scan(ctx)
	if err != nil {
		return nil, err
	}
	f, err := m.foundBy(ctx, o, inv)
	if err != nil {
		return nil, err
	}
	f.keep(&mig.Status)
	return o, m.setStatus(ctx, mig.ID, f.keep)
}

// copiesOf are how the source copies the data of items, and those of them
// that have data. What can't be copied stays behind, as the plan says.
func (m *Module) copiesOf(ctx context.Context, o *opened, items []capabilities.ArchiveItem, rep jobs.Reporter) ([]hooks.ImportTransfer, []capabilities.ArchiveItem, error) {
	mig := o.mig
	data := withData(items)
	// Certificates stay behind while no module here imports them, as
	// Racksail issues its own, and keepSecrets leaves their keys, so their
	// chains aren't copied for nothing. Items of other types nothing
	// imports may still come over otherwise, as pools are adopted.
	if id, _ := archiveProviders(m.services().Capabilities).moduleFor(capabilities.ItemCertificate); id == "" {
		data = slices.DeleteFunc(data, func(it capabilities.ArchiveItem) bool { return it.Type == capabilities.ItemCertificate })
	}
	var transfers []hooks.ImportTransfer
	if len(data) > 0 {
		var err error
		if transfers, err = o.importer.Transfers(ctx, data); err != nil {
			return nil, nil, err
		}
		transfers = append(transfers, passwordTransfers(mig, data, transfers)...)
	}
	// What can't be copied stays behind, as the plan says, rather than
	// failing copy by copy. What changed since the scan, such as the
	// storage module turned off or on, is what the plan says from now on,
	// and what the import leaves behind.
	bad := o.unsupported(transfers, data)
	if len(bad) > 0 {
		transfers = slices.DeleteFunc(transfers, func(t hooks.ImportTransfer) bool {
			return slices.ContainsFunc(bad, func(u UnsupportedTransfer) bool { return u.Item == t.Item && u.Data == t.Data })
		})
		for _, u := range bad {
			rep.Log(slog.LevelWarn, "a copy the source asks for can't be made here, so it stays behind", "item", u.Item, "data", u.Data, "method", u.Method, "reason", u.Reason)
		}
	}
	if err := m.keepUnsupported(ctx, mig, data, bad); err != nil {
		return nil, nil, err
	}
	return transfers, data, nil
}

// keepUnsupported puts what a copy found it can't copy of the items given
// in place of what the status said of them.
func (m *Module) keepUnsupported(ctx context.Context, mig *store.Object[MigrationSpec, MigrationStatus], items []capabilities.ArchiveItem, bad []UnsupportedTransfer) error {
	keys := map[string]bool{}
	for _, it := range items {
		keys[it.Key] = true
	}
	update := func(list []UnsupportedTransfer) []UnsupportedTransfer {
		out := slices.DeleteFunc(slices.Clone(list), func(u UnsupportedTransfer) bool { return keys[u.Item] })
		out = append(out, bad...)
		slices.SortFunc(out, func(a, b UnsupportedTransfer) int { return strings.Compare(a.Item+" "+a.Data, b.Item+" "+b.Data) })
		return out
	}
	after := update(mig.Status.Unsupported)
	if slices.EqualFunc(after, mig.Status.Unsupported, func(a, b UnsupportedTransfer) bool {
		return a.Item == b.Item && a.Data == b.Data && a.Reason == b.Reason
	}) {
		return nil
	}
	// The plan warns of them now, as the scan's does of those it found; it
	// reads the store, so it is worked out before the status is written.
	cur := *mig
	cur.Status.Unsupported = after
	plan, err := computePlan(ctx, m.services().Store, m.services().Capabilities, &cur)
	if err != nil {
		return err
	}
	mig.Status.Unsupported, mig.Status.Plan = after, plan
	return m.setStatus(ctx, mig.ID, func(st *MigrationStatus) {
		st.Unsupported, st.Plan = update(st.Unsupported), plan
	})
}

func (m *Module) runSync(ctx context.Context, job *jobs.Job, raw json.RawMessage, rep jobs.Reporter) (any, error) {
	mig, _, err := m.migrationOf(ctx, raw)
	if err != nil {
		return nil, err
	}
	states, failed, err := m.sync(ctx, mig, nil, rep)
	if len(states) > 0 {
		now := time.Now().UTC()
		if serr := m.setStatus(ctx, mig.ID, func(st *MigrationStatus) {
			st.Transfers = mergeTransfers(st.Transfers, states)
			st.SyncedAt = now
			if failed == 0 && err == nil && (st.Stage == StageScanned || st.Stage == StageRolledBack) {
				st.Stage = StageSynced
			}
		}); serr != nil {
			return nil, serr
		}
	}
	if err != nil {
		return nil, err
	}
	data := SyncData{Copies: len(states), Failed: failed}
	for _, s := range states {
		data.Bytes += s.SizeBytes
	}
	if failed > 0 {
		return data, ErrCopiesFailed.New("failed", strconv.Itoa(failed), "total", strconv.Itoa(len(states)))
	}
	m.publish(ctx, mig.ID, EventCopyCompleted, events.SeverityInfo, fmt.Sprintf("Copied %d items' data from %s.", len(states), mig.Spec.Name), data)
	return data, nil
}

// runSteps runs steps through the agent, one after another.
func (m *Module) runSteps(ctx context.Context, owner store.ID, steps []agent.Step, rep jobs.Reporter, done, total *int64) ([]json.RawMessage, error) {
	svc := m.services()
	var outs []json.RawMessage
	for _, s := range steps {
		if err := jobs.Stopped(ctx); err != nil {
			return outs, err
		}
		in, err := json.Marshal(s.Input)
		if err != nil {
			return outs, err
		}
		rep.Progress(*done, *total, s.Title)
		out, err := svc.Agent.Call(ctx, s.Op, in, agent.CallOptions{Owner: owner})
		if err != nil {
			return outs, fmt.Errorf("%s: %w", s.Title, err)
		}
		*done++
		outs = append(outs, out)
	}
	return outs, nil
}

// applied waits until an import's changes are made. When they stopped part
// way and the import is tried again, they go on from the change that
// failed.
func (m *Module) applied(ctx context.Context, job *jobs.Job, args loadArgs, rep jobs.Reporter) error {
	svc := m.services()
	cs, err := svc.Pipeline.Get(ctx, args.ChangeSet)
	if err != nil {
		return err
	}
	making := cs.Job
	if cs.State == changeset.StateFailed && job.RetryOf != "" {
		again, err := svc.Jobs.Retry(ctx, cs.Job, jobs.RetryOptions{Actor: auth.System(ID)})
		if err != nil {
			return err
		}
		making = again.ID
	}
	if making != "" {
		rep.Progress(0, 1, "Making what comes over")
		if _, err := svc.Jobs.Wait(ctx, making); err != nil {
			return err
		}
		if cs, err = svc.Pipeline.Get(ctx, args.ChangeSet); err != nil {
			return err
		}
	}
	switch cs.State {
	case changeset.StateApplied:
		return nil
	case changeset.StateUndone:
		return ErrImportUndone.New()
	}
	why := strings.TrimSpace(cs.Error)
	if why == "" {
		why = "its changes are " + string(cs.State)
	}
	if !strings.HasSuffix(why, ".") {
		why += "."
	}
	return ErrImportStopped.New("error", why)
}

func (m *Module) runLoad(ctx context.Context, job *jobs.Job, raw json.RawMessage, rep jobs.Reporter) (any, error) {
	var args loadArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, err
	}
	svc := m.services()
	if job.RetryOf != "" && len(args.Modules) == 0 {
		// The import is at work again, as this job, which is the one to
		// try again should it stop once more.
		if err := m.setStatus(ctx, args.Migration, func(st *MigrationStatus) {
			rec := importRecord(st, args.ChangeSet)
			if rec == nil || rec.State == "rolled_back" {
				return
			}
			rec.State, rec.Error, rec.Job = "loading", "", job.ID
			if st.Job == "" {
				st.Job, st.Work, st.Failed = job.ID, "load", ""
			}
		}); err != nil {
			return nil, err
		}
	}
	if err := m.applied(ctx, job, args, rep); err != nil {
		state := "failed"
		if ErrImportUndone.Is(err) {
			state = "rolled_back"
		}
		_ = m.setStatus(ctx, args.Migration, func(st *MigrationStatus) { setImport(st, args.ChangeSet, state, i18n.From(err).Message) })
		return nil, err
	}
	mig, err := Migration.Get(ctx, svc.Store, args.Migration)
	if err != nil {
		return nil, err
	}
	// An import applied later, from its preview, may find another job at
	// work on the migration's copies; the data goes in place after it.
	if other := mig.Status.Job; other != "" && other != job.ID {
		if j, err := svc.Jobs.Get(ctx, other); err == nil && (j.State == jobs.StateQueued || j.State == jobs.StateRunning) {
			rep.Progress(0, 1, "Waiting for the migration's other job to finish")
			if _, err := svc.Jobs.Wait(ctx, other); err != nil {
				return nil, err
			}
			if mig, err = Migration.Get(ctx, svc.Store, args.Migration); err != nil {
				return nil, err
			}
		}
	}
	rec := importRecord(&mig.Status, args.ChangeSet)
	if rec == nil {
		return nil, fmt.Errorf("the migration has no import %s", args.ChangeSet)
	}
	var steps []agent.Step
	for _, l := range rec.Loads {
		if len(args.Modules) == 0 || slices.Contains(args.Modules, l.Module) {
			steps = append(steps, l.Steps...)
		}
	}
	if len(args.Modules) == 0 {
		m.placePasswordFiles(ctx, mig, *rec, rep)
	}
	var done, total int64 = 0, int64(len(steps))
	if _, err := m.runSteps(ctx, mig.ID, steps, rep, &done, &total); err != nil {
		_ = m.setStatus(ctx, mig.ID, func(st *MigrationStatus) { setImport(st, args.ChangeSet, "failed", err.Error()) })
		return nil, err
	}
	if err := m.setStatus(ctx, mig.ID, func(st *MigrationStatus) {
		setImport(st, args.ChangeSet, "loaded", "")
		if !st.Stage.atLeast(StageImported) {
			st.Stage = StageImported
		}
	}); err != nil {
		return nil, err
	}
	m.startWaiting([]ImportRecord{*rec})
	// The imported sites get their previews now, rather than at the next
	// reconcile.
	if fresh, err := Migration.Get(ctx, svc.Store, mig.ID); err == nil {
		links, perr := m.publishPreviews(ctx, fresh)
		if perr != nil {
			rep.Log(slog.LevelWarn, "the previews couldn't be published", "err", perr)
		}
		if err := m.setStatus(ctx, mig.ID, func(st *MigrationStatus) { st.Previews = links }); err != nil {
			return nil, err
		}
	}
	data := ImportData{ChangeSet: args.ChangeSet, Accounts: len(rec.Accounts), Steps: len(steps)}
	m.publish(ctx, mig.ID, EventImportCompleted, events.SeverityInfo, fmt.Sprintf("Imported %s from %s and put their data in place.", countWords(len(rec.Accounts), len(rec.ServerItems)), mig.Spec.Name), data)
	return data, nil
}

// importRecord finds the record of an import.
func importRecord(st *MigrationStatus, cs store.ID) *ImportRecord {
	for i := range st.Imports {
		if st.Imports[i].ChangeSet == cs {
			return &st.Imports[i]
		}
	}
	return nil
}

func setImport(st *MigrationStatus, cs store.ID, state, msg string) {
	if rec := importRecord(st, cs); rec != nil {
		rec.State, rec.Error = state, msg
		rec.Waiting = rec.Waiting && (state == "loading" || state == "failed")
	}
}

// reload runs again the steps of the migration's imports, those of the
// modules given or all of them, as a final copy and a mail catch-up do.
func (m *Module) reload(ctx context.Context, mig *store.Object[MigrationSpec, MigrationStatus], onlyModules []string, rep jobs.Reporter) ([]json.RawMessage, error) {
	var steps []agent.Step
	for _, rec := range mig.Status.Imports {
		if rec.State == "rolled_back" || rec.State == "failed" {
			continue
		}
		// The copies were made again, so the sites' .htaccess files name
		// the old server's password files again.
		if len(onlyModules) == 0 {
			m.placePasswordFiles(ctx, mig, rec, rep)
		}
		for _, l := range rec.Loads {
			if len(onlyModules) == 0 || slices.Contains(onlyModules, l.Module) {
				steps = append(steps, l.Steps...)
			}
		}
	}
	var done, total int64 = 0, int64(len(steps))
	return m.runSteps(ctx, mig.ID, steps, rep, &done, &total)
}

func (m *Module) runCatchUp(ctx context.Context, job *jobs.Job, raw json.RawMessage, rep jobs.Reporter) (any, error) {
	mig, _, err := m.migrationOf(ctx, raw)
	if err != nil {
		return nil, err
	}
	mailModules := mailImporters(m.services().Capabilities)
	if len(mailModules) == 0 {
		return nil, ErrNothingToCatch.New()
	}
	states, failed, err := m.sync(ctx, mig, func(it capabilities.ArchiveItem) bool { return it.Type == capabilities.ItemMailbox }, rep)
	if err != nil {
		return nil, err
	}
	if failed > 0 {
		return nil, fmt.Errorf("%d mailboxes couldn't be copied again", failed)
	}
	outs, err := m.reload(ctx, mig, mailModules, rep)
	if err != nil {
		return nil, err
	}
	var copied int64
	for _, o := range outs {
		var c struct {
			Copied int64 `json:"copied"`
		}
		if json.Unmarshal(o, &c) == nil {
			copied += c.Copied
		}
	}
	now := time.Now().UTC()
	if err := m.setStatus(ctx, mig.ID, func(st *MigrationStatus) {
		st.Transfers = mergeTransfers(st.Transfers, states)
		if st.Cutover == nil {
			st.Cutover = &CutoverState{}
		}
		st.Cutover.CatchUps++
		st.Cutover.LastCatchUp, st.Cutover.MailCopied = now, copied
	}); err != nil {
		return nil, err
	}
	data := CatchUpData{Mailboxes: len(states), Messages: copied}
	m.publish(ctx, mig.ID, EventCatchUpCompleted, events.SeverityInfo, fmt.Sprintf("Brought %d new messages from %s.", copied, mig.Spec.Name), data)
	return data, nil
}

// mailImporters are the modules that import mailboxes, which a catch-up
// has put the new mail in place.
func mailImporters(caps *capabilities.Registry) []string {
	var out []string
	if caps == nil {
		return nil
	}
	for _, a := range capabilities.Archive.All(caps) {
		if slices.Contains(a.Impl.Types(), capabilities.ItemMailbox) {
			out = append(out, a.Module)
		}
	}
	slices.Sort(out)
	return out
}

func (m *Module) runFinish(ctx context.Context, job *jobs.Job, raw json.RawMessage, rep jobs.Reporter) (any, error) {
	mig, _, err := m.migrationOf(ctx, raw)
	if err != nil {
		return nil, err
	}
	svc := m.services()
	rep.Progress(0, 2, "Taking the previews down")
	if svc.Edge != nil {
		if err := svc.Edge.DeleteRoutes(ctx, mig.ID); err != nil {
			return nil, err
		}
	}
	rep.Progress(1, 2, "Deleting the copies")
	if _, err := agent.RemovePath.Call(ctx, svc.Agent, agent.RemovePathInput{Path: remote.StagingDir(mig.ID), Recursive: true}, agent.CallOptions{Owner: mig.ID}); err != nil {
		return nil, err
	}
	// The pools kept are the server's from here on, and writable once a
	// person says so; the disks mounted to copy from are let go.
	if err := m.releasePools(ctx, mig); err != nil {
		return nil, err
	}
	m.forgetSecrets(ctx, mig.ID)
	now := time.Now().UTC()
	if err := m.setStatus(ctx, mig.ID, func(st *MigrationStatus) {
		st.Stage, st.FinishedAt, st.Previews = StageFinished, now, nil
		st.Transfers = nil
		for i := range st.Imports {
			st.Imports[i].Waiting = false
		}
	}); err != nil {
		return nil, err
	}
	m.startWaiting(mig.Status.Imports)
	rep.Progress(2, 2, "Done")
	m.publish(ctx, mig.ID, EventFinishCompleted, events.SeverityInfo, mig.Spec.Name+" finished.", nil)
	return nil, nil
}

func (m *Module) runRollback(ctx context.Context, job *jobs.Job, raw json.RawMessage, rep jobs.Reporter) (any, error) {
	mig, _, err := m.migrationOf(ctx, raw)
	if err != nil {
		return nil, err
	}
	svc := m.services()
	recs := slices.Clone(mig.Status.Imports)
	slices.Reverse(recs)
	total := int64(len(recs) + 1)
	var undone int
	for i, rec := range recs {
		if rec.State == "rolled_back" {
			continue
		}
		rep.Progress(int64(i), total, "Undoing the import of "+countWords(len(rec.Accounts), len(rec.ServerItems)))
		// A job keeps who started it and not what they may do, so the undo
		// is the module's own, as the rollback's permission allows.
		cs, err := svc.Pipeline.Undo(ctx, changeset.UndoRequest{Actor: auth.System(ID), ChangeSet: rec.ChangeSet})
		if changeset.ErrNotApplied.Is(err) {
			// Undone already, from the changes screen.
			if orig, gerr := svc.Pipeline.Get(ctx, rec.ChangeSet); gerr == nil && orig.State == changeset.StateUndone {
				err, cs = nil, nil
			}
		}
		if err != nil {
			return nil, fmt.Errorf("undoing %s: %w", rec.ChangeSet, err)
		}
		if cs != nil && cs.Job != "" {
			j, err := svc.Jobs.Wait(ctx, cs.Job)
			if err != nil {
				return nil, err
			}
			if j.State != jobs.StateSucceeded {
				return nil, fmt.Errorf("undoing %s didn't finish: %s", rec.ChangeSet, j.State)
			}
		}
		undone++
		if err := m.setStatus(ctx, mig.ID, func(st *MigrationStatus) { setImport(st, rec.ChangeSet, "rolled_back", "") }); err != nil {
			return nil, err
		}
	}
	rep.Progress(total-1, total, "Putting the old server's zones back")
	if err := m.restoreSourceZones(ctx, mig); err != nil {
		return nil, err
	}
	if svc.Edge != nil {
		if err := svc.Edge.DeleteRoutes(ctx, mig.ID); err != nil {
			return nil, err
		}
	}
	now := time.Now().UTC()
	if err := m.setStatus(ctx, mig.ID, func(st *MigrationStatus) {
		st.Stage, st.FinishedAt, st.Previews = StageRolledBack, now, nil
		if st.Cutover != nil {
			st.Cutover.SourceZones = nil
		}
	}); err != nil {
		return nil, err
	}
	m.publish(ctx, mig.ID, EventRollbackCompleted, events.SeverityNotice, fmt.Sprintf("%s was rolled back: %d imports undone.", mig.Spec.Name, undone), nil)
	return nil, nil
}

// publish publishes one of the module's events about a migration.
func (m *Module) publish(ctx context.Context, id store.ID, typ string, sev events.Severity, msg string, data any) {
	svc := m.services()
	if svc == nil || svc.Events == nil {
		return
	}
	var raw json.RawMessage
	if data != nil {
		raw, _ = json.Marshal(data)
	}
	if err := svc.Events.Publish(context.WithoutCancel(ctx), events.Event{
		Type: typ, Severity: sev, Subject: id, Kind: KindMigration, Scope: store.ServerScope(), Message: msg, Data: raw,
	}); err != nil {
		m.log().Warn("publishing a migration's event", "type", typ, "err", err)
	}
}
