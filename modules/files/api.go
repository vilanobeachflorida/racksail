package files

import (
	"context"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// tag groups the module's operations in the API's documentation.
const tag = "Files and terminal"

// maxEdit is the largest file the editor opens.
const maxEdit = 2 << 20

// RegisterAPI implements modules.APIProvider: the file manager, uploads,
// the terminal and its log.
func (m *Module) RegisterAPI(a huma.API, svc *modules.Services) {
	m.use(svc)
	m.registerBrowse(a)
	m.registerChanges(a)
	m.registerTrash(a)
	m.registerUploads(a)
	m.registerTerminals(a)
	m.registerSessions(a)
	m.registerKeys(a)
}

// AccountParam names the account whose files an operation works on.
type AccountParam struct {
	Account store.ID `path:"account" doc:"The account whose files these are"`
}

// PathQuery names a path of an account's files.
type PathQuery struct {
	AccountParam
	Path string `query:"path" maxLength:"4096" doc:"A path within the account's files; the account's folder when left out"`
}

// fileOp is a file operation as the API runs it: the account, the agent
// of the server its files are on and who asks.
type fileOp struct {
	svc    *modules.Services
	acct   *store.Object[account.AccountSpec, account.AccountStatus]
	actor  *auth.Actor
	client agent.Client
}

func (f fileOp) slug() string { return f.acct.Spec.Slug }

func (f fileOp) input() accountInput { return accountInput{Account: f.slug()} }

func (f fileOp) path(p string) PathInput { return PathInput{accountInput: f.input(), Path: p} }

// begin checks that the caller may use an account's files with perm and
// that writes may reach them now.
func (m *Module) begin(ctx context.Context, id store.ID, perm auth.Permission) (fileOp, error) {
	svc := m.services()
	actor, err := api.Actor(ctx)
	if err != nil {
		return fileOp{}, err
	}
	acct, err := m.accountFor(ctx, svc, id, perm)
	if err != nil {
		return fileOp{}, err
	}
	if perm == PermWrite {
		if err := m.checkWritable(ctx, svc, acct, actor); err != nil {
			return fileOp{}, err
		}
	}
	client, err := agentFor(ctx, svc, acct)
	if err != nil {
		return fileOp{}, err
	}
	return fileOp{svc: svc, acct: acct, actor: actor, client: client}, nil
}

// checkWritable keeps a suspended account's files as they are, except for
// the server's admins and the account's reseller, who may need to fix
// them.
func (m *Module) checkWritable(ctx context.Context, svc *modules.Services, acct *store.Object[account.AccountSpec, account.AccountStatus], actor *auth.Actor) error {
	err := m.checkHeld(ctx, svc, acct.ID)
	if err == nil {
		return nil
	}
	above := []store.Scope{store.ServerScope()}
	if acct.Spec.Reseller != "" {
		above = append(above, store.ResellerScope(acct.Spec.Reseller))
	}
	for _, scope := range above {
		if svc.Authorizer.Authorize(ctx, actor, PermWrite, auth.Target{Scope: scope}) == nil {
			return nil
		}
	}
	return err
}

// cleanPath checks a path the API was given.
func cleanPath(field, p string) (string, error) {
	clean, err := cleanDir(p)
	if err != nil {
		return "", i18n.Invalid(i18n.Field(field, ErrBadPath, "path", p))
	}
	return clean, nil
}

// audit records a change of an account's files in the audit log.
func (m *Module) audit(ctx context.Context, f fileOp, action, summary string, err error) {
	if f.svc == nil || f.svc.Audit == nil {
		return
	}
	r := events.AuditRecord{
		Actor: *f.actor, Action: action, Kind: account.Kind.Name(), Subject: f.acct.ID, Scope: store.AccountScope(f.acct.ID),
		Outcome: events.OutcomeSuccess, Summary: summary,
	}
	if err != nil {
		r.Outcome, r.Reason = events.OutcomeFailed, i18n.From(err).Message
	}
	if rerr := f.svc.Audit.Record(ctx, r); rerr != nil {
		m.log().Warn("recording a change of files", "error", rerr)
	}
}

type listingOutput struct{ Body Listing }

type entryOutput struct{ Body Entry }

// FileText is a file as the editor opens it.
type FileText struct {
	Path    string    `json:"path" doc:"The file, within the account's files"`
	Size    int64     `json:"size" doc:"Its size in bytes"`
	ModTime time.Time `json:"modTime" doc:"When it last changed"`
	SHA256  string    `json:"sha256,omitempty" doc:"The SHA-256 of what it holds, which saving it says it started from"`
	// Content is the text, empty for a binary file or one larger than
	// the editor opens.
	Content  string `json:"content" doc:"What it holds, as text; empty for a binary file or one too large to edit"`
	Binary   bool   `json:"binary,omitempty" doc:"Whether it holds something other than text"`
	TooLarge bool   `json:"tooLarge,omitempty" doc:"Whether it is larger than the 2 MiB the editor opens"`
	Writable bool   `json:"writable" doc:"Whether the account's user may change it"`
	// Version is the snapshot read, when one was.
	Version string `json:"version,omitempty" doc:"The snapshot it was read from"`
}

type textOutput struct{ Body FileText }

type contentQuery struct {
	PathQuery
	Version string `query:"version" maxLength:"1024" doc:"A snapshot to read the file from, as listFilesVersions lists them"`
}

type searchQuery struct {
	PathQuery
	Name  string `query:"name" maxLength:"200" doc:"Part of the names to find, or a pattern with * and ?"`
	Text  string `query:"text" maxLength:"200" doc:"Text the files must hold"`
	Limit int    `query:"limit" minimum:"0" maximum:"500" doc:"How many results to return; 200 when left out"`
}

type searchOutput struct{ Body SearchResult }

type versionsOutput struct{ Body VersionList }

// Diff compares a file with a snapshot of it.
type Diff struct {
	Path    string     `json:"path" doc:"The file"`
	Version string     `json:"version" doc:"The snapshot it is compared with"`
	Taken   time.Time  `json:"taken" doc:"When the snapshot was taken"`
	Same    bool       `json:"same,omitempty" doc:"Whether the file is as the snapshot has it"`
	Binary  bool       `json:"binary,omitempty" doc:"Whether either holds something other than text, which isn't compared line by line"`
	Large   bool       `json:"large,omitempty" doc:"Whether they are too large, or differ too much, to compare line by line"`
	Gone    bool       `json:"gone,omitempty" doc:"Whether the file isn't there any more, so all of it is the snapshot's"`
	Added   int        `json:"added" doc:"How many lines the file has that the snapshot doesn't"`
	Removed int        `json:"removed" doc:"How many lines the snapshot has that the file doesn't"`
	Hunks   []DiffHunk `json:"hunks" doc:"The stretches that changed"`
}

type diffOutput struct{ Body Diff }

type downloadQuery struct {
	PathQuery
	Version string `query:"version" maxLength:"1024" doc:"A snapshot to download the file from"`
	Inline  bool   `query:"inline" doc:"Show the file in the browser, for previews, rather than save it; only for kinds of file the browser shows safely"`
}

func (m *Module) registerBrowse(a huma.API) {
	read := func(id, method, p, summary, description, operation string) huma.Operation {
		op := huma.Operation{OperationID: id, Method: method, Path: api.Prefix + p, Tags: []string{tag}, Security: api.Protected, Summary: summary, Description: description}
		api.Describe(&op, api.Info{Kind: account.Kind.Name(), Operation: operation, Permission: string(PermRead), Risk: store.RiskRead})
		return op
	}

	huma.Register(a, read("listFilesEntries", http.MethodGet, "/files/accounts/{account}/entries", "List a folder of an account's files",
		"Lists what a folder of an account's files holds, folders first, as the account's own user sees it. Symbolic links are shown, never followed.",
		"list files"), func(ctx context.Context, in *PathQuery) (*listingOutput, error) {
		f, err := m.begin(ctx, in.Account, PermRead)
		if err != nil {
			return nil, err
		}
		p, err := cleanPath("path", in.Path)
		if err != nil {
			return nil, err
		}
		out, err := List.Call(ctx, f.client, f.path(p), agent.CallOptions{})
		if err != nil {
			return nil, err
		}
		return &listingOutput{Body: out}, nil
	})

	huma.Register(a, read("getFilesEntry", http.MethodGet, "/files/accounts/{account}/entry", "Describe a file of an account",
		"Describes one file or folder of an account's files: its size, permissions, owner and when it changed.", "describe file"),
		func(ctx context.Context, in *PathQuery) (*entryOutput, error) {
			f, err := m.begin(ctx, in.Account, PermRead)
			if err != nil {
				return nil, err
			}
			p, err := cleanPath("path", in.Path)
			if err != nil {
				return nil, err
			}
			out, err := Stat.Call(ctx, f.client, f.path(p), agent.CallOptions{})
			if err != nil {
				return nil, err
			}
			return &entryOutput{Body: out}, nil
		})

	huma.Register(a, read("readFilesContent", http.MethodGet, "/files/accounts/{account}/content", "Open a file of an account for editing",
		"Reads a text file of up to 2 MiB for the editor, with the SHA-256 that saving it says it started from, from the account's files or a snapshot of them. "+
			"A binary or larger file says so instead of what it holds.", "open file"),
		func(ctx context.Context, in *contentQuery) (*textOutput, error) {
			f, err := m.begin(ctx, in.Account, PermRead)
			if err != nil {
				return nil, err
			}
			p, err := cleanPath("path", in.Path)
			if err != nil {
				return nil, err
			}
			if in.Version != "" {
				if _, err := m.version(ctx, f, p, in.Version); err != nil {
					return nil, err
				}
			}
			out, err := m.readText(ctx, f, p, in.Version)
			if err != nil {
				return nil, err
			}
			return &textOutput{Body: out}, nil
		})

	huma.Register(a, read("searchFiles", http.MethodGet, "/files/accounts/{account}/search", "Search an account's files",
		"Finds files and folders below a folder whose names match, or text files that hold some text, ignoring case, as the account's user may read them.",
		"search files"), func(ctx context.Context, in *searchQuery) (*searchOutput, error) {
		f, err := m.begin(ctx, in.Account, PermRead)
		if err != nil {
			return nil, err
		}
		p, err := cleanPath("path", in.Path)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(in.Name) == "" && strings.TrimSpace(in.Text) == "" {
			return nil, i18n.Invalid(i18n.Field("name", i18n.ErrRequired))
		}
		out, err := Search.Call(ctx, f.client, SearchInput{PathInput: f.path(p), Name: strings.TrimSpace(in.Name), Text: in.Text, Limit: in.Limit}, agent.CallOptions{})
		if err != nil {
			return nil, err
		}
		return &searchOutput{Body: out}, nil
	})

	huma.Register(a, read("listFilesVersions", http.MethodGet, "/files/accounts/{account}/versions", "List the snapshots of an account's file",
		"Lists the snapshots that hold a file, the latest first: those taken before risky changes and by backups, to compare the file with.",
		"list versions"), func(ctx context.Context, in *PathQuery) (*versionsOutput, error) {
		f, err := m.begin(ctx, in.Account, PermRead)
		if err != nil {
			return nil, err
		}
		p, err := cleanPath("path", in.Path)
		if err != nil {
			return nil, err
		}
		out, err := Versions.Call(ctx, f.client, f.path(p), agent.CallOptions{})
		if err != nil {
			return nil, err
		}
		return &versionsOutput{Body: out}, nil
	})

	huma.Register(a, read("diffFilesVersion", http.MethodGet, "/files/accounts/{account}/diff", "Compare a file with a snapshot",
		"Compares a text file of an account, line by line, with how a snapshot has it: the latest snapshot that holds it, or the one asked for.",
		"compare file"), func(ctx context.Context, in *contentQuery) (*diffOutput, error) {
		f, err := m.begin(ctx, in.Account, PermRead)
		if err != nil {
			return nil, err
		}
		p, err := cleanPath("path", in.Path)
		if err != nil {
			return nil, err
		}
		out, err := m.diff(ctx, f, p, in.Version)
		if err != nil {
			return nil, err
		}
		return &diffOutput{Body: out}, nil
	})

	download := read("downloadFilesFile", http.MethodGet, "/files/accounts/{account}/download", "Download a file of an account",
		"Answers with what a file of an account holds, or a snapshot of it, to save or, with inline, for the browser to show as a preview: "+
			"images, PDF documents, audio, video and plain text. Other kinds are always saved.", "download file")
	download.Responses = map[string]*huma.Response{"200": {Description: "What the file holds", Content: map[string]*huma.MediaType{"application/octet-stream": {Schema: &huma.Schema{Type: "string", Format: "binary"}}}}}
	huma.Register(a, download, func(ctx context.Context, in *downloadQuery) (*huma.StreamResponse, error) {
		f, err := m.begin(ctx, in.Account, PermRead)
		if err != nil {
			return nil, err
		}
		p, err := cleanPath("path", in.Path)
		if err != nil {
			return nil, err
		}
		if in.Version != "" {
			if _, err := m.version(ctx, f, p, in.Version); err != nil {
				return nil, err
			}
		}
		// The first piece is read before the answer starts, so what can't be
		// read is an error rather than a cut-off download.
		first, err := Read.Call(ctx, f.client, ReadInput{PathInput: f.path(p), Version: in.Version}, agent.CallOptions{})
		if err != nil {
			return nil, err
		}
		return &huma.StreamResponse{Body: func(hc huma.Context) {
			m.stream(ctx, hc, f, p, in.Version, in.Inline, first)
		}}, nil
	})
}

// version finds a snapshot of a file among those files.Versions lists:
// the one asked for, or the latest when id is empty. A file is only ever
// read from a snapshot the listing offers.
func (m *Module) version(ctx context.Context, f fileOp, p, id string) (Version, error) {
	versions, err := Versions.Call(ctx, f.client, f.path(p), agent.CallOptions{})
	if err != nil {
		return Version{}, err
	}
	for _, v := range versions.Versions {
		if id == "" || v.ID == id {
			return v, nil
		}
	}
	return Version{}, ErrVersion.New("path", p)
}

// readText reads a file for the editor, as it is or, when version names
// one the listing offered, as a snapshot has it.
func (m *Module) readText(ctx context.Context, f fileOp, p, version string) (FileText, error) {
	entry, err := Stat.Call(ctx, f.client, f.path(p), agent.CallOptions{})
	if err != nil && version == "" {
		return FileText{}, err
	}
	out := FileText{Path: p, Writable: entry.Writable && version == "", Version: version}
	if version == "" && entry.Type != "file" {
		return FileText{}, ErrNotFile.New("path", shown(p))
	}
	if version == "" && entry.Size > maxEdit {
		out.Size, out.ModTime, out.TooLarge = entry.Size, entry.ModTime, true
		return out, nil
	}
	c, err := Read.Call(ctx, f.client, ReadInput{PathInput: f.path(p), Length: maxEdit + 1, Version: version}, agent.CallOptions{})
	if err != nil {
		return FileText{}, err
	}
	out.Size, out.ModTime, out.SHA256 = c.Size, c.ModTime, c.SHA256
	switch {
	case c.Size > maxEdit:
		out.TooLarge, out.SHA256 = true, ""
	case c.Binary || !utf8.Valid(c.Content):
		out.Binary = true
	default:
		out.Content = string(c.Content)
	}
	return out, nil
}

// diff compares a file with a snapshot of it.
func (m *Module) diff(ctx context.Context, f fileOp, p, version string) (Diff, error) {
	v, err := m.version(ctx, f, p, version)
	if err != nil {
		return Diff{}, err
	}
	out := Diff{Path: p, Version: v.ID, Taken: v.Taken, Hunks: []DiffHunk{}}
	before, err := m.readText(ctx, f, p, v.ID)
	if err != nil {
		return Diff{}, err
	}
	now, err := m.readText(ctx, f, p, "")
	switch {
	case ErrFileNotFound.Is(err) || errors.Is(err, system.ErrNotFound):
		out.Gone = true
	case err != nil:
		return Diff{}, err
	}
	switch {
	case before.Binary || now.Binary:
		out.Binary, out.Same = true, !out.Gone && before.SHA256 != "" && before.SHA256 == now.SHA256
		return out, nil
	case before.TooLarge || now.TooLarge:
		out.Large = true
		return out, nil
	}
	if !out.Gone && before.SHA256 == now.SHA256 {
		out.Same = true
		return out, nil
	}
	hunks, added, removed, ok := diffText(before.Content, now.Content)
	if !ok {
		out.Large = true
		return out, nil
	}
	out.Hunks, out.Added, out.Removed = hunks, added, removed
	if out.Hunks == nil {
		out.Hunks = []DiffHunk{}
	}
	return out, nil
}

// previewTypes are what a preview may show in the browser: kinds whose
// viewers run nothing from the file.
var previewTypes = map[string]string{
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp",
	".avif": "image/avif", ".bmp": "image/bmp", ".ico": "image/x-icon", ".pdf": "application/pdf",
	".mp3": "audio/mpeg", ".ogg": "audio/ogg", ".wav": "audio/wav", ".flac": "audio/flac", ".m4a": "audio/mp4",
	".mp4": "video/mp4", ".webm": "video/webm", ".mov": "video/quicktime", ".txt": "text/plain; charset=utf-8",
	".log": "text/plain; charset=utf-8", ".csv": "text/plain; charset=utf-8", ".md": "text/plain; charset=utf-8",
}

// stream writes a file to the answer piece by piece. Each piece is read
// as the account's user may, so a file swapped for another midway is never
// read past what that user could.
func (m *Module) stream(ctx context.Context, hc huma.Context, f fileOp, p, version string, inline bool, first FileContent) {
	name := path.Base(p)
	ctype, show := previewTypes[strings.ToLower(path.Ext(name))]
	if !inline || !show {
		ctype = "application/octet-stream"
		hc.SetHeader("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	} else {
		hc.SetHeader("Content-Disposition", mime.FormatMediaType("inline", map[string]string{"filename": name}))
	}
	hc.SetHeader("Content-Type", ctype)
	hc.SetHeader("Content-Length", strconv.FormatInt(first.Size, 10))
	hc.SetHeader("X-Content-Type-Options", "nosniff")
	hc.SetHeader("Content-Security-Policy", "default-src 'none'; img-src 'self'; media-src 'self'; style-src 'unsafe-inline'; sandbox")
	hc.SetHeader("Cache-Control", "private, no-store")
	hc.SetStatus(http.StatusOK)
	w := hc.BodyWriter()
	if _, err := w.Write(first.Content); err != nil {
		return
	}
	offset := int64(len(first.Content))
	for offset < first.Size {
		c, err := Read.Call(ctx, f.client, ReadInput{PathInput: f.path(p), Offset: offset, Version: version}, agent.CallOptions{})
		if err != nil || len(c.Content) == 0 {
			m.log().Warn("a download was cut short", "path", p, "error", err)
			panic(http.ErrAbortHandler)
		}
		if _, err := w.Write(c.Content); err != nil {
			return
		}
		offset += int64(len(c.Content))
	}
}

// Change bodies.

type filesSaveInput struct {
	api.KeyedParams
	AccountParam
	Body struct {
		Path    string `json:"path" maxLength:"4096" doc:"The file, within the account's files"`
		Content string `json:"content" maxLength:"16777216" doc:"What it holds now"`
		// Expect is what the editor started from.
		Expect string `json:"expect,omitempty" pattern:"^([0-9a-f]{64})?$" doc:"The SHA-256 of what the file held when it was opened; when it holds something else now, nothing is saved"`
		Create bool   `json:"create,omitempty" doc:"Make a new file, refusing one that is there"`
	}
}

type filesFolderInput struct {
	api.KeyedParams
	AccountParam
	Body struct {
		Path string `json:"path" maxLength:"4096" doc:"The new folder, within the account's files"`
	}
}

type filesMoveInput struct {
	api.KeyedParams
	AccountParam
	Body struct {
		Paths   []string `json:"paths" minItems:"1" maxItems:"1000" doc:"What to move, within the account's files"`
		To      string   `json:"to" maxLength:"4096" doc:"The folder they go into"`
		Replace bool     `json:"replace,omitempty" doc:"Replace files with the same names there"`
	}
}

type filesRenameInput struct {
	api.KeyedParams
	AccountParam
	Body struct {
		Path string `json:"path" maxLength:"4096" doc:"What to rename"`
		Name string `json:"name" minLength:"1" maxLength:"255" doc:"Its new name, in the same folder"`
	}
}

type filesCopyInput struct {
	api.KeyedParams
	AccountParam
	Body struct {
		Paths []string `json:"paths" minItems:"1" maxItems:"1000" doc:"What to copy, within the account's files"`
		To    string   `json:"to" maxLength:"4096" doc:"The folder the copies go into; a name that is taken there gets a number"`
	}
}

type filesChmodInput struct {
	api.KeyedParams
	AccountParam
	Body struct {
		Paths     []string `json:"paths" minItems:"1" maxItems:"1000" doc:"What to change"`
		Mode      uint32   `json:"mode" maximum:"511" doc:"The permission bits, such as 420 for 0644"`
		Recursive bool     `json:"recursive,omitempty" doc:"Change what is inside folders too"`
		FileMode  uint32   `json:"fileMode,omitempty" maximum:"511" doc:"The permission bits of files inside, when recursive"`
		DirMode   uint32   `json:"dirMode,omitempty" maximum:"511" doc:"The permission bits of folders inside, when recursive"`
	}
}

type filesCompressInput struct {
	api.KeyedParams
	AccountParam
	Body struct {
		Dir    string               `json:"dir,omitempty" maxLength:"4096" doc:"The folder the entries are in"`
		Names  []string             `json:"names,omitempty" maxItems:"10000" doc:"The entries of the folder to compress; all of them when left out"`
		Dest   string               `json:"dest" maxLength:"4096" doc:"The archive to make, within the account's files"`
		Format system.ArchiveFormat `json:"format,omitempty" enum:"zip,tar.gz,tar.zst,tar" doc:"The archive's format; zip when left out"`
	}
}

type filesExtractInput struct {
	api.KeyedParams
	AccountParam
	Body struct {
		Archive string `json:"archive" maxLength:"4096" doc:"The archive to extract: zip, tar, tar.gz or tar.zst"`
		Dest    string `json:"dest" maxLength:"4096" doc:"The folder it goes into, made when it isn't there"`
		Merge   bool   `json:"merge,omitempty" doc:"Extract into a folder that isn't empty, replacing files with the same names"`
	}
}

// Moved is what a move or copy did to each path.
type Moved struct {
	Entries []Entry `json:"entries" doc:"Where everything is now"`
}

type movedOutput struct{ Body Moved }

type archiveOutput struct{ Body ArchiveResult }

type chmodOutput struct{ Body ChmodResult }

// nameOK reports whether name can be a file's name in a folder.
func nameOK(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\x00") && len(name) <= 255 && utf8.ValidString(name)
}

func (m *Module) registerChanges(a huma.API) {
	change := func(id, method, p, summary, description, operation string, destructive bool) huma.Operation {
		op := huma.Operation{OperationID: id, Method: method, Path: api.Prefix + p, Tags: []string{tag}, Security: api.Protected, Summary: summary, Description: description}
		risk := store.RiskLow
		if destructive {
			risk = store.RiskMedium
		}
		api.Describe(&op, api.Info{Kind: account.Kind.Name(), Operation: operation, Permission: string(PermWrite), Risk: risk, Destructive: destructive})
		return op
	}

	save := change("saveFilesContent", http.MethodPut, "/files/accounts/{account}/content", "Save a file of an account",
		"Saves a text file whole, as the account's user, as the editor does. With expect, a file that changed since it was opened is left as it is, "+
			"so nobody's changes are lost unseen.", "save file", false)
	save.MaxBodyBytes = maxWrite + 64<<10
	huma.Register(a, save, func(ctx context.Context, in *filesSaveInput) (*entryOutput, error) {
		f, err := m.begin(ctx, in.Account, PermWrite)
		if err != nil {
			return nil, err
		}
		p, err := cleanPath("body.path", in.Body.Path)
		if err != nil || p == "" {
			return nil, i18n.Invalid(i18n.Field("body.path", ErrBadPath, "path", in.Body.Path))
		}
		return api.Keyed(ctx, "saveFilesContent", in.KeyedParams, func() (*entryOutput, error) {
			out, err := Write.Call(ctx, f.client, WriteInput{PathInput: f.path(p), Content: []byte(in.Body.Content), Expect: in.Body.Expect, Create: in.Body.Create},
				agent.CallOptions{Check: in.DryRun})
			if !in.DryRun {
				m.audit(ctx, f, "files.file.write", "Saved "+p, err)
			}
			if err != nil {
				return nil, err
			}
			if !in.DryRun {
				m.wrote(ctx, f, p+" was saved in "+f.slug()+".", []string{p})
			}
			return &entryOutput{Body: out}, nil
		})
	})

	huma.Register(a, change("createFilesFolder", http.MethodPost, "/files/accounts/{account}/folders", "Make a folder in an account's files",
		"Makes a folder, and the folders above it that aren't there, as the account's user.", "make folder", false),
		func(ctx context.Context, in *filesFolderInput) (*entryOutput, error) {
			f, err := m.begin(ctx, in.Account, PermWrite)
			if err != nil {
				return nil, err
			}
			p, err := cleanPath("body.path", in.Body.Path)
			if err != nil || p == "" || inTrash(p) {
				return nil, i18n.Invalid(i18n.Field("body.path", ErrBadPath, "path", in.Body.Path))
			}
			return api.Keyed(ctx, "createFilesFolder", in.KeyedParams, func() (*entryOutput, error) {
				_, err := MakeDir.Call(ctx, f.client, MakeDirInput{PathInput: f.path(p), Parents: true}, agent.CallOptions{Check: in.DryRun})
				if !in.DryRun {
					m.audit(ctx, f, "files.file.write", "Made the folder "+p, err)
				}
				if err != nil {
					return nil, err
				}
				if in.DryRun {
					return &entryOutput{Body: Entry{Name: path.Base(p), Path: p, Type: "folder"}}, nil
				}
				out, err := Stat.Call(ctx, f.client, f.path(p), agent.CallOptions{})
				if err != nil {
					return nil, err
				}
				return &entryOutput{Body: out}, nil
			})
		})

	huma.Register(a, change("moveFiles", http.MethodPost, "/files/accounts/{account}/move", "Move an account's files into a folder",
		"Moves files and folders into another folder of the account's files, keeping their names.", "move files", false),
		func(ctx context.Context, in *filesMoveInput) (*movedOutput, error) {
			f, err := m.begin(ctx, in.Account, PermWrite)
			if err != nil {
				return nil, err
			}
			to, err := cleanPath("body.to", in.Body.To)
			if err != nil || inTrash(to) {
				return nil, i18n.Invalid(i18n.Field("body.to", ErrBadPath, "path", in.Body.To))
			}
			paths, err := cleanPaths(in.Body.Paths)
			if err != nil {
				return nil, err
			}
			return api.Keyed(ctx, "moveFiles", in.KeyedParams, func() (*movedOutput, error) {
				out := Moved{Entries: []Entry{}}
				// What moved before one that couldn't is where it went all the same.
				defer func() {
					if !in.DryRun {
						m.wrote(ctx, f, "Files of "+f.slug()+" were moved into "+inSentence(to)+".", entryPaths(out.Entries))
					}
				}()
				for _, p := range paths {
					e, err := Move.Call(ctx, f.client, MoveInput{accountInput: f.input(), From: p, To: path.Join(to, path.Base(p)), Replace: in.Body.Replace},
						agent.CallOptions{Check: in.DryRun})
					if !in.DryRun {
						m.audit(ctx, f, "files.file.write", fmt.Sprintf("Moved %s into %s", p, shown(to)), err)
					}
					if err != nil {
						return nil, err
					}
					out.Entries = append(out.Entries, e)
				}
				return &movedOutput{Body: out}, nil
			})
		})

	huma.Register(a, change("renameFilesEntry", http.MethodPost, "/files/accounts/{account}/rename", "Rename a file of an account",
		"Gives a file or folder another name in the same folder.", "rename file", false),
		func(ctx context.Context, in *filesRenameInput) (*entryOutput, error) {
			f, err := m.begin(ctx, in.Account, PermWrite)
			if err != nil {
				return nil, err
			}
			p, err := cleanPath("body.path", in.Body.Path)
			if err != nil || p == "" || inTrash(p) {
				return nil, i18n.Invalid(i18n.Field("body.path", ErrBadPath, "path", in.Body.Path))
			}
			if !nameOK(in.Body.Name) {
				return nil, i18n.Invalid(i18n.Field("body.name", i18n.ErrBadValue, "reason", "use a name without slashes"))
			}
			to := path.Join(parentOf(p), in.Body.Name)
			return api.Keyed(ctx, "renameFilesEntry", in.KeyedParams, func() (*entryOutput, error) {
				e, err := Move.Call(ctx, f.client, MoveInput{accountInput: f.input(), From: p, To: to}, agent.CallOptions{Check: in.DryRun})
				if !in.DryRun {
					m.audit(ctx, f, "files.file.write", "Renamed "+p+" to "+in.Body.Name, err)
				}
				if err != nil {
					return nil, err
				}
				if !in.DryRun {
					m.wrote(ctx, f, p+" of "+f.slug()+" was renamed to "+in.Body.Name+".", []string{to})
				}
				return &entryOutput{Body: e}, nil
			})
		})

	huma.Register(a, change("copyFiles", http.MethodPost, "/files/accounts/{account}/copy", "Copy an account's files into a folder",
		"Copies files and folders into a folder of the account's files, as the account's user; a name taken there gets a number, such as index (2).php.",
		"copy files", false),
		func(ctx context.Context, in *filesCopyInput) (*movedOutput, error) {
			f, err := m.begin(ctx, in.Account, PermWrite)
			if err != nil {
				return nil, err
			}
			to, err := cleanPath("body.to", in.Body.To)
			if err != nil || inTrash(to) {
				return nil, i18n.Invalid(i18n.Field("body.to", ErrBadPath, "path", in.Body.To))
			}
			paths, err := cleanPaths(in.Body.Paths)
			if err != nil {
				return nil, err
			}
			return api.Keyed(ctx, "copyFiles", in.KeyedParams, func() (*movedOutput, error) {
				out := Moved{Entries: []Entry{}}
				defer func() {
					if !in.DryRun {
						m.wrote(ctx, f, "Files of "+f.slug()+" were copied into "+inSentence(to)+".", entryPaths(out.Entries))
					}
				}()
				for _, p := range paths {
					dest, err := m.freeName(ctx, f, to, path.Base(p))
					if err != nil {
						return nil, err
					}
					res, err := Copy.Call(ctx, f.client, CopyInput{accountInput: f.input(), From: p, To: dest}, agent.CallOptions{Check: in.DryRun})
					if !in.DryRun {
						m.audit(ctx, f, "files.file.write", "Copied "+p+" to "+dest, err)
					}
					if err != nil {
						return nil, err
					}
					out.Entries = append(out.Entries, res.Entry)
				}
				return &movedOutput{Body: out}, nil
			})
		})

	huma.Register(a, change("changeFilesPermissions", http.MethodPost, "/files/accounts/{account}/permissions", "Change the permissions of an account's files",
		"Sets the permission bits of files and folders the account's user owns, and with recursive of what is inside folders. Set-ID bits are never set.",
		"change permissions", false),
		func(ctx context.Context, in *filesChmodInput) (*chmodOutput, error) {
			f, err := m.begin(ctx, in.Account, PermWrite)
			if err != nil {
				return nil, err
			}
			paths, err := cleanPaths(in.Body.Paths)
			if err != nil {
				return nil, err
			}
			return api.Keyed(ctx, "changeFilesPermissions", in.KeyedParams, func() (*chmodOutput, error) {
				var total ChmodResult
				for _, p := range paths {
					res, err := Chmod.Call(ctx, f.client, ChmodInput{PathInput: f.path(p), Mode: in.Body.Mode, Recursive: in.Body.Recursive, FileMode: in.Body.FileMode, DirMode: in.Body.DirMode},
						agent.CallOptions{Check: in.DryRun})
					if !in.DryRun {
						m.audit(ctx, f, "files.file.write", fmt.Sprintf("Changed the permissions of %s to %04o", shown(p), in.Body.Mode), err)
					}
					if err != nil {
						return nil, err
					}
					total.Count += res.Count
					total.Skipped += res.Skipped
					total.Changed = total.Changed || res.Changed
				}
				return &chmodOutput{Body: total}, nil
			})
		})

	huma.Register(a, change("compressFiles", http.MethodPost, "/files/accounts/{account}/compress", "Compress an account's files",
		"Makes a zip or tar archive of entries of a folder, as the account's user, without following symbolic links.", "compress files", false),
		func(ctx context.Context, in *filesCompressInput) (*archiveOutput, error) {
			f, err := m.begin(ctx, in.Account, PermWrite)
			if err != nil {
				return nil, err
			}
			dir, err := cleanPath("body.dir", in.Body.Dir)
			if err != nil {
				return nil, err
			}
			dest, err := cleanPath("body.dest", in.Body.Dest)
			if err != nil || dest == "" {
				return nil, i18n.Invalid(i18n.Field("body.dest", ErrBadPath, "path", in.Body.Dest))
			}
			for i, n := range in.Body.Names {
				if !nameOK(n) {
					return nil, i18n.Invalid(i18n.Field(fmt.Sprintf("body.names[%d]", i), i18n.ErrBadValue, "reason", "use a name of the folder's entries"))
				}
			}
			format := in.Body.Format
			if format == "" {
				format = system.FormatZip
			}
			return api.Keyed(ctx, "compressFiles", in.KeyedParams, func() (*archiveOutput, error) {
				res, err := Pack.Call(ctx, f.client, PackInput{accountInput: f.input(), Dir: dir, Names: in.Body.Names, Dest: dest, Format: format}, agent.CallOptions{Check: in.DryRun})
				if !in.DryRun {
					m.audit(ctx, f, "files.file.write", "Compressed "+shown(dir)+" into "+dest, err)
				}
				if err != nil {
					return nil, err
				}
				if !in.DryRun {
					m.wrote(ctx, f, "Files of "+f.slug()+" were compressed into "+dest+".", []string{dest})
				}
				return &archiveOutput{Body: res}, nil
			})
		})

	huma.Register(a, change("extractFiles", http.MethodPost, "/files/accounts/{account}/extract", "Extract an archive of an account",
		"Unpacks a zip or tar archive into a folder, as the account's user. Nothing in it can land outside the folder.", "extract archive", false),
		func(ctx context.Context, in *filesExtractInput) (*archiveOutput, error) {
			f, err := m.begin(ctx, in.Account, PermWrite)
			if err != nil {
				return nil, err
			}
			arc, err := cleanPath("body.archive", in.Body.Archive)
			if err != nil || arc == "" {
				return nil, i18n.Invalid(i18n.Field("body.archive", ErrBadPath, "path", in.Body.Archive))
			}
			dest, err := cleanPath("body.dest", in.Body.Dest)
			if err != nil {
				return nil, err
			}
			if system.FormatOf(arc) == "" {
				return nil, i18n.Invalid(i18n.Field("body.archive", ErrArchive, "path", arc, "reason", "only zip and tar archives can be extracted"))
			}
			return api.Keyed(ctx, "extractFiles", in.KeyedParams, func() (*archiveOutput, error) {
				res, err := Unpack.Call(ctx, f.client, UnpackInput{accountInput: f.input(), Archive: arc, Dest: dest, Merge: in.Body.Merge}, agent.CallOptions{Check: in.DryRun})
				if !in.DryRun {
					m.audit(ctx, f, "files.file.write", "Extracted "+arc+" into "+shown(dest), err)
					// An archive that fails partway leaves what it unpacked
					// so far, so the folder is read either way.
					msg := arc + " of " + f.slug() + " was extracted into " + inSentence(dest) + "."
					if err != nil {
						msg = "Extracting " + arc + " of " + f.slug() + " into " + inSentence(dest) + " stopped partway."
					}
					m.wrote(ctx, f, msg, []string{dest})
				}
				if err != nil {
					return nil, err
				}
				return &archiveOutput{Body: res}, nil
			})
		})
}

// inSentence names a folder within a sentence, as shown does at its start.
func inSentence(rel string) string {
	if rel == "" {
		return "the account's folder"
	}
	return rel
}

// entryPaths are the paths of entries.
func entryPaths(entries []Entry) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Path)
	}
	return out
}

// cleanPaths checks the paths a change names.
func cleanPaths(paths []string) ([]string, error) {
	out := make([]string, 0, len(paths))
	for i, p := range paths {
		clean, err := cleanDir(p)
		if err != nil || clean == "" || inTrash(clean) {
			return nil, i18n.Invalid(i18n.Field(fmt.Sprintf("body.paths[%d]", i), ErrBadPath, "path", p))
		}
		out = append(out, clean)
	}
	return out, nil
}

// freeName returns a path in a folder for a name that isn't taken there:
// the name itself, or with a number before its extension.
func (m *Module) freeName(ctx context.Context, f fileOp, dir, name string) (string, error) {
	listing, err := List.Call(ctx, f.client, f.path(dir), agent.CallOptions{})
	if err != nil {
		return "", err
	}
	taken := map[string]bool{}
	for _, e := range listing.Entries {
		taken[e.Name] = true
	}
	if !taken[name] {
		return path.Join(dir, name), nil
	}
	ext := path.Ext(name)
	base := strings.TrimSuffix(name, ext)
	if base == "" {
		base, ext = name, ""
	}
	for i := 2; i < 10000; i++ {
		candidate := fmt.Sprintf("%s (%d)%s", base, i, ext)
		if !taken[candidate] {
			return path.Join(dir, candidate), nil
		}
	}
	return "", ErrFileExists.New("path", path.Join(dir, name))
}

// Trash.

type trashOutput struct{ Body TrashListing }

type filesTrashInput struct {
	api.KeyedParams
	AccountParam
	Body struct {
		Paths []string `json:"paths" minItems:"1" maxItems:"1000" doc:"What to delete, within the account's files"`
	}
}

// Trashed is what went into the trash.
type Trashed struct {
	Items []TrashItem `json:"items" doc:"What the trash holds now of what was deleted"`
}

type trashedOutput struct{ Body Trashed }

type trashItemInput struct {
	api.KeyedParams
	AccountParam
	Item string `path:"item" maxLength:"64" doc:"The item of the trash"`
}

type filesRestoreInput struct {
	api.KeyedParams
	AccountParam
	Item string `path:"item" maxLength:"64" doc:"The item of the trash"`
	Body struct {
		To string `json:"to,omitempty" maxLength:"4096" doc:"Where it goes back to; where it was when left out"`
	}
}

type emptiedOutput struct{ Body TrashEmptied }

type emptyInput struct {
	api.KeyedParams
	AccountParam
}

func (m *Module) registerTrash(a huma.API) {
	op := func(id, method, p, summary, description, operation string, perm auth.Permission, risk store.Risk, destructive bool) huma.Operation {
		o := huma.Operation{OperationID: id, Method: method, Path: api.Prefix + p, Tags: []string{tag}, Security: api.Protected, Summary: summary, Description: description}
		api.Describe(&o, api.Info{Kind: account.Kind.Name(), Operation: operation, Permission: string(perm), Risk: risk, Destructive: destructive})
		return o
	}

	huma.Register(a, op("listFilesTrash", http.MethodGet, "/files/accounts/{account}/trash", "List an account's trash",
		"Lists what was deleted from an account's files and is kept in its trash, the latest first.", "list trash", PermRead, store.RiskRead, false),
		func(ctx context.Context, in *AccountParam) (*trashOutput, error) {
			f, err := m.begin(ctx, in.Account, PermRead)
			if err != nil {
				return nil, err
			}
			out, err := ListTrash.Call(ctx, f.client, f.path(""), agent.CallOptions{})
			if err != nil {
				return nil, err
			}
			return &trashOutput{Body: out}, nil
		})

	huma.Register(a, op("trashFiles", http.MethodPost, "/files/accounts/{account}/trash", "Delete an account's files",
		"Moves files and folders into the account's trash, where they stay, for restoring, until the trash is emptied or the days the module keeps them pass.",
		"delete files", PermWrite, store.RiskLow, false),
		func(ctx context.Context, in *filesTrashInput) (*trashedOutput, error) {
			f, err := m.begin(ctx, in.Account, PermWrite)
			if err != nil {
				return nil, err
			}
			paths, err := cleanPaths(in.Body.Paths)
			if err != nil {
				return nil, err
			}
			return api.Keyed(ctx, "trashFiles", in.KeyedParams, func() (*trashedOutput, error) {
				out := Trashed{Items: []TrashItem{}}
				for _, p := range paths {
					it, err := Trash.Call(ctx, f.client, TrashInput{PathInput: f.path(p), By: actorName(f.actor)}, agent.CallOptions{Check: in.DryRun})
					if !in.DryRun {
						m.audit(ctx, f, "files.file.write", "Deleted "+p+" into the trash", err)
					}
					if err != nil {
						return nil, err
					}
					out.Items = append(out.Items, it)
				}
				if !in.DryRun {
					m.publish(ctx, events.Event{Type: EventTrashed, Severity: events.SeverityInfo, Scope: store.AccountScope(f.acct.ID), Actor: f.actor,
						Message: fmt.Sprintf("%d deleted into the trash of %s.", len(paths), f.slug())}, FileEvent{Account: f.acct.ID, Paths: paths})
				}
				return &trashedOutput{Body: out}, nil
			})
		})

	huma.Register(a, op("restoreFilesTrash", http.MethodPost, "/files/accounts/{account}/trash/{item}/restore", "Restore an account's file from the trash",
		"Moves an item of the trash back to where it was, or elsewhere; what is there now is never replaced.", "restore file", PermWrite, store.RiskLow, false),
		func(ctx context.Context, in *filesRestoreInput) (*entryOutput, error) {
			f, err := m.begin(ctx, in.Account, PermWrite)
			if err != nil {
				return nil, err
			}
			to, err := cleanPath("body.to", in.Body.To)
			if err != nil || inTrash(to) {
				return nil, i18n.Invalid(i18n.Field("body.to", ErrBadPath, "path", in.Body.To))
			}
			if !trashIDPattern.MatchString(in.Item) {
				return nil, ErrTrashItem.New()
			}
			return api.Keyed(ctx, "restoreFilesTrash", in.KeyedParams, func() (*entryOutput, error) {
				e, err := Restore.Call(ctx, f.client, RestoreInput{accountInput: f.input(), Item: in.Item, To: to}, agent.CallOptions{Check: in.DryRun})
				if !in.DryRun {
					m.audit(ctx, f, "files.file.write", restoredSummary(e, in.Item, to, err), err)
				}
				if err != nil {
					return nil, err
				}
				if !in.DryRun {
					m.publish(ctx, events.Event{Type: EventRestored, Severity: events.SeverityInfo, Scope: store.AccountScope(f.acct.ID), Actor: f.actor,
						Message: e.Path + " came back out of the trash of " + f.slug() + "."}, FileEvent{Account: f.acct.ID, Paths: []string{e.Path}})
				}
				return &entryOutput{Body: e}, nil
			})
		})

	huma.Register(a, op("deleteFilesTrashItem", http.MethodDelete, "/files/accounts/{account}/trash/{item}", "Delete an item of the trash for good",
		"Deletes one item of an account's trash for good; it can't be brought back but from a backup.", "delete for good", PermWrite, store.RiskHigh, true),
		func(ctx context.Context, in *trashItemInput) (*emptiedOutput, error) {
			f, err := m.begin(ctx, in.Account, PermWrite)
			if err != nil {
				return nil, err
			}
			if !trashIDPattern.MatchString(in.Item) {
				return nil, ErrTrashItem.New()
			}
			return api.Keyed(ctx, "deleteFilesTrashItem", in.KeyedParams, func() (*emptiedOutput, error) {
				return m.empty(ctx, f, []string{in.Item}, in.DryRun)
			})
		})

	huma.Register(a, op("emptyFilesTrash", http.MethodDelete, "/files/accounts/{account}/trash", "Empty an account's trash",
		"Deletes everything in an account's trash for good; it can't be brought back but from a backup.", "empty trash", PermWrite, store.RiskHigh, true),
		func(ctx context.Context, in *emptyInput) (*emptiedOutput, error) {
			f, err := m.begin(ctx, in.Account, PermWrite)
			if err != nil {
				return nil, err
			}
			return api.Keyed(ctx, "emptyFilesTrash", in.KeyedParams, func() (*emptiedOutput, error) {
				return m.empty(ctx, f, nil, in.DryRun)
			})
		})
}

// restoredSummary is how the audit log names a restore from the trash:
// by where the item went back to, or, when it didn't, by the item and
// where it was to go.
func restoredSummary(e Entry, item, to string, err error) string {
	if err == nil {
		return "Restored " + e.Path + " from the trash"
	}
	summary := "Restored the trash's item " + item
	if to != "" {
		summary += " to " + to
	}
	return summary
}

// emptiedSummary is how the audit log names deleting from the trash for
// good: by how many items went, or, when that failed, by what was asked.
func emptiedSummary(res TrashEmptied, items []string, err error) string {
	switch {
	case err == nil && res.Kept > 0:
		return fmt.Sprintf("Deleted %d items of the trash for good, leaving %d that hold what the account's user may not delete", res.Items, res.Kept)
	case err == nil:
		return fmt.Sprintf("Deleted %d items of the trash for good", res.Items)
	case len(items) == 1:
		return "Deleted the trash's item " + items[0] + " for good"
	case len(items) > 1:
		return fmt.Sprintf("Deleted %d items of the trash for good", len(items))
	}
	return "Emptied the trash"
}

// empty deletes items of an account's trash for good.
func (m *Module) empty(ctx context.Context, f fileOp, items []string, dryRun bool) (*emptiedOutput, error) {
	res, err := EmptyTrash.Call(ctx, f.client, EmptyTrashInput{accountInput: f.input(), Items: items}, agent.CallOptions{Check: dryRun})
	if err == nil && len(items) == 1 && res.Kept > 0 {
		err = ErrTrashKept.New()
	}
	if !dryRun {
		m.audit(ctx, f, "files.file.write", emptiedSummary(res, items, err), err)
	}
	if err != nil {
		return nil, err
	}
	if !dryRun && res.Items > 0 {
		m.publish(ctx, events.Event{Type: EventTrashEmptied, Severity: events.SeverityNotice, Scope: store.AccountScope(f.acct.ID), Actor: f.actor,
			Message: fmt.Sprintf("%d items of the trash of %s were deleted for good.", res.Items, f.slug())}, FileEvent{Account: f.acct.ID, Bytes: res.Bytes})
	}
	return &emptiedOutput{Body: res}, nil
}
