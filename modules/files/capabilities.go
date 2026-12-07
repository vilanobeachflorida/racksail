package files

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"sort"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// accountFiles is files.access: an account's files as its own user, by
// the same operations as the file manager.
type accountFiles struct{ m *Module }

// client returns the agent of the server an account's files are on, and
// the account's slug.
func (a *accountFiles) client(ctx context.Context, acct store.ID) (agent.Client, string, error) {
	svc := a.m.services()
	if svc == nil || svc.Agent == nil {
		return nil, "", errors.New("files: the panel's services aren't there yet")
	}
	obj, err := account.Kind.Get(ctx, svc.Store, acct)
	if err != nil {
		return nil, "", err
	}
	c, err := agentFor(ctx, svc, obj)
	if err != nil {
		return nil, "", err
	}
	return c, obj.Spec.Slug, nil
}

// asFS turns the file manager's errors into those io/fs callers test for.
func asFS(op, name string, err error) error {
	switch {
	case err == nil:
		return nil
	case ErrFileNotFound.Is(err), ErrVersion.Is(err), errors.Is(err, system.ErrNotFound):
		return &fs.PathError{Op: op, Path: name, Err: fs.ErrNotExist}
	case ErrFileExists.Is(err), errors.Is(err, system.ErrExists):
		return &fs.PathError{Op: op, Path: name, Err: fs.ErrExist}
	case ErrFileDenied.Is(err), ErrLinkOut.Is(err), ErrBadPath.Is(err), ErrNotOwner.Is(err):
		return &fs.PathError{Op: op, Path: name, Err: fs.ErrPermission}
	}
	return err
}

func (a *accountFiles) Root(ctx context.Context, rd store.Reader, acct store.ID) (string, error) {
	obj, err := account.Kind.Get(ctx, rd, acct)
	if err != nil {
		return "", err
	}
	return system.AccountDir(obj.Spec.Slug), nil
}

func toAccountFile(e Entry) capabilities.AccountFile {
	mode := fs.FileMode(e.Mode)
	switch e.Type {
	case "folder":
		mode |= fs.ModeDir
	case "link":
		mode |= fs.ModeSymlink
	case "other":
		mode |= fs.ModeIrregular
	}
	return capabilities.AccountFile{Path: e.Path, Dir: e.Type == "folder", Size: e.Size, Mode: mode, Modified: e.ModTime, Link: e.Link, Owner: e.Owner, Group: e.Group}
}

func (a *accountFiles) Stat(ctx context.Context, acct store.ID, name string) (capabilities.AccountFile, error) {
	rel, err := capabilities.CleanRelativePath(name)
	if err != nil {
		return capabilities.AccountFile{}, err
	}
	c, slug, err := a.client(ctx, acct)
	if err != nil {
		return capabilities.AccountFile{}, err
	}
	e, err := Stat.Call(ctx, c, PathInput{accountInput: accountInput{Account: slug}, Path: rel}, agent.CallOptions{})
	if err != nil {
		return capabilities.AccountFile{}, asFS("stat", name, err)
	}
	return toAccountFile(e), nil
}

func (a *accountFiles) List(ctx context.Context, acct store.ID, dir string) ([]capabilities.AccountFile, error) {
	rel, err := capabilities.CleanRelativePath(dir)
	if err != nil {
		return nil, err
	}
	c, slug, err := a.client(ctx, acct)
	if err != nil {
		return nil, err
	}
	l, err := List.Call(ctx, c, PathInput{accountInput: accountInput{Account: slug}, Path: rel}, agent.CallOptions{})
	if err != nil {
		return nil, asFS("readdir", dir, err)
	}
	out := make([]capabilities.AccountFile, 0, len(l.Entries))
	for _, e := range l.Entries {
		out = append(out, toAccountFile(e))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

func (a *accountFiles) Walk(ctx context.Context, acct store.ID, dir string, fn func(capabilities.AccountFile) error) error {
	rel, err := capabilities.CleanRelativePath(dir)
	if err != nil {
		return err
	}
	var walk func(d string) error
	walk = func(d string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		entries, err := a.List(ctx, acct, d)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := fn(e); err != nil {
				if errors.Is(err, fs.SkipDir) {
					continue
				}
				return err
			}
			if e.Dir {
				if err := walk(e.Path); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return walk(rel)
}

func (a *accountFiles) Open(ctx context.Context, acct store.ID, name string) (io.ReadCloser, error) {
	rel, err := capabilities.CleanRelativePath(name)
	if err != nil {
		return nil, err
	}
	c, slug, err := a.client(ctx, acct)
	if err != nil {
		return nil, err
	}
	in := ReadInput{PathInput: PathInput{accountInput: accountInput{Account: slug}, Path: rel}}
	first, err := Read.Call(ctx, c, in, agent.CallOptions{})
	if err != nil {
		return nil, asFS("open", name, err)
	}
	return &pieceReader{ctx: ctx, c: c, in: in, size: first.Size, buf: first.Content, offset: int64(len(first.Content))}, nil
}

// pieceReader reads a file of an account a piece at a time.
type pieceReader struct {
	ctx    context.Context
	c      agent.Client
	in     ReadInput
	size   int64
	buf    []byte
	offset int64
}

func (r *pieceReader) Read(p []byte) (int, error) {
	for len(r.buf) == 0 {
		if r.offset >= r.size {
			return 0, io.EOF
		}
		in := r.in
		in.Offset = r.offset
		c, err := Read.Call(r.ctx, r.c, in, agent.CallOptions{})
		if err != nil {
			return 0, asFS("read", in.Path, err)
		}
		if len(c.Content) == 0 {
			return 0, io.ErrUnexpectedEOF
		}
		r.buf, r.offset = c.Content, r.offset+int64(len(c.Content))
	}
	n := copy(p, r.buf)
	r.buf = r.buf[n:]
	return n, nil
}

func (r *pieceReader) Close() error { return nil }

func (a *accountFiles) Create(ctx context.Context, acct store.ID, name string, mode fs.FileMode) (io.WriteCloser, error) {
	rel, err := capabilities.CleanRelativePath(name)
	if err != nil {
		return nil, err
	}
	if rel == "" || inTrash(rel) {
		return nil, &fs.PathError{Op: "create", Path: name, Err: fs.ErrInvalid}
	}
	c, slug, err := a.client(ctx, acct)
	if err != nil {
		return nil, err
	}
	return &pieceWriter{ctx: ctx, c: c, slug: slug, path: rel, mode: mode.Perm()}, nil
}

// pieceWriter writes a file whole on Close: small files in one operation,
// larger ones as an upload's pieces put together.
type pieceWriter struct {
	ctx    context.Context
	c      agent.Client
	slug   string
	path   string
	mode   fs.FileMode
	buf    []byte
	upload string
	pieces int
	size   int64
	closed bool
}

func (w *pieceWriter) Write(p []byte) (int, error) {
	if w.closed {
		return 0, fs.ErrClosed
	}
	w.buf = append(w.buf, p...)
	w.size += int64(len(p))
	for len(w.buf) >= uploadPieceBytes && w.size > maxWrite {
		if err := w.flushPiece(w.buf[:uploadPieceBytes]); err != nil {
			return 0, err
		}
		w.buf = w.buf[uploadPieceBytes:]
	}
	return len(p), nil
}

// flushPiece sends a piece of the file to wait with the others.
func (w *pieceWriter) flushPiece(piece []byte) error {
	streamer, ok := w.c.(agent.Streamer)
	if !ok {
		return errors.New("files: the agent can't take uploads")
	}
	if w.upload == "" {
		w.upload = randomHex(16)
		if _, err := agent.EnsureDir.Call(w.ctx, w.c, agent.EnsureDirInput{Path: UploadDir(w.upload), Mode: 0o700, Parents: true}, agent.CallOptions{}); err != nil {
			return err
		}
	}
	if err := streamer.Upload(w.ctx, agent.UploadInput{Path: UploadPiece(w.upload, w.pieces), Mode: 0o600}, strings.NewReader(string(piece))); err != nil {
		return err
	}
	w.pieces++
	return nil
}

func (w *pieceWriter) Close() error {
	if w.closed {
		return nil
	}
	w.closed = true
	if w.upload == "" {
		_, err := Write.Call(w.ctx, w.c, WriteInput{PathInput: PathInput{accountInput: accountInput{Account: w.slug}, Path: w.path}, Content: w.buf, Mode: uint32(w.mode)}, agent.CallOptions{})
		return asFS("write", w.path, err)
	}
	if len(w.buf) > 0 {
		if err := w.flushPiece(w.buf); err != nil {
			return err
		}
	}
	_, err := FinishUpload.Call(w.ctx, w.c, FinishUploadInput{
		accountInput: accountInput{Account: w.slug}, Upload: w.upload, Pieces: w.pieces, Size: w.size, Path: w.path, Replace: true, Mode: uint32(w.mode),
	}, agent.CallOptions{})
	return asFS("write", w.path, err)
}

func (a *accountFiles) MakeDir(ctx context.Context, acct store.ID, dir string, mode fs.FileMode) error {
	rel, err := capabilities.CleanRelativePath(dir)
	if err != nil {
		return err
	}
	if rel == "" {
		return nil
	}
	c, slug, err := a.client(ctx, acct)
	if err != nil {
		return err
	}
	_, err = MakeDir.Call(ctx, c, MakeDirInput{PathInput: PathInput{accountInput: accountInput{Account: slug}, Path: rel}, Parents: true, Mode: uint32(mode.Perm())}, agent.CallOptions{})
	return asFS("mkdir", dir, err)
}

func (a *accountFiles) Move(ctx context.Context, acct store.ID, from, to string) error {
	src, err := capabilities.CleanRelativePath(from)
	if err != nil {
		return err
	}
	dst, err := capabilities.CleanRelativePath(to)
	if err != nil {
		return err
	}
	if src == "" || dst == "" || inTrash(src) || inTrash(dst) {
		return &fs.PathError{Op: "rename", Path: from, Err: fs.ErrInvalid}
	}
	c, slug, err := a.client(ctx, acct)
	if err != nil {
		return err
	}
	_, err = Move.Call(ctx, c, MoveInput{accountInput: accountInput{Account: slug}, From: src, To: dst}, agent.CallOptions{})
	return asFS("rename", from, err)
}

func (a *accountFiles) Remove(ctx context.Context, acct store.ID, name string) error {
	rel, err := capabilities.CleanRelativePath(name)
	if err != nil {
		return err
	}
	if rel == "" {
		return &fs.PathError{Op: "remove", Path: name, Err: fs.ErrPermission}
	}
	c, slug, err := a.client(ctx, acct)
	if err != nil {
		return err
	}
	_, err = Remove.Call(ctx, c, PathInput{accountInput: accountInput{Account: slug}, Path: rel}, agent.CallOptions{})
	return asFS("remove", name, err)
}

func (a *accountFiles) Chmod(ctx context.Context, acct store.ID, name string, mode fs.FileMode) error {
	rel, err := capabilities.CleanRelativePath(name)
	if err != nil {
		return err
	}
	c, slug, err := a.client(ctx, acct)
	if err != nil {
		return err
	}
	_, err = Chmod.Call(ctx, c, ChmodInput{PathInput: PathInput{accountInput: accountInput{Account: slug}, Path: rel}, Mode: uint32(mode.Perm())}, agent.CallOptions{})
	return asFS("chmod", name, err)
}

// archive is the module's part of the portable account archive: SFTP
// users, which FTP users of other panels also become, and the account's
// shell access. With SSH on, the shell's login travels as a user who
// reaches the account's files, which is what other panels make of it;
// Racksail makes the shell again of the resource it came from.
type archive struct{ m *Module }

func (a *archive) Kinds() []string { return []string{kindSFTPUser, kindShell} }

func (a *archive) Types() []capabilities.ItemType {
	return []capabilities.ItemType{capabilities.ItemSFTPUser}
}

// Export keeps an SFTP user as an item: its sign-in name, its folder and
// keys, and its password or the hash it came with. The shell is the
// archive's resource, and with SSH on an item too.
func (a *archive) Export(ctx context.Context, rd store.Reader, r *store.Resource, dir string) (capabilities.ArchiveExport, error) {
	if r.Kind == kindShell {
		return a.exportShell(ctx, rd, r)
	}
	obj, err := SFTPUser.Decode(r)
	if err != nil {
		return capabilities.ArchiveExport{}, err
	}
	slug, err := slugOf(ctx, rd, obj.Scope)
	if err != nil {
		return capabilities.ArchiveExport{}, err
	}
	login := loginOf(slug, obj.Spec.Name)
	key := "sftp_user:" + login
	item := capabilities.ArchiveItem{
		Type: capabilities.ItemSFTPUser, Key: key, Title: login, Resource: obj.ID,
		SFTPUser: &capabilities.SFTPUserItem{Username: login, Home: obj.Spec.Directory, SSHKeys: keyLines(obj.Spec.SSHKeys)},
	}
	out := capabilities.ArchiveExport{Items: []capabilities.ArchiveItem{item}}
	if svc := a.m.services(); svc != nil && svc.Secrets != nil && obj.Spec.Password != "" {
		if pw, err := svc.Secrets.Get(ctx, secrets.Ref(obj.Spec.Password)); err == nil {
			if v := string(pw); system.ValidCryptHash(v) {
				out.Secrets = append(out.Secrets, capabilities.ArchiveSecret{Item: key, Name: "passwordHash", Value: schemeOf(v) + v})
			} else {
				out.Secrets = append(out.Secrets, capabilities.ArchiveSecret{Item: key, Name: "spec.password", Value: v})
			}
		}
	}
	return out, nil
}

// exportShell keeps the shell's SSH sign-ins as an item of the user who
// reaches the account's files that way, with the further keys; the keys
// of the people listed are theirs, which stay with them.
func (a *archive) exportShell(ctx context.Context, rd store.Reader, r *store.Resource) (capabilities.ArchiveExport, error) {
	obj, err := Shell.Decode(r)
	if err != nil || !obj.Spec.SSH {
		return capabilities.ArchiveExport{}, err
	}
	slug, err := slugOf(ctx, rd, obj.Scope)
	if err != nil {
		return capabilities.ArchiveExport{}, err
	}
	login := loginOf(slug, shellLoginName)
	return capabilities.ArchiveExport{Items: []capabilities.ArchiveItem{{
		Type: capabilities.ItemSFTPUser, Key: "shell:" + login, Title: login, Resource: obj.ID,
		SFTPUser: &capabilities.SFTPUserItem{Username: login, SSHKeys: keyLines(obj.Spec.Keys)},
	}}}, nil
}

// schemeOf is how Dovecot names the scheme of a crypt(3) hash, which the
// archive writes password hashes with.
func schemeOf(hash string) string {
	switch {
	case strings.HasPrefix(hash, "$6$"):
		return "{SHA512-CRYPT}"
	case strings.HasPrefix(hash, "$5$"):
		return "{SHA256-CRYPT}"
	case strings.HasPrefix(hash, "$1$"):
		return "{MD5-CRYPT}"
	case strings.HasPrefix(hash, "$2"):
		return "{BLF-CRYPT}"
	}
	return "{CRYPT}"
}

// cryptOf returns the crypt(3) hash an archive's password hash holds, for
// the schemes /etc/shadow reads; ok is false for others, such as plain
// digests some FTP servers keep, which can't sign anyone in here.
func cryptOf(value string) (string, bool) {
	hash := value
	if strings.HasPrefix(value, "{") {
		scheme, rest, found := strings.Cut(value[1:], "}")
		if !found || !slices.Contains([]string{"CRYPT", "SHA512-CRYPT", "SHA256-CRYPT", "MD5-CRYPT", "BLF-CRYPT"}, strings.ToUpper(scheme)) {
			return "", false
		}
		hash = rest
	}
	return hash, system.ValidCryptHash(hash)
}

var nameChars = lazyregexp.New(`[^a-z0-9_-]+`)

// ownName turns a user's name from another panel into an SFTP user's own
// name: without the account's slug in front or the domain of an address,
// in the characters a login takes.
func ownName(slug, username string) string {
	name := strings.ToLower(username)
	name = strings.TrimPrefix(name, slug+"-")
	name = strings.TrimPrefix(name, slug+"_")
	if at := strings.IndexByte(name, '@'); at > 0 {
		name = name[:at]
	}
	name = strings.Trim(nameChars.ReplaceAllString(name, "-"), "-_")
	if len(name) > 15 {
		name = strings.Trim(name[:15], "-_")
	}
	if name == "" || slices.Contains(reservedNames, name) {
		name = "user"
	}
	return name
}

// Import makes an SFTP user of each item, keeping its name when it is
// free, its folder, its keys while the account's plan includes them, and
// its password or a hash that /etc/shadow reads.
func (a *archive) Import(ctx context.Context, rd store.Reader, req capabilities.ArchiveImport) (capabilities.ArchivePlan, error) {
	if err := req.Validate(); err != nil {
		return capabilities.ArchivePlan{}, err
	}
	plan := capabilities.ArchivePlan{IDs: map[string]store.ID{}}
	slug, err := slugOf(ctx, rd, req.Scope)
	if err != nil {
		return capabilities.ArchivePlan{}, err
	}
	taken := map[string]bool{}
	page, err := rd.List(ctx, store.Query{Kind: kindSFTPUser, Scope: &req.Scope, Limit: 1000})
	if err != nil {
		return capabilities.ArchivePlan{}, err
	}
	for _, r := range page.Items {
		if obj, err := SFTPUser.Decode(r); err == nil {
			taken[obj.Spec.Name] = true
		}
	}
	keysAllowed, shellAllowed := true, true
	if plans, err := capabilities.Plans.Get(a.m.caps()); err == nil {
		if p, has, err := plans.Plan(ctx, rd, req.Scope.ID); err == nil && has {
			keysAllowed, shellAllowed = p.Has(capabilities.FeatureSSHKeys), p.Shell
		}
	}
	shellDone := false
	for _, it := range req.Items {
		if it.Type != capabilities.ItemSFTPUser || it.SFTPUser == nil {
			continue
		}
		if res, ok := req.Resources[it.Resource]; ok && res.Kind == kindShell {
			if !shellDone {
				shellDone = true
				if err := a.importShell(ctx, rd, req, res, it.Key, shellAllowed, keysAllowed, &plan); err != nil {
					return capabilities.ArchivePlan{}, err
				}
			}
			continue
		}
		u := it.SFTPUser
		// A user kept to a folder that can't be named within the account,
		// or to its trash, is left out: an empty folder would let it reach
		// all of the account's files.
		dir, err := cleanDir(u.Home)
		switch {
		case err != nil:
			plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: it.Key, Reason: fmt.Sprintf("the folder it is kept to, %q, isn't within the account's files", u.Home)})
			continue
		case inTrash(dir):
			plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: it.Key, Reason: "the folder it is kept to is in the trash"})
			continue
		}
		spec := SFTPUserSpec{}
		if res, ok := req.Resources[it.Resource]; ok && res.Kind == kindSFTPUser {
			if obj, err := SFTPUser.Decode(&store.Resource{Meta: store.Meta{Kind: kindSFTPUser}, Spec: res.Spec}); err == nil {
				spec = obj.Spec
				spec.Password = ""
			}
		}
		name := ownName(slug, u.Username)
		for i := 2; taken[name]; i++ {
			suffix := fmt.Sprint(i)
			name = strings.TrimRight(ownName(slug, u.Username)[:min(len(ownName(slug, u.Username)), 15-len(suffix))], "-_") + suffix
		}
		taken[name] = true
		spec.Name, spec.Directory = name, dir
		spec.SSHKeys = nil
		if keysAllowed {
			for i, k := range u.SSHKeys {
				label := fmt.Sprintf("Key %d", i+1)
				if i < len(spec.SSHKeys) {
					label = spec.SSHKeys[i].Name
				}
				spec.SSHKeys = append(spec.SSHKeys, SSHKey{Name: label, PublicKey: k})
			}
		}
		if spec.Description == "" && u.Username != loginOf(slug, name) {
			spec.Description = "Was " + u.Username + " on " + sourceName(req.Source)
		}
		raw, err := json.Marshal(spec)
		if err != nil {
			return capabilities.ArchivePlan{}, err
		}
		id := store.NewID(SFTPUser.Info().Prefix)
		change := changeset.Change{Op: changeset.OpCreate, Kind: kindSFTPUser, ID: id, Scope: req.Scope, Spec: raw}
		if pw, ok := req.Secret(it.Key, "spec.password"); ok && pw != "" {
			change.Secrets = map[string]string{"password": pw}
		} else if hash, ok := req.Secret(it.Key, "passwordHash"); ok {
			if crypt, ok := cryptOf(hash); ok {
				change.Secrets = map[string]string{"password": crypt}
			}
		}
		plan.Changes = append(plan.Changes, change)
		plan.IDs[it.Key] = id
	}
	// Shell access without SSH has no item, so the archive's resource is
	// all there is of it.
	if !shellDone {
		var ids []store.ID
		for id, res := range req.Resources {
			if res.Kind == kindShell {
				ids = append(ids, id)
			}
		}
		slices.Sort(ids)
		if len(ids) > 0 {
			key := "shell:" + loginOf(slug, shellLoginName)
			if err := a.importShell(ctx, rd, req, req.Resources[ids[0]], key, shellAllowed, keysAllowed, &plan); err != nil {
				return capabilities.ArchivePlan{}, err
			}
		}
	}
	return plan, nil
}

// How many further keys and people a shell lists at most, and how long a
// key's name is, as ShellSpec and SSHKey describe them.
const (
	maxShellKeys   = 50
	maxShellPeople = 100
	maxKeyName     = 64
)

// importShell makes the account's shell access again as the archive's
// resource has it, within what the account's plan includes: none without
// shell access, and no SSH sign-ins without SSH keys, though the further
// keys stay for when it does. People listed come along when they are
// users of this panel, as after a restore on the server it was made on,
// and keys that wouldn't sign in are left out. key is what the shell is
// reported by when it is left out.
func (a *archive) importShell(ctx context.Context, rd store.Reader, req capabilities.ArchiveImport, res capabilities.ArchivedResource, key string, shellAllowed, keysAllowed bool, plan *capabilities.ArchivePlan) error {
	page, err := rd.List(ctx, store.Query{Kind: kindShell, Scope: &req.Scope, Limit: 10})
	if err != nil {
		return err
	}
	for _, r := range page.Items {
		if !r.Deleted() {
			plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: key, Reason: "the account has shell access already"})
			return nil
		}
	}
	if !shellAllowed {
		plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: key, Reason: "the account's plan doesn't include shell access"})
		return nil
	}
	obj, err := Shell.Decode(&store.Resource{Meta: store.Meta{Kind: kindShell}, Spec: res.Spec})
	if err != nil {
		plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: key, Reason: "its settings can't be read: " + err.Error()})
		return nil
	}
	spec := obj.Spec
	spec.SSH = spec.SSH && keysAllowed
	var keys []SSHKey
	seen := map[string]bool{}
	for _, k := range cleanKeys(spec.Keys) {
		fp, err := keyFingerprint(k.PublicKey)
		if err != nil || seen[fp] || len(keys) == maxShellKeys {
			continue
		}
		seen[fp] = true
		if name := []rune(k.Name); len(name) > maxKeyName {
			k.Name = strings.TrimSpace(string(name[:maxKeyName]))
		}
		if k.Name == "" {
			k.Name = fmt.Sprintf("Key %d", len(keys)+1)
		}
		keys = append(keys, k)
	}
	spec.Keys = keys
	var people []store.ID
	for _, id := range spec.People {
		if len(people) == maxShellPeople || slices.Contains(people, id) {
			continue
		}
		if u, err := identity.UserKind.Get(ctx, rd, id); err == nil && !u.Deleted() {
			people = append(people, id)
		}
	}
	spec.People = people
	raw, err := json.Marshal(spec)
	if err != nil {
		return err
	}
	id := store.NewID(Shell.Info().Prefix)
	plan.Changes = append(plan.Changes, changeset.Change{Op: changeset.OpCreate, Kind: kindShell, ID: id, Scope: req.Scope, Spec: raw})
	plan.IDs[key] = id
	return nil
}

// sourceName names where an import comes from, in a description.
func sourceName(s capabilities.ArchiveSource) string {
	if s.Hostname != "" {
		return s.Hostname
	}
	if s.Product != "" {
		return s.Product
	}
	return "the server it came from"
}

// monitoring gives monitoring what the module runs: accounts' shell hosts
// and, while there are logins, the SSH server, with the module's metrics.
type monitoring struct{ m *Module }

func (mo *monitoring) Targets(ctx context.Context, rd store.Reader) ([]capabilities.MonitoringTarget, error) {
	var out []capabilities.MonitoringTarget
	logins := 0
	if err := eachKind(ctx, rd, kindShell, func(r *store.Resource) {
		obj, err := Shell.Decode(r)
		if err != nil || obj.Deleted() {
			return
		}
		slug, err := slugOf(ctx, rd, obj.Scope)
		if err != nil {
			return
		}
		if obj.Spec.SSH {
			logins++
		}
		out = append(out, capabilities.MonitoringTarget{
			Name: "Shell of " + slug, Resource: obj.ID, Kind: kindShell, Scope: obj.Scope,
			Units:  []string{shellSocketUnit(slug), shellServiceUnit(slug)},
			Checks: []reconcile.HealthCheck{{Name: "shell", Type: reconcile.CheckUnit, Target: shellSocketUnit(slug)}},
		})
	}); err != nil {
		return nil, err
	}
	if err := eachKind(ctx, rd, kindSFTPUser, func(r *store.Resource) { logins++ }); err != nil {
		return nil, err
	}
	if logins > 0 {
		out = append(out, capabilities.MonitoringTarget{
			Name: "SSH server", Scope: store.ServerScope(), Units: []string{sshUnit},
			Checks: []reconcile.HealthCheck{{Name: "ssh", Type: reconcile.CheckUnit, Target: sshUnit}},
		})
	}
	return out, nil
}

func (mo *monitoring) Collect(ctx context.Context) ([]capabilities.MetricSample, error) {
	out := mo.m.counts.samples()
	for kind, n := range mo.m.terminals.count() {
		out = append(out, capabilities.MetricSample{Name: "racksail_files_terminals_open", Help: "Terminals open in the panel now.", Labels: map[string]string{"kind": kind}, Value: float64(n)})
	}
	if svc := mo.m.services(); svc != nil && svc.Store != nil {
		users := 0
		_ = eachKind(ctx, svc.Store, kindSFTPUser, func(*store.Resource) { users++ })
		out = append(out, capabilities.MetricSample{Name: "racksail_files_sftp_users", Help: "SFTP users of every account.", Value: float64(users)})
	}
	return out, nil
}

// eachKind calls fn with every resource of a kind that isn't being
// deleted.
func eachKind(ctx context.Context, rd store.Reader, kind string, fn func(*store.Resource)) error {
	cursor := ""
	for {
		page, err := rd.List(ctx, store.Query{Kind: kind, Cursor: cursor, Limit: 500})
		if err != nil {
			return err
		}
		for _, r := range page.Items {
			if r.DeletedAt == nil {
				fn(r)
			}
		}
		if page.Next == "" {
			return nil
		}
		cursor = page.Next
	}
}
