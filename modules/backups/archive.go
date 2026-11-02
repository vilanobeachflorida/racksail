package backups

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	"filippo.io/age"
	"filippo.io/age/agessh"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/updates"
)

// The portable account archive is how an account moves: every resource
// with its settings, the items each module says it holds in the terms
// every Racksail server and migration source share, the files of their
// data, and the secrets those need, encrypted. Backups keep an account's
// manifest and secrets beside its data, so a resource deleted since a
// backup can be made again from it; downloads and moves make whole
// archives.

// exported is what the modules that keep an account's things said of it.
type exported struct {
	Manifest capabilities.ArchiveManifest
	Secrets  []capabilities.ArchiveSecret
	Steps    []agent.Step
	Skipped  []string
}

// exportAccount asks every module that keeps an account's things what an
// archive made in dir keeps of them: modules turned off too, since their
// data stays. With data, it also gathers the steps that write the files
// of their data under dir, between the pauses each module asks for.
func (m *Module) exportAccount(ctx context.Context, svc *modules.Services, scope store.Scope, dir string, withData bool) (exported, error) {
	acct, err := account.Kind.Get(ctx, svc.Store, scope.ID)
	if err != nil {
		return exported{}, err
	}
	out := exported{Manifest: capabilities.ArchiveManifest{
		Format: capabilities.ArchiveFormat, CreatedAt: m.clock(),
		Source:  capabilities.ArchiveSource{Product: capabilities.ProductRacksail, Version: updates.Build().Version, Hostname: hostnameOf(ctx, svc)},
		Account: capabilities.ArchivedAccount{Slug: acct.Spec.Slug, Name: lineOf(acct.Spec.Name, 200)},
	}}
	providers := capabilities.Archive.Every(svc.Capabilities)
	byKind := map[string]capabilities.AccountArchive{}
	for _, p := range providers {
		for _, k := range p.Impl.Kinds() {
			byKind[k] = p.Impl
		}
	}
	var data capabilities.DataContributions
	if d, err := capabilities.Data.Get(svc.Capabilities); err == nil {
		data = d
	}
	kinds := svc.Kinds.All()
	sort.Slice(kinds, func(i, j int) bool { return kinds[i].Info().Name < kinds[j].Info().Name })
	var quiesce, resume []agent.Step
	for _, k := range kinds {
		info := k.Info()
		if !info.OwnedAt(store.ScopeAccount) || info.Backup.Exclude || info.Name == account.Kind.Name() {
			continue
		}
		list, err := listAll(ctx, svc.Store, info.Name, &scope)
		if err != nil {
			return out, err
		}
		for _, res := range list {
			if res.Deleted() {
				continue
			}
			spec, err := emptySecrets(info, res.Spec)
			if err != nil {
				return out, err
			}
			out.Manifest.Resources = append(out.Manifest.Resources, capabilities.ArchivedResource{
				Kind: res.Kind, ID: res.ID, Labels: store.UnreservedLabels(res.Labels), Spec: spec,
			})
			p, ok := byKind[res.Kind]
			if !ok {
				continue
			}
			ex, err := p.Export(ctx, svc.Store, res, dir)
			if err != nil {
				out.Skipped = append(out.Skipped, string(res.ID)+": "+i18n.From(err).Message)
				continue
			}
			out.Manifest.Items = append(out.Manifest.Items, ex.Items...)
			out.Secrets = append(out.Secrets, ex.Secrets...)
			if !withData {
				continue
			}
			out.Manifest.Contents = append(out.Manifest.Contents, ex.Contents...)
			out.Steps = append(out.Steps, ex.Steps...)
			if data != nil {
				if b, ok := data.Backup(res.Kind); ok {
					if b.Quiesce != nil {
						if s, err := b.Quiesce(ctx, res); err == nil {
							quiesce = append(quiesce, s...)
						}
					}
					if b.Resume != nil {
						if s, err := b.Resume(ctx, res); err == nil {
							resume = append(resume, s...)
						}
					}
				}
			}
		}
	}
	for _, it := range out.Manifest.Items {
		if it.Type == capabilities.ItemPlan {
			out.Manifest.Account.Plan = it.Key
		}
	}
	if withData {
		out.Steps = append(append(quiesce, out.Steps...), resume...)
	}
	return out, nil
}

// lineOf keeps text to one line of at most n characters.
func lineOf(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return ' '
		}
		return r
	}, s)
	if len([]rune(s)) > n {
		s = string([]rune(s)[:n])
	}
	return s
}

// emptySecrets empties the fields of a spec its kind marks as holding
// secrets, whose values travel in the archive's secrets instead.
func emptySecrets(info *store.KindInfo, spec json.RawMessage) (json.RawMessage, error) {
	var doc map[string]any
	if err := json.Unmarshal(spec, &doc); err != nil {
		return nil, err
	}
	for field, hint := range info.UI.Fields {
		if hint.Sensitive {
			clearPath(doc, strings.Split(field, "."))
		}
	}
	return json.Marshal(doc)
}

func clearPath(v any, parts []string) {
	switch x := v.(type) {
	case map[string]any:
		if len(parts) == 1 {
			if _, ok := x[parts[0]]; ok {
				x[parts[0]] = ""
			}
			return
		}
		clearPath(x[parts[0]], parts[1:])
	case []any:
		for _, e := range x {
			clearPath(e, parts)
		}
	}
}

// recipientsOf parses age recipients and SSH public keys.
func recipientsOf(list []string) ([]age.Recipient, error) {
	var out []age.Recipient
	for _, r := range list {
		if x, err := age.ParseX25519Recipient(r); err == nil {
			out = append(out, x)
			continue
		}
		s, err := agessh.ParseRecipient(r)
		if err != nil {
			return nil, fmt.Errorf("%q isn't an age recipient or an SSH public key", r)
		}
		out = append(out, s)
	}
	return out, nil
}

// encryptSecrets encrypts an archive's secrets file with age.
func encryptSecrets(f capabilities.ArchiveSecretsFile, recipients []string) ([]byte, error) {
	rs, err := recipientsOf(recipients)
	if err != nil {
		return nil, err
	}
	if len(rs) == 0 {
		return nil, errors.New("the secrets have no recipient")
	}
	var buf bytes.Buffer
	w, err := age.Encrypt(&buf, rs...)
	if err != nil {
		return nil, err
	}
	if err := json.NewEncoder(w).Encode(f); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// decryptSecrets opens an archive's encrypted secrets with an identity.
func decryptSecrets(data []byte, ids ...age.Identity) (capabilities.ArchiveSecretsFile, error) {
	var f capabilities.ArchiveSecretsFile
	r, err := age.Decrypt(bytes.NewReader(data), ids...)
	if err != nil {
		return f, ErrSecrets.New("reason", "none of the keys given opens them")
	}
	dec := json.NewDecoder(io.LimitReader(r, 64<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return f, ErrSecrets.New("reason", "they aren't a secrets file")
	}
	return f, nil
}

// writeManifest keeps the settings of an account's resources, and the
// secrets they need encrypted to the backup key, in its backup's staging.
func (m *Module) writeManifest(ctx context.Context, svc *modules.Services, w scopeWork, dir string) error {
	ex, err := m.exportAccount(ctx, svc, w.Scope, dir, false)
	if err != nil {
		return err
	}
	key, err := currentKey(ctx, svc.Store, svc.Secrets)
	if err != nil {
		return err
	}
	if len(ex.Secrets) > 0 {
		ex.Manifest.Secrets = &capabilities.ArchiveSecrets{Encryption: capabilities.SecretsAge, Recipients: []string{key.Recipient}}
	}
	if err := ex.Manifest.Validate(); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(ex.Manifest, "", "  ")
	if err != nil {
		return err
	}
	steps := []agent.Step{agent.WriteFile.Titled("Keep the settings of "+w.Slug+"'s resources", agent.WriteFileInput{Path: dir + "/" + capabilities.ManifestFile, Content: raw, Mode: 0o600})}
	if len(ex.Secrets) > 0 {
		sealed, err := encryptSecrets(capabilities.ArchiveSecretsFile{Format: capabilities.ArchiveFormat, Secrets: ex.Secrets}, []string{key.Recipient})
		if err != nil {
			return err
		}
		steps = append(steps, WriteSecrets.Titled("Keep the secrets of "+w.Slug+"'s resources", SecretsInput{Path: dir + "/" + capabilities.SecretsFileAge, Content: sealed}))
	}
	_, err = agent.Execute(ctx, svc.Agent, steps, agent.CallOptions{}, nil)
	return err
}

// archiveArgs are what an archive job makes.
type archiveArgs struct {
	Archive store.ID `json:"archive"`
}

// runArchive makes an account's archive: each module writes the files of
// its data, which are checksummed into the manifest, the secrets are
// written as the archive says, and the whole is packed for download.
func (m *Module) runArchive(ctx context.Context, job *jobs.Job, raw json.RawMessage, r jobs.Reporter) (any, error) {
	var args archiveArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, err
	}
	svc := m.services()
	if svc == nil {
		return nil, errors.New("the backups module isn't started")
	}
	arc, err := Archive.Get(ctx, svc.Store, args.Archive)
	if err != nil {
		return nil, err
	}
	release, err := m.acquire(ctx, r, "archive:"+string(arc.ID))
	if err != nil {
		return nil, err
	}
	defer release()
	claimed := false
	if err := updateFacts(ctx, m.records(), arc.ID, func(f *archiveFacts) {
		if f.State != "" && f.State != StatePending || f.Job != "" && f.Job != job.ID {
			return
		}
		claimed = true
		f.State, f.Job, f.Error = StateRunning, job.ID, ""
	}); err != nil {
		return nil, err
	}
	if !claimed {
		r.Log(slog.LevelInfo, "Another job makes this archive already")
		return nil, nil
	}
	m.refresh(arc.ID, "its archive is being made")
	dir := archiveDir(arc.ID)
	r.Progress(0, 4, "Asking each module what it keeps of the account")
	if _, err := agent.Execute(ctx, svc.Agent, []agent.Step{
		agent.RemovePath.Step(agent.RemovePathInput{Path: dir, Recursive: true}),
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: dir + "/data", Mode: 0o700, Parents: true}),
	}, agent.CallOptions{Owner: arc.ID}, nil); err != nil {
		return nil, err
	}
	ex, err := m.exportAccount(ctx, svc, arc.Scope, dir, true)
	if err != nil {
		return nil, err
	}
	r.Progress(1, 4, "Writing the account's data")
	if _, err := agent.Execute(ctx, svc.Agent, ex.Steps, agent.CallOptions{Owner: arc.ID}, func(i int, s agent.Step) {
		r.Log(slog.LevelInfo, firstNonEmpty(s.Title, s.Op))
	}); err != nil {
		return nil, err
	}
	var names []string
	for _, c := range ex.Manifest.Contents {
		names = append(names, c.Path)
	}
	if len(names) > 0 {
		sums, err := HashFiles.Call(ctx, svc.Agent, HashInput{Dir: dir, Names: names}, agent.CallOptions{Owner: arc.ID})
		if err != nil {
			return nil, err
		}
		for i := range ex.Manifest.Contents {
			for _, s := range sums.Files {
				if s.Name == ex.Manifest.Contents[i].Path {
					ex.Manifest.Contents[i].SHA256, ex.Manifest.Contents[i].Size = s.SHA256, s.Size
				}
			}
		}
	}
	r.Progress(2, 4, "Writing the manifest and the secrets")
	var steps []agent.Step
	if len(ex.Secrets) > 0 && arc.Spec.Secrets != SecretsOmit {
		file := capabilities.ArchiveSecretsFile{Format: capabilities.ArchiveFormat, Secrets: ex.Secrets}
		switch arc.Spec.Secrets {
		case SecretsPlain:
			plain, err := json.MarshalIndent(file, "", "  ")
			if err != nil {
				return nil, err
			}
			ex.Manifest.Secrets = &capabilities.ArchiveSecrets{Encryption: capabilities.SecretsNone}
			steps = append(steps, WriteSecrets.Step(SecretsInput{Path: dir + "/" + capabilities.SecretsFile, Content: plain}))
		default:
			recipients := arc.Spec.Recipients
			if len(recipients) == 0 {
				key, err := currentKey(ctx, svc.Store, svc.Secrets)
				if err != nil {
					return nil, err
				}
				recipients = []string{key.Recipient}
			}
			sealed, err := encryptSecrets(file, recipients)
			if err != nil {
				return nil, err
			}
			ex.Manifest.Secrets = &capabilities.ArchiveSecrets{Encryption: capabilities.SecretsAge, Recipients: recipients}
			steps = append(steps, WriteSecrets.Step(SecretsInput{Path: dir + "/" + capabilities.SecretsFileAge, Content: sealed}))
		}
	}
	if err := ex.Manifest.Validate(); err != nil {
		return nil, fmt.Errorf("the archive's manifest: %w", err)
	}
	manifestJSON, err := json.MarshalIndent(ex.Manifest, "", "  ")
	if err != nil {
		return nil, err
	}
	steps = append(steps, agent.WriteFile.Step(agent.WriteFileInput{Path: dir + "/" + capabilities.ManifestFile, Content: manifestJSON, Mode: 0o600}))
	if _, err := agent.Execute(ctx, svc.Agent, steps, agent.CallOptions{Owner: arc.ID}, nil); err != nil {
		return nil, err
	}
	r.Progress(3, 4, "Packing the archive")
	name := path.Base(dir)
	if _, err := agent.CreateArchive.Call(ctx, svc.Agent, agent.CreateArchiveInput{
		Root: ArchivesDir, Source: name, Dest: path.Base(archiveFile(arc.ID)), Format: system.FormatTarZst, Mode: 0o600,
	}, agent.CallOptions{Owner: arc.ID}); err != nil {
		return nil, err
	}
	if _, err := agent.RemovePath.Call(ctx, svc.Agent, agent.RemovePathInput{Path: dir, Recursive: true}, agent.CallOptions{Owner: arc.ID}); err != nil {
		return nil, err
	}
	sum, err := HashFiles.Call(ctx, svc.Agent, HashInput{Dir: ArchivesDir, Names: []string{path.Base(archiveFile(arc.ID))}}, agent.CallOptions{Owner: arc.ID})
	if err != nil {
		return nil, err
	}
	now := m.clock()
	keep := time.Duration(m.settingsOf(ctx).ArchiveKeepDays) * 24 * time.Hour
	found(ctx, m, arc.ID, func(f *archiveFacts) {
		f.State, f.Error = StateDone, ""
		f.SizeBytes, f.SHA256 = sum.Files[0].Size, sum.Files[0].SHA256
		f.Items, f.Made, f.Expires, f.Skipped = len(ex.Manifest.Items), now, now.Add(keep), ex.Skipped
	})
	publish(ctx, svc, events.Event{Type: EventArchiveReady, Severity: events.SeverityInfo, Subject: arc.ID, Kind: Archive.Name(), Scope: arc.Scope, Actor: job.Actor,
		Message: "The account archive is ready to download."}, ArchiveEvent{Archive: arc.ID, Size: sum.Files[0].Size})
	r.Progress(4, 4, "The archive is ready")
	return ArchiveEvent{Archive: arc.ID, Size: sum.Files[0].Size}, nil
}

// archiveEnded records an archive that couldn't be made.
func (m *Module) archiveEnded(ctx context.Context, job *jobs.Job) {
	if job.State == jobs.StateSucceeded {
		return
	}
	var args archiveArgs
	if json.Unmarshal(job.Args, &args) != nil {
		return
	}
	svc := m.services()
	if svc == nil {
		return
	}
	msg := "Making the archive was canceled."
	if job.Error != nil {
		msg = job.Error.Message
	}
	failed := false
	found(ctx, m, args.Archive, func(f *archiveFacts) {
		if f.State == StateDone || f.State == StateFailed || f.Job != "" && f.Job != job.ID {
			return
		}
		failed = true
		f.State, f.Job, f.Error = StateFailed, job.ID, msg
	})
	// Only the archive's own job cleans up after it; another may be
	// making it now.
	if !failed {
		return
	}
	if arc, err := Archive.Get(ctx, svc.Store, args.Archive); err == nil {
		publish(ctx, svc, events.Event{Type: EventArchiveFailed, Severity: events.SeverityError, Subject: arc.ID, Kind: Archive.Name(), Scope: arc.Scope,
			Message: "The account archive couldn't be made: " + msg}, ArchiveEvent{Archive: arc.ID, Message: msg})
	}
	if _, err := agent.RemovePath.Call(context.WithoutCancel(ctx), svc.Agent, agent.RemovePathInput{Path: archiveDir(args.Archive), Recursive: true}, agent.CallOptions{}); err != nil && svc.Log != nil {
		svc.Log.Warn("cleaning up after an archive", "archive", args.Archive, "error", err)
	}
}

// ImportRequest asks for an archive to be imported into an account.
type ImportRequest struct {
	// Path is the archive on the server: a .tar, .tar.gz or .tar.zst file,
	// such as one uploaded into the account's directory.
	Path string `json:"path" doc:"The archive's file on the server, such as one uploaded into the account's directory" example:"/srv/racksail/accounts/acme/imports/acme.tar.zst"`
	// Identity opens secrets encrypted to a key other than the backup
	// key: an age identity, AGE-SECRET-KEY-1...
	Identity string `json:"identity,omitempty" doc:"The age identity that opens the archive's secrets, AGE-SECRET-KEY-1..., when they aren't encrypted to the backup key; it is used for the import and not kept"`
	// Domains renames the archive's domains as it is imported.
	Domains map[string]string `json:"domains,omitempty" doc:"Domains of the archive to import under other names, such as example.com to example.net"`
}

// importPlan is an archive unpacked and planned for an import.
type importPlan struct {
	Dir      string
	Manifest capabilities.ArchiveManifest
	Request  changeset.Request
	Steps    []agent.Step
	Skipped  []capabilities.SkippedItem
}

// planImport unpacks an archive next to the backups' work, checks it and
// asks each module to turn the items it takes into changes in the
// account, and steps that put their data in place once they apply.
func (m *Module) planImport(ctx context.Context, svc *modules.Services, scope store.Scope, req ImportRequest) (*importPlan, error) {
	format := system.FormatOf(req.Path)
	if checkPlainPath(req.Path) != nil || !underAny(req.Path, restoreRoots) || format == "" || format == system.FormatZip {
		return nil, ErrBadArchive.New("reason", "name a .tar, .tar.gz or .tar.zst file under /srv/racksail or /mnt/racksail")
	}
	if scope.Level == store.ScopeAccount {
		acct, err := account.Kind.Get(ctx, svc.Store, scope.ID)
		if err != nil {
			return nil, err
		}
		if !underAny(req.Path, []string{accountHome(acct.Spec.Slug)}) && !serverAdmin(ctx, svc) {
			return nil, ErrBadArchive.New("reason", "an account's archive is imported from its own directory")
		}
	}
	work := ArchivesDir + "/import-" + idPart(store.NewID("bkimp"))
	staged := work + "/archive" + archiveExt(format)
	if _, err := agent.Execute(ctx, svc.Agent, []agent.Step{
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: work + "/unpacked", Mode: 0o700, Parents: true}),
	}, agent.CallOptions{}, nil); err != nil {
		return nil, err
	}
	plan := &importPlan{Dir: work + "/unpacked"}
	fail := func(err error) (*importPlan, error) {
		_, _ = agent.RemovePath.Call(context.WithoutCancel(ctx), svc.Agent, agent.RemovePathInput{Path: work, Recursive: true}, agent.CallOptions{})
		return nil, err
	}
	streamer, ok := svc.Agent.(agent.Streamer)
	if !ok {
		return fail(errors.New("the agent can't move files here"))
	}
	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(streamer.Download(ctx, req.Path, pw)) }()
	err := streamer.Upload(ctx, agent.UploadInput{Path: staged, Mode: 0o600}, pr)
	pr.CloseWithError(err)
	if err != nil {
		return fail(ErrBadArchive.New("reason", i18n.From(err).Message))
	}
	if _, err := agent.ExtractArchive.Call(ctx, svc.Agent, agent.ExtractArchiveInput{
		Root: work, Archive: path.Base(staged), Dest: "unpacked", Format: format, Merge: true,
	}, agent.CallOptions{}); err != nil {
		return fail(ErrBadArchive.New("reason", i18n.From(err).Message))
	}
	raw, err := agent.ReadFile.Call(ctx, svc.Agent, agent.ReadFileInput{Path: plan.Dir + "/" + capabilities.ManifestFile, MaxBytes: 64 << 20}, agent.CallOptions{})
	if err != nil {
		return fail(ErrBadArchive.New("reason", "it has no manifest.json at its top"))
	}
	dec := json.NewDecoder(bytes.NewReader(raw.Content))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&plan.Manifest); err != nil {
		return fail(ErrBadArchive.New("reason", "its manifest can't be read: "+err.Error()))
	}
	if err := plan.Manifest.Validate(); err != nil {
		return fail(ErrBadArchive.New("reason", err.Error()))
	}
	var names []string
	for _, c := range plan.Manifest.Contents {
		names = append(names, c.Path)
	}
	if len(names) > 0 {
		sums, err := HashFiles.Call(ctx, svc.Agent, HashInput{Dir: plan.Dir, Names: names}, agent.CallOptions{})
		if err != nil {
			return fail(ErrBadArchive.New("reason", "a file its manifest lists is missing: "+i18n.From(err).Message))
		}
		for i, c := range plan.Manifest.Contents {
			if sums.Files[i].SHA256 != c.SHA256 || sums.Files[i].Size != c.Size {
				return fail(ErrBadArchive.New("reason", c.Path+" isn't the file its manifest describes"))
			}
		}
	}
	secretsList, err := m.importSecrets(ctx, svc, plan, req.Identity)
	if err != nil {
		return fail(err)
	}
	data, err := plan.Manifest.ImportData(plan.Dir)
	if err != nil {
		return fail(ErrBadArchive.New("reason", err.Error()))
	}
	resources := map[store.ID]capabilities.ArchivedResource{}
	for _, r := range plan.Manifest.Resources {
		resources[r.ID] = r
	}
	plan.Request = changeset.Request{Title: "Import " + plan.Manifest.Account.Slug + "'s archive"}
	ids := map[string]store.ID{}
	providers := capabilities.Archive.All(svc.Capabilities)
	for _, t := range capabilities.ItemOrder {
		if t == capabilities.ItemPool || !t.At(scope.Level) {
			continue
		}
		var items []capabilities.ArchiveItem
		for _, it := range plan.Manifest.Items {
			if it.Type == t {
				items = append(items, it)
			}
		}
		if len(items) == 0 {
			continue
		}
		taken := false
		for _, p := range providers {
			if !slices.Contains(p.Impl.Types(), t) {
				continue
			}
			taken = true
			rd, ok := store.ReaderFrom(ctx)
			if !ok {
				rd = svc.Store
			}
			out, err := p.Impl.Import(ctx, rd, capabilities.ArchiveImport{
				Scope: scope, Source: plan.Manifest.Source, Items: items, Resources: resources, Data: data,
				Secrets: secretsList, IDs: ids, Domains: req.Domains,
			})
			if err != nil {
				return fail(err)
			}
			plan.Request.Changes = append(plan.Request.Changes, out.Changes...)
			plan.Steps = append(plan.Steps, out.Steps...)
			plan.Skipped = append(plan.Skipped, out.Skipped...)
			for k, v := range out.IDs {
				ids[k] = v
			}
			break
		}
		if !taken {
			for _, it := range items {
				plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: it.Key, Reason: "no module that is on takes " + string(t) + " items"})
			}
		}
	}
	if len(plan.Request.Changes) == 0 {
		return fail(ErrBadArchive.New("reason", "nothing in it can be imported here"))
	}
	return plan, nil
}

// archiveExt is the extension of an archive of a format.
func archiveExt(f system.ArchiveFormat) string {
	switch f {
	case system.FormatTarGz:
		return ".tar.gz"
	case system.FormatTarZst:
		return ".tar.zst"
	}
	return ".tar"
}

// importSecrets reads an archive's secrets: in plain text, or opened with
// the backup key or the identity given.
func (m *Module) importSecrets(ctx context.Context, svc *modules.Services, plan *importPlan, identity string) ([]capabilities.ArchiveSecret, error) {
	s := plan.Manifest.Secrets
	if s == nil {
		return nil, nil
	}
	raw, err := agent.ReadFile.Call(ctx, svc.Agent, agent.ReadFileInput{Path: plan.Dir + "/" + s.File(), MaxBytes: 64 << 20}, agent.CallOptions{})
	if err != nil {
		return nil, ErrBadArchive.New("reason", "its secrets file is missing")
	}
	var file capabilities.ArchiveSecretsFile
	if s.Encryption == capabilities.SecretsNone {
		if err := json.Unmarshal(raw.Content, &file); err != nil {
			return nil, ErrBadArchive.New("reason", "its secrets can't be read")
		}
	} else {
		var ids []age.Identity
		if identity != "" {
			id, err := age.ParseX25519Identity(strings.TrimSpace(identity))
			if err != nil {
				return nil, ErrSecrets.New("reason", "the identity given isn't an age identity")
			}
			ids = append(ids, id)
		}
		if key, err := currentKey(ctx, svc.Store, svc.Secrets); err == nil {
			for _, k := range []string{key.Key, key.Previous} {
				if k == "" {
					continue
				}
				if id, err := keyIdentity(k); err == nil {
					ids = append(ids, id)
				}
			}
		}
		if len(ids) == 0 {
			return nil, ErrSecrets.New("reason", "no key was given to open them")
		}
		if file, err = decryptSecrets(raw.Content, ids...); err != nil {
			return nil, err
		}
	}
	if err := plan.Manifest.ValidateSecrets(file); err != nil {
		return nil, ErrBadArchive.New("reason", err.Error())
	}
	return file.Secrets, nil
}

// importArgs are what an import job does once its change set applied.
type importArgs struct {
	ChangeSet store.ID     `json:"changeSet"`
	Dir       string       `json:"dir"`
	Steps     []agent.Step `json:"steps"`
}

// runImport waits for an import's change set to apply, then puts the
// imported items' data in place, and removes the unpacked archive.
func (m *Module) runImport(ctx context.Context, job *jobs.Job, raw json.RawMessage, r jobs.Reporter) (any, error) {
	var args importArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, err
	}
	svc := m.services()
	if svc == nil {
		return nil, errors.New("the backups module isn't started")
	}
	work := path.Dir(args.Dir)
	defer func() {
		_, _ = agent.RemovePath.Call(context.WithoutCancel(ctx), svc.Agent, agent.RemovePathInput{Path: work, Recursive: true}, agent.CallOptions{})
	}()
	r.Progress(0, 2, "Waiting for the imported resources to be made")
	cs, err := waitChangeSet(ctx, svc, args.ChangeSet)
	if err != nil {
		return nil, err
	}
	if cs.State != changeset.StateApplied {
		return nil, ErrBadArchive.New("reason", "the change that makes its resources ended "+string(cs.State))
	}
	r.Progress(1, 2, "Putting the imported data in place")
	if _, err := agent.Execute(ctx, svc.Agent, args.Steps, agent.CallOptions{}, func(i int, s agent.Step) {
		r.Log(slog.LevelInfo, firstNonEmpty(s.Title, s.Op))
	}); err != nil {
		return nil, err
	}
	r.Progress(2, 2, "The archive is imported")
	return map[string]int{"steps": len(args.Steps)}, nil
}

// waitChangeSet waits for a change set's job to end.
func waitChangeSet(ctx context.Context, svc *modules.Services, id store.ID) (*changeset.ChangeSet, error) {
	type getter interface {
		Get(ctx context.Context, id store.ID) (*changeset.ChangeSet, error)
	}
	g, ok := svc.Pipeline.(getter)
	if !ok {
		return nil, errors.New("the change pipeline can't be asked about change sets here")
	}
	cs, err := g.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if cs.Job != "" && svc.Jobs != nil {
		if _, err := svc.Jobs.Wait(ctx, cs.Job); err != nil {
			return nil, err
		}
	}
	return g.Get(ctx, id)
}

// actorOf is who asks, in a request's context.
func actorOf(ctx context.Context) *auth.Actor {
	a, _ := auth.ActorFrom(ctx)
	return a
}

// serverAdmin reports whether whoever asks may change what the server
// itself keeps, as admins may.
func serverAdmin(ctx context.Context, svc *modules.Services) bool {
	a := actorOf(ctx)
	if a == nil || svc.Authorizer == nil {
		return false
	}
	return svc.Authorizer.Authorize(ctx, a, auth.KindPermission(Policy.Name(), "create"), auth.Target{Scope: store.ServerScope()}) == nil
}
