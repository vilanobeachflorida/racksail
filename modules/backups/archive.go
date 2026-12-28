package backups

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"filippo.io/age"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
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
// Steps write the files of the data of what runs on the panel's own
// server, and Away those of what runs on another server of a cluster,
// there. Left is what isn't in it, since its module couldn't say what an
// archive keeps of it, or said what no archive can hold: the rest is worth
// keeping without it.
type exported struct {
	Manifest capabilities.ArchiveManifest
	Secrets  []capabilities.ArchiveSecret
	Steps    []agent.Step
	Away     map[store.ID]*awayExport
	Left     []notKept
	// taken are the items' keys and the contents' paths so far.
	taken map[string]bool
}

// notKept is a resource an account's archive goes without, by what people
// call it, and why.
type notKept struct {
	What string
	Err  error
}

// meant reports whether the resource can't go along for what it is, which is
// no failure.
func (l notKept) meant() bool {
	var e capabilities.StaysBehindError
	return errors.As(l.Err, &e)
}

// add takes what a module says of a resource, unless an archive can't hold it
// beside what is there.
func (e *exported) add(res *store.Resource, ex capabilities.ArchiveExport, withData bool) error {
	if err := ex.Validate(res.ID); err != nil {
		return err
	}
	var taken []string
	for _, it := range ex.Items {
		taken = append(taken, "item "+it.Key)
	}
	if withData {
		for _, c := range ex.Contents {
			taken = append(taken, "content "+c.Path)
		}
	}
	for _, t := range taken {
		if e.taken[t] {
			return fmt.Errorf("the archive has another %s", t)
		}
	}
	for _, t := range taken {
		e.taken[t] = true
	}
	e.Manifest.Items = append(e.Manifest.Items, ex.Items...)
	e.Secrets = append(e.Secrets, ex.Secrets...)
	if withData {
		e.Manifest.Contents = append(e.Manifest.Contents, ex.Contents...)
	}
	return nil
}

// awayExport is what an archive takes on another server of a cluster: the
// steps that write the files of its resources' data, between the pauses
// their modules ask for, and those files, by their paths in the archive.
type awayExport struct {
	Steps, quiesce, resume []agent.Step
	Files                  []string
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
		Source:  capabilities.ArchiveSource{Product: capabilities.ProductRacksail, Version: updates.Build().Version, Hostname: hostnameOf(ctx, svc.Agent)},
		Account: capabilities.ArchivedAccount{Slug: acct.Spec.Slug, Name: lineOf(acct.Spec.Name, 200)},
	}, Away: map[store.ID]*awayExport{}, taken: map[string]bool{}}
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
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			if err == nil {
				err = out.add(res, ex, withData)
			}
			if err != nil {
				out.Left = append(out.Left, notKept{What: resourceWhat(svc, res), Err: err})
				continue
			}
			if !withData {
				continue
			}
			var q, rs []agent.Step
			if data != nil {
				if b, ok := data.Backup(res.Kind); ok {
					if b.Quiesce != nil {
						if s, err := b.Quiesce(ctx, res); err == nil {
							q = s
						}
					}
					if b.Resume != nil {
						if s, err := b.Resume(ctx, res); err == nil {
							rs = s
						}
					}
				}
			}
			// The data of what runs on another server of the cluster is
			// written there, and brought into the archive after.
			if res.Server != "" && (len(ex.Steps) > 0 || len(ex.Contents) > 0) {
				a := out.Away[res.Server]
				if a == nil {
					a = &awayExport{}
					out.Away[res.Server] = a
				}
				a.Steps = append(a.Steps, ex.Steps...)
				a.quiesce, a.resume = append(a.quiesce, q...), append(a.resume, rs...)
				for _, c := range ex.Contents {
					a.Files = append(a.Files, c.Path)
				}
				continue
			}
			out.Steps = append(out.Steps, ex.Steps...)
			quiesce, resume = append(quiesce, q...), append(resume, rs...)
		}
	}
	for _, it := range out.Manifest.Items {
		if it.Type == capabilities.ItemPlan {
			out.Manifest.Account.Plan = it.Key
		}
	}
	if withData {
		// What was paused goes on also when the archive can't be made.
		out.Steps = slices.Concat(quiesce, out.Steps, agent.Always(resume))
		for _, a := range out.Away {
			a.Steps = slices.Concat(a.quiesce, a.Steps, agent.Always(a.resume))
		}
	}
	return out, nil
}

// exportAway writes the files of the data of what an archive takes on
// another server of a cluster there, in a directory of the archive's own
// like the one on the panel's own server, and brings them into the
// archive, through the panel, which reaches both agents.
func (m *Module) exportAway(ctx context.Context, svc *modules.Services, arc store.ID, dir string, server store.ID, a *awayExport, r jobs.Reporter) error {
	client, err := m.reach(ctx, svc, server)
	if err != nil {
		return err
	}
	defer func() {
		_, _ = agent.RemovePath.Call(context.WithoutCancel(ctx), client, agent.RemovePathInput{Path: dir, Recursive: true}, agent.CallOptions{Owner: arc})
	}()
	if _, err := agent.Execute(ctx, client, []agent.Step{
		agent.RemovePath.Step(agent.RemovePathInput{Path: dir, Recursive: true}),
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: dir + "/data", Mode: 0o700, Parents: true}),
	}, agent.CallOptions{Owner: arc}, nil); err != nil {
		return err
	}
	name := serverName(ctx, svc, server)
	if _, err := agent.Execute(ctx, client, a.Steps, agent.CallOptions{Owner: arc}, func(i int, s agent.Step) {
		r.Log(slog.LevelInfo, firstNonEmpty(s.Title, s.Op), "server", name)
	}); err != nil {
		return err
	}
	return copyFiles(ctx, client, svc.Agent, dir, a.Files, arc)
}

// copyFiles copies files below dir on one server to the same place on
// another, streamed through the panel.
func copyFiles(ctx context.Context, from, to agent.Client, dir string, names []string, owner store.ID) error {
	src, ok := from.(agent.Streamer)
	dst, ok2 := to.(agent.Streamer)
	if !ok || !ok2 {
		return errors.New("the agents can't stream files here")
	}
	for _, name := range names {
		p := path.Join(dir, name)
		if _, err := agent.EnsureDir.Call(ctx, to, agent.EnsureDirInput{Path: path.Dir(p), Mode: 0o700, Parents: true}, agent.CallOptions{Owner: owner}); err != nil {
			return err
		}
		pr, pw := io.Pipe()
		go func() {
			pw.CloseWithError(src.Download(ctx, p, pw))
		}()
		err := dst.Upload(ctx, agent.UploadInput{Path: p, Mode: 0o600}, pr)
		pr.CloseWithError(err)
		if err != nil {
			return fmt.Errorf("copying %s: %w", name, err)
		}
	}
	return nil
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
	for _, s := range list {
		r, err := recipientOf(s)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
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
// secrets they need encrypted to the backup key, in its backup's staging
// on the server client reaches. It answers with the resources whose settings
// aren't among them.
func (m *Module) writeManifest(ctx context.Context, svc *modules.Services, client agent.Client, w scopeWork, dir string) ([]notKept, error) {
	ex, err := m.exportAccount(ctx, svc, w.Scope, dir, false)
	if err != nil {
		return nil, err
	}
	key, err := currentKey(ctx, svc.Store, svc.Secrets)
	if err != nil {
		return nil, err
	}
	if len(ex.Secrets) > 0 {
		ex.Manifest.Secrets = &capabilities.ArchiveSecrets{Encryption: capabilities.SecretsAge, Recipients: []string{key.Recipient}}
	}
	if err := ex.Manifest.Validate(); err != nil {
		return nil, err
	}
	raw, err := json.MarshalIndent(ex.Manifest, "", "  ")
	if err != nil {
		return nil, err
	}
	steps := []agent.Step{agent.WriteFile.Titled("Keep the settings of "+w.Slug+"'s resources", agent.WriteFileInput{Path: dir + "/" + capabilities.ManifestFile, Content: raw, Mode: 0o600})}
	if len(ex.Secrets) > 0 {
		sealed, err := encryptSecrets(capabilities.ArchiveSecretsFile{Format: capabilities.ArchiveFormat, Secrets: ex.Secrets}, []string{key.Recipient})
		if err != nil {
			return nil, err
		}
		steps = append(steps, WriteSecrets.Titled("Keep the secrets of "+w.Slug+"'s resources", SecretsInput{Path: dir + "/" + capabilities.SecretsFileAge, Content: sealed}))
	}
	if _, err := agent.Execute(ctx, client, steps, agent.CallOptions{}, nil); err != nil {
		return nil, err
	}
	return ex.Left, nil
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
	release, err := m.acquire(ctx, r, alone("archive", arc.ID))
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
	if err := m.allBack(ctx, svc, arc.Scope); err != nil {
		return nil, err
	}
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
	for _, server := range sortedServers(ex.Away) {
		if err := m.exportAway(ctx, svc, arc.ID, dir, server, ex.Away[server], r); err != nil {
			return nil, fmt.Errorf("writing the data of what runs on %s: %w", serverName(ctx, svc, server), err)
		}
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
	// The manifest and the secrets go first, so an import reads them
	// without reading through the data.
	first := []string{capabilities.ManifestFile}
	if s := ex.Manifest.Secrets; s != nil {
		first = append(first, s.File())
	}
	if _, err := agent.CreateArchive.Call(ctx, svc.Agent, agent.CreateArchiveInput{
		Root: ArchivesDir, Source: name, Dest: path.Base(archiveFile(arc.ID)), Format: system.FormatTarZst, Mode: 0o600, First: first,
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
	var skipped []string
	for _, l := range ex.Left {
		skipped = append(skipped, l.What+": "+m.said(l.Err))
	}
	found(ctx, m, arc.ID, func(f *archiveFacts) {
		f.State, f.Error = StateDone, ""
		f.SizeBytes, f.SHA256 = sum.Files[0].Size, sum.Files[0].SHA256
		f.Items, f.Made, f.Expires, f.Skipped = len(ex.Manifest.Items), now, now.Add(keep), skipped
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

// importPlan is an archive planned for an import: read without unpacking
// anything, which the import's job does once its change set is submitted.
type importPlan struct {
	// ID names the import, as the module keeps it.
	ID store.ID
	// Dir is where the job unpacks the archive, in a directory of the
	// import's own in the backups' work, which nobody but root reaches.
	Dir      string
	Size     int64
	Manifest capabilities.ArchiveManifest
	// ManifestSum and SecretsSum are the SHA-256 of the manifest and the
	// secrets file planned with, which the job checks the unpacked ones
	// against, since the file the archive came from may change meanwhile.
	ManifestSum string
	SecretsSum  string
	// Bytes and Entries are what the archive unpacks to as its manifest
	// says, and all the job lets it unpack to.
	Bytes   int64
	Entries int
	Request changeset.Request
	Steps   []agent.Step
	Skipped []capabilities.SkippedItem
	Notes   []capabilities.ItemNote
}

// maxArchiveMeta bounds an archive's manifest and its secrets file.
const maxArchiveMeta = 64 << 20

// diskMeter is the hosting module's meter of the space an account's files
// take, whose limit an import into the account is held to.
const diskMeter = "hosting.disk"

// importRoom is how much an import may take: what the filesystem of the
// backups' work has to spare beyond what the server keeps free, which
// holds the archive's copy and what it unpacks to, and what the account's
// plan leaves of its disk space, when the plan limits it.
type importRoom struct {
	Server int64
	Plan   int64
	ByPlan bool
}

// most is the most an archive may unpack to.
func (r importRoom) most() int64 {
	if r.ByPlan {
		return max(min(r.Server, r.Plan), 1)
	}
	return max(r.Server, 1)
}

// check refuses an archive that unpacks to bytes, whose copy is size.
func (r importRoom) check(bytes, size int64) error {
	if r.ByPlan && bytes > r.Plan {
		return ErrImportTooBig.New("size", sizeText(bytes), "over", "no", "room", sizeText(r.Plan), "limit", "plan")
	}
	if bytes > r.Server-size {
		return ErrImportTooBig.New("size", sizeText(bytes), "over", "no", "room", sizeText(max(r.Server-size, 0)), "limit", "server")
	}
	return nil
}

// roomForImport measures the room an import into scope has.
func roomForImport(ctx context.Context, svc *modules.Services, scope store.Scope) (importRoom, error) {
	room := importRoom{Server: system.DefaultArchiveMaxBytes}
	if m, err := agent.GetMetrics.Call(ctx, svc.Agent, agent.MetricsInput{}, agent.CallOptions{}); err == nil {
		var fs *system.FSUsage
		for i, f := range m.System.Filesystems {
			if (f.Mount == "/" || underAny(ArchivesDir, []string{f.Mount})) && (fs == nil || len(f.Mount) > len(fs.Mount)) {
				fs = &m.System.Filesystems[i]
			}
		}
		if fs != nil {
			room.Server = max(fs.FreeBytes-agent.KeptFree(fs.SizeBytes), 0)
		}
	}
	if scope.Level != store.ScopeAccount {
		return room, nil
	}
	plans, err := capabilities.Plans.Get(svc.Capabilities)
	if err != nil {
		return room, nil
	}
	p, has, err := plans.Plan(ctx, svc.Store, scope.ID)
	if err != nil {
		return room, err
	}
	limit, ok := p.Limits[diskMeter]
	if !has || !ok {
		return room, nil
	}
	used, err := usageOf(ctx, svc, scope.ID, diskMeter)
	if err != nil {
		return room, err
	}
	room.Plan, room.ByPlan = max(limit-used, 0), true
	return room, nil
}

// usageOf is an account's usage on a meter, as the module that measures
// it last did, and 0 when no module that is on measures it.
func usageOf(ctx context.Context, svc *modules.Services, acct store.ID, meter string) (int64, error) {
	for _, u := range capabilities.Usage.All(svc.Capabilities) {
		if !slices.ContainsFunc(u.Impl.Meters(), func(m capabilities.UsageMeter) bool { return m.Name == meter }) {
			continue
		}
		got, err := u.Impl.Usage(ctx, svc.Store, acct)
		if err != nil {
			return 0, err
		}
		for _, x := range got {
			if x.Meter == meter {
				return x.Value, nil
			}
		}
	}
	return 0, nil
}

// planImport reads an archive's manifest and secrets out of it, checks
// them, and asks each module to turn the items it takes into changes in
// the account, and steps that put their data in place once the job has
// unpacked it and the changes have applied. It writes nothing: what the
// archive unpacks to is only unpacked by the job, and only as much as its
// manifest says, within the room the import has.
func (m *Module) planImport(ctx context.Context, svc *modules.Services, scope store.Scope, req ImportRequest) (*importPlan, error) {
	format := system.FormatOf(req.Path)
	if checkPath(req.Path) != nil || !underAny(req.Path, restoreRoots) || format == "" || format == system.FormatZip {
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
		// What an import puts in place goes on the panel's own server.
		if acct.Server != "" {
			return nil, ErrImportAway.New("what", "Account "+acct.Spec.Slug, "server", serverName(ctx, svc, acct.Server))
		}
	}
	room, err := roomForImport(ctx, svc, scope)
	if err != nil {
		return nil, err
	}
	read := func(name string) ([]byte, int64, error) {
		out, err := ReadArchive.Call(ctx, svc.Agent, ReadArchiveInput{
			Path: req.Path, Format: format, Names: []string{name}, MaxRead: maxArchiveMeta,
			MaxBytes: room.most(), MaxEntries: system.DefaultArchiveMaxEntries,
		}, agent.CallOptions{})
		switch {
		case err != nil:
			return nil, 0, ErrBadArchive.New("reason", m.said(err))
		case out.TooBig:
			limit := "server"
			if room.ByPlan && room.Plan < room.Server {
				limit = "plan"
			}
			// Reading stopped there, so all that is known is that it unpacks
			// to more.
			return nil, 0, ErrImportTooBig.New("size", sizeText(room.most()), "over", "yes", "room", sizeText(room.most()), "limit", limit)
		}
		raw, ok := out.Files[name]
		if !ok {
			return nil, 0, ErrBadArchive.New("reason", "it has no "+name+" at its top")
		}
		return raw, out.Size, nil
	}
	raw, size, err := read(capabilities.ManifestFile)
	if err != nil {
		return nil, err
	}
	id := store.NewID("bkimp")
	plan := &importPlan{ID: id, Dir: ArchivesDir + "/import-" + idPart(id) + "/unpacked", Size: size, ManifestSum: sha256Hex(raw)}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&plan.Manifest); err != nil {
		return nil, ErrBadArchive.New("reason", "its manifest can't be read: "+err.Error())
	}
	if err := plan.Manifest.Validate(); err != nil {
		return nil, ErrBadArchive.New("reason", err.Error())
	}
	plan.Bytes, plan.Entries = int64(len(raw)), 1
	var secretsRaw []byte
	if s := plan.Manifest.Secrets; s != nil {
		if secretsRaw, _, err = read(s.File()); err != nil {
			return nil, err
		}
		plan.SecretsSum = sha256Hex(secretsRaw)
		plan.Bytes, plan.Entries = plan.Bytes+int64(len(secretsRaw)), plan.Entries+1
	}
	dirs := map[string]bool{}
	for _, c := range plan.Manifest.Contents {
		if c.Size < 0 || c.Size > system.DefaultArchiveMaxBytes {
			return nil, ErrBadArchive.New("reason", c.Path+" has a size no file has")
		}
		plan.Bytes += c.Size
		plan.Entries++
		for d := path.Dir(c.Path); d != "." && !dirs[d]; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	// Directories are entries too, and archives may hold one for their
	// top and a header or two of their own.
	plan.Entries += len(dirs) + 8
	if err := room.check(plan.Bytes, plan.Size); err != nil {
		return nil, err
	}
	secretsList, err := m.importSecrets(ctx, svc, &plan.Manifest, secretsRaw, req.Identity)
	if err != nil {
		return nil, err
	}
	data, err := plan.Manifest.ImportData(plan.Dir)
	if err != nil {
		return nil, ErrBadArchive.New("reason", err.Error())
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
				return nil, err
			}
			plan.Request.Changes = append(plan.Request.Changes, out.Changes...)
			plan.Steps = append(plan.Steps, out.Steps...)
			plan.Skipped = append(plan.Skipped, out.Skipped...)
			plan.Notes = append(plan.Notes, out.Notes...)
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
		return nil, ErrBadArchive.New("reason", "nothing in it can be imported here")
	}
	return plan, nil
}

// sha256Hex is the SHA-256 of b, in hex.
func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// sizeText writes a size for people, such as 1.5 GiB.
func sizeText(n int64) string {
	if n < 1024 {
		return strconv.FormatInt(n, 10) + " bytes"
	}
	v, unit := float64(n)/1024, 0
	for v >= 1024 && unit < 4 {
		v /= 1024
		unit++
	}
	return strings.TrimSuffix(strconv.FormatFloat(v, 'f', 1, 64), ".0") + " " + []string{"KiB", "MiB", "GiB", "TiB", "PiB"}[unit]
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

// importSecrets reads an archive's secrets file, raw: in plain text, or
// opened with the identity given, the backup key or a key it replaced.
func (m *Module) importSecrets(ctx context.Context, svc *modules.Services, manifest *capabilities.ArchiveManifest, raw []byte, identity string) ([]capabilities.ArchiveSecret, error) {
	s := manifest.Secrets
	if s == nil {
		return nil, nil
	}
	var file capabilities.ArchiveSecretsFile
	if s.Encryption == capabilities.SecretsNone {
		if err := json.Unmarshal(raw, &file); err != nil {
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
			ids = append(ids, key.identities()...)
		}
		if len(ids) == 0 {
			return nil, ErrSecrets.New("reason", "no key was given to open them")
		}
		var err error
		if file, err = decryptSecrets(raw, ids...); err != nil {
			return nil, err
		}
	}
	if err := manifest.ValidateSecrets(file); err != nil {
		return nil, ErrBadArchive.New("reason", err.Error())
	}
	return file.Secrets, nil
}

// importArgs are what an import's job unpacks and does once its change
// set applied.
type importArgs struct {
	ChangeSet store.ID `json:"changeSet"`
	// Source is the archive's file, which the job copies before it
	// unpacks it, Size its size when it was planned, and Format its
	// format.
	Source string               `json:"source"`
	Size   int64                `json:"size"`
	Format system.ArchiveFormat `json:"format"`
	// Dir is where the archive is unpacked.
	Dir         string       `json:"dir"`
	ManifestSum string       `json:"manifestSum"`
	SecretsSum  string       `json:"secretsSum,omitempty"`
	Bytes       int64        `json:"bytes"`
	Entries     int          `json:"entries"`
	Steps       []agent.Step `json:"steps"`
}

// importArgsOf are what an import's job needs of its plan.
func importArgsOf(plan *importPlan, source string, cs store.ID) importArgs {
	return importArgs{
		ChangeSet: cs, Source: source, Size: plan.Size, Format: system.FormatOf(source), Dir: plan.Dir,
		ManifestSum: plan.ManifestSum, SecretsSum: plan.SecretsSum, Bytes: plan.Bytes, Entries: plan.Entries, Steps: plan.Steps,
	}
}

// runImport copies an import's archive into its directory, unpacks it no
// further than its manifest says and checks it is the archive that was
// planned, then waits for the import's change set to apply and puts the
// imported items' data in place. An archive that turns out not to be what
// was planned leaves nothing behind: its change set is undone.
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
	if path.Base(args.Dir) != "unpacked" || path.Dir(work) != ArchivesDir || !strings.HasPrefix(path.Base(work), "import-") {
		return nil, fmt.Errorf("an import unpacks into a directory of its own under %s, not %s", ArchivesDir, args.Dir)
	}
	defer func() {
		_, _ = agent.RemovePath.Call(context.WithoutCancel(ctx), svc.Agent, agent.RemovePathInput{Path: work, Recursive: true}, agent.CallOptions{})
	}()
	r.Progress(0, 4, "Unpacking the archive")
	if err := m.unpackImport(ctx, svc, job.Scope, args); err != nil {
		if !errors.Is(err, context.Canceled) {
			m.undoImport(ctx, svc, args.ChangeSet, "undo-"+string(job.ID))
		}
		return nil, err
	}
	r.Progress(1, 4, "Waiting for the imported resources to be made")
	cs, err := waitChangeSet(ctx, svc, args.ChangeSet)
	if err != nil {
		return nil, err
	}
	if cs.State != changeset.StateApplied {
		return nil, ErrBadArchive.New("reason", "the change that makes its resources ended "+string(cs.State))
	}
	r.Progress(2, 4, "Putting the imported data in place")
	if _, err := agent.Execute(ctx, svc.Agent, args.Steps, agent.CallOptions{}, func(i int, s agent.Step) {
		r.Log(slog.LevelInfo, firstNonEmpty(s.Title, s.Op))
	}); err != nil {
		return nil, err
	}
	r.Progress(4, 4, "The archive is imported")
	return map[string]int{"steps": len(args.Steps)}, nil
}

// unpackImport copies an import's archive into the import's directory and
// unpacks it there, within the room the import has and no further than
// its manifest says, and checks that what it unpacked to is what was
// planned: the same manifest and secrets, and every file the manifest
// lists, as it describes it.
func (m *Module) unpackImport(ctx context.Context, svc *modules.Services, scope store.Scope, args importArgs) error {
	room, err := roomForImport(ctx, svc, scope)
	if err != nil {
		return err
	}
	// The account's own use has grown by what it has already imported
	// meanwhile, so only the server's room is measured again.
	room.ByPlan = false
	if err := room.check(args.Bytes, args.Size); err != nil {
		return err
	}
	work := path.Dir(args.Dir)
	staged := work + "/archive" + archiveExt(args.Format)
	if _, err := agent.Execute(ctx, svc.Agent, []agent.Step{
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: args.Dir, Mode: 0o700, Parents: true}),
	}, agent.CallOptions{}, nil); err != nil {
		return err
	}
	streamer, ok := svc.Agent.(agent.Streamer)
	if !ok {
		return errors.New("the agent can't move files here")
	}
	// The copy stops a byte past the size planned, so an archive that grew
	// meanwhile is found out without copying all of it.
	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(streamer.Download(ctx, args.Source, pw)) }()
	counted := &countingReader{r: io.LimitReader(pr, args.Size+1)}
	err = streamer.Upload(ctx, agent.UploadInput{Path: staged, Mode: 0o600}, counted)
	pr.CloseWithError(errors.New("the copy ended"))
	if err != nil {
		return ErrBadArchive.New("reason", m.said(err))
	}
	if counted.n != args.Size {
		return ErrBadArchive.New("reason", "it changed since the import was planned")
	}
	if _, err := agent.ExtractArchive.Call(ctx, svc.Agent, agent.ExtractArchiveInput{
		Root: work, Archive: path.Base(staged), Dest: path.Base(args.Dir), Format: args.Format, Merge: true,
		MaxBytes: args.Bytes, MaxEntries: args.Entries,
	}, agent.CallOptions{}); err != nil {
		return ErrBadArchive.New("reason", m.said(err))
	}
	if _, err := agent.RemovePath.Call(ctx, svc.Agent, agent.RemovePathInput{Path: staged}, agent.CallOptions{}); err != nil {
		return err
	}
	raw, err := agent.ReadFile.Call(ctx, svc.Agent, agent.ReadFileInput{Path: args.Dir + "/" + capabilities.ManifestFile, MaxBytes: maxArchiveMeta}, agent.CallOptions{})
	if err != nil || sha256Hex(raw.Content) != args.ManifestSum {
		return ErrBadArchive.New("reason", "its manifest changed since the import was planned")
	}
	var manifest capabilities.ArchiveManifest
	if err := json.Unmarshal(raw.Content, &manifest); err != nil {
		return ErrBadArchive.New("reason", "its manifest can't be read: "+err.Error())
	}
	if s := manifest.Secrets; s != nil {
		got, err := agent.ReadFile.Call(ctx, svc.Agent, agent.ReadFileInput{Path: args.Dir + "/" + s.File(), MaxBytes: maxArchiveMeta}, agent.CallOptions{})
		if err != nil || sha256Hex(got.Content) != args.SecretsSum {
			return ErrBadArchive.New("reason", "its secrets changed since the import was planned")
		}
	}
	var names []string
	for _, c := range manifest.Contents {
		names = append(names, c.Path)
	}
	if len(names) == 0 {
		return nil
	}
	sums, err := HashFiles.Call(ctx, svc.Agent, HashInput{Dir: args.Dir, Names: names}, agent.CallOptions{})
	if err != nil {
		return ErrBadArchive.New("reason", "a file its manifest lists is missing: "+m.said(err))
	}
	for i, c := range manifest.Contents {
		if sums.Files[i].SHA256 != c.SHA256 || sums.Files[i].Size != c.Size {
			return ErrBadArchive.New("reason", c.Path+" isn't the file its manifest describes")
		}
	}
	return nil
}

// undoImport undoes the change set of an import whose archive turned out
// not to be the one planned, once it has applied, so the resources it
// made without their data go again.
func (m *Module) undoImport(ctx context.Context, svc *modules.Services, id store.ID, key string) {
	ctx = context.WithoutCancel(ctx)
	cs, err := waitChangeSet(ctx, svc, id)
	if err == nil && (cs.State == changeset.StateApplied || cs.State == changeset.StateFailed) {
		_, err = svc.Pipeline.Undo(ctx, changeset.UndoRequest{Actor: systemActor(), ChangeSet: id, IdempotencyKey: key})
	}
	if err != nil && svc.Log != nil {
		svc.Log.Warn("undoing an import whose archive isn't the one planned", "changeSet", id, "error", err)
	}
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
