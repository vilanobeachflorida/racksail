package migration

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/migration/htaccess"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

// A password-protected directory reads its users from the file its
// .htaccess files name with AuthUserFile, and its groups from
// AuthGroupFile's, which the old server keeps wherever it likes. The
// .htaccess files are the account's own, so what they name only comes
// over from where the source says the account's files are, such as its
// home, through no link that leads elsewhere, read there as the account's
// own user when the migration signs in as root: anything else would let
// an account name a file only root reads and find it among its own here.
// Those come over as data of the site, htpasswd-1 and on, copied from the
// source over SSH; once the import's accounts exist, the load checks each
// copy is a password file and puts it in the account's .htpasswds
// directory as the account's own, through the files module, and has the
// site's copied .htaccess files name them there before the site's files
// are put in place. The plan lists the others, and those named by a
// relative path, which only the old server's Apache resolves, for setting
// by hand.

// passwordData starts the names of the data a site's password files come
// over as.
const passwordData = "htpasswd-"

// maxPasswordFiles is how many password files of one site come over.
const maxPasswordFiles = 20

// passwordsDir is where an account keeps the password files of its sites'
// protected directories, within its directory.
const passwordsDir = ".htpasswds"

// isPasswordData reports whether an item's data is one of its site's
// password files, which the migration places itself rather than the
// module that imports the site.
func isPasswordData(name string) bool { return strings.HasPrefix(name, passwordData) }

// passwordDataName is the name of a site's nth password file's data,
// counting from 0.
func passwordDataName(n int) string { return passwordData + strconv.Itoa(n+1) }

// Why a password file is set by hand.
const (
	// handRelative is a file named by a relative path, which only the old
	// server's Apache resolves.
	handRelative = "relative"
	// handOutside is a file outside where the source says the account's
	// files are.
	handOutside = "outside"
	// handLimit is a file beyond the most of one site that come over.
	handLimit = "limit"
)

// handFile is a password file the plan says to set by hand, and why.
type handFile struct {
	path, reason string
}

// sitePasswordFiles are the password files a site's .htaccess files name:
// those that come over, sorted, as htpasswd-1 and on, and those set by
// hand with why.
func sitePasswordFiles(rep htaccess.Result) (copied []string, byHand []handFile) {
	for _, p := range rep.PasswordFiles {
		switch {
		case !path.IsAbs(p) || path.Clean(p) != p || len(p) > 4096 || strings.ContainsAny(p, "\x00\r\n"):
			byHand = append(byHand, handFile{p, handRelative})
		case !passwordHome(rep.Home) || !strings.HasPrefix(p, rep.Home+"/"):
			byHand = append(byHand, handFile{p, handOutside})
		default:
			copied = append(copied, p)
		}
	}
	slices.Sort(copied)
	copied = slices.Compact(copied)
	if len(copied) > maxPasswordFiles {
		for _, p := range copied[maxPasswordFiles:] {
			byHand = append(byHand, handFile{p, handLimit})
		}
		copied = copied[:maxPasswordFiles]
	}
	return copied, byHand
}

// passwordHome reports whether a source said where its password files
// may come from: a directory below the root, as a clean absolute path.
func passwordHome(home string) bool {
	return path.IsAbs(home) && path.Clean(home) == home && home != "/" && !strings.ContainsAny(home, "\x00\r\n")
}

// addPasswordData has the sites whose .htaccess files name password files
// by absolute paths carry those files as data, after a scan.
func addPasswordData(inv *hooks.ImportInventory, reports map[string]htaccess.Result) {
	add := func(items []capabilities.ArchiveItem) {
		for i := range items {
			it := &items[i]
			if it.Type != capabilities.ItemSite {
				continue
			}
			abs, _ := sitePasswordFiles(reports[it.Key])
			for n := range abs {
				name := passwordDataName(n)
				if _, ok := it.DataNamed(name); !ok {
					it.Data = append(it.Data, capabilities.ItemData{Name: name, Type: capabilities.ContentFiles, Format: capabilities.FormatRaw})
				}
			}
		}
	}
	if inv == nil {
		return
	}
	add(inv.Items)
	for i := range inv.Accounts {
		add(inv.Accounts[i].Items)
	}
}

// passwordTransfers copy the password files of the sites among items from
// the source, over SSH, read as the user the site's files are read as, of
// those the importer's transfers copy, or as the account's own user the
// source named.
func passwordTransfers(mig *store.Object[MigrationSpec, MigrationStatus], items []capabilities.ArchiveItem, sites []hooks.ImportTransfer) []hooks.ImportTransfer {
	ep := mig.Spec.Settings.Endpoint()
	if ep == nil {
		return nil
	}
	readers := map[string]string{}
	for _, t := range sites {
		if t.Data == "files" && t.Method == hooks.TransferRsync {
			readers[t.Item] = t.As
		}
	}
	var out []hooks.ImportTransfer
	for _, it := range items {
		if it.Type != capabilities.ItemSite {
			continue
		}
		rep := mig.Status.Htaccess[it.Key]
		as, ok := readers[it.Key]
		if !ok || as == "" {
			as = rep.User
		}
		copied, _ := sitePasswordFiles(rep)
		for n, p := range copied {
			if _, ok := it.DataNamed(passwordDataName(n)); ok {
				out = append(out, hooks.ImportTransfer{Item: it.Key, Data: passwordDataName(n), Method: hooks.TransferRsync, SSH: ep, Path: p, As: as})
			}
		}
	}
	return out
}

// ErrPasswordFileOutside says a password file isn't where the source says
// the account's files are once the links on its way are followed.
var ErrPasswordFileOutside = i18n.Define("migration.password_file_outside", http.StatusUnprocessableEntity,
	"{file} isn't within {home} on the old server once its links are followed, so it doesn't come over; copy it and set its path by hand.")

// pullPasswordFile copies a site's password file from the source: one
// within where the source says the account's files are, once every link
// on the way is followed, read as the user the site's files are read as,
// so a link the account makes after that check still brings nothing that
// user couldn't read, and writing no more than maxBytes. It says who it
// read the file as, none for the user signed in as.
func pullPasswordFile(ctx context.Context, s *remote.Session, mig *store.Object[MigrationSpec, MigrationStatus], t hooks.ImportTransfer, dest string, maxBytes int64) (remote.PullStats, string, error) {
	rep := mig.Status.Htaccess[t.Item]
	copied, _ := sitePasswordFiles(rep)
	if !slices.Contains(copied, t.Path) {
		return remote.PullStats{}, "", ErrPasswordFileOutside.New("file", t.Path, "home", rep.Home)
	}
	resolved, err := s.Resolve(ctx, rep.Home, t.Path)
	if err != nil {
		return remote.PullStats{}, "", err
	}
	if resolved[1] != resolved[0]+strings.TrimPrefix(t.Path, rep.Home) {
		return remote.PullStats{}, "", ErrPasswordFileOutside.New("file", t.Path, "home", rep.Home)
	}
	as, err := readAs(s, t, t.Path)
	if err != nil {
		return remote.PullStats{}, "", err
	}
	src := t.Path
	if t.As == "" && s.User() == "root" {
		// Read as root only what is root's all the way, from where it
		// leads, and otherwise as the user who could change it.
		rs, err := s.Readers(ctx, t.Path)
		if err != nil {
			return remote.PullStats{}, "", err
		}
		if rs[0].Shared != "" {
			return remote.PullStats{}, "", source.ErrSharedDirectory.New("dir", rs[0].Shared, "item", t.Path)
		}
		as, src = rs[0].As, rs[0].Path
	}
	stats, err := s.PullFile(ctx, as, src, dest, mig.Spec.BandwidthKiB, maxBytes)
	return stats, as, err
}

// placePasswordFiles puts the password files of an import's sites in
// their accounts' .htpasswds directories and has the sites' copied
// .htaccess files name them there, before the sites' files are put in
// place. What it can't place stays as the old server had it, which the
// job's log says, and the rest go on.
func (m *Module) placePasswordFiles(ctx context.Context, mig *store.Object[MigrationSpec, MigrationStatus], rec ImportRecord, rep jobs.Reporter) {
	svc := m.services()
	done := map[string]TransferState{}
	for _, t := range mig.Status.Transfers {
		if t.Error == "" && !t.SyncedAt.IsZero() {
			done[t.Item+" "+t.Data] = t
		}
	}
	var files capabilities.AccountFiles
	c := choose(mig.Spec, mig.Status.Inventory)
	for _, a := range c.accounts {
		acct, ok := rec.Accounts[a.source]
		if !ok {
			continue
		}
		for _, it := range a.items {
			if it.Type != capabilities.ItemSite || rec.Resources[it.Key] == "" {
				continue
			}
			res := mig.Status.Htaccess[it.Key]
			copied, _ := sitePasswordFiles(res)
			if len(copied) == 0 {
				continue
			}
			if files == nil {
				f, err := capabilities.Files.Get(svc.Capabilities)
				if err != nil {
					rep.Log(slog.LevelWarn, "the sites' password files stay behind while the files module is off", "err", err)
					return
				}
				files = f
			}
			root, err := files.Root(ctx, svc.Store, acct)
			if err != nil {
				rep.Log(slog.LevelWarn, "a site's password files stay behind", "site", siteTitle(it), "err", err)
				continue
			}
			dir := passwordsDir + "/" + safeName(cmp.Or(renamed(mig.Spec, it.Site.Domain), it.Key))
			if err := files.MakeDir(ctx, acct, dir, 0o750); err != nil {
				rep.Log(slog.LevelWarn, "a site's password files stay behind", "site", siteTitle(it), "dir", dir, "err", err)
				continue
			}
			to := map[string]string{}
			for n, p := range copied {
				name := passwordDataName(n)
				if err := placePasswordFile(ctx, svc.Agent, files, mig, it, acct, dir+"/"+name, done); err != nil {
					rep.Log(slog.LevelWarn, "a password file stays behind; set it by hand", "site", siteTitle(it), "file", p, "err", err)
					continue
				}
				to[p] = path.Join(root, dir, name)
			}
			if len(to) == 0 {
				continue
			}
			fd, ok := it.DataNamed("files")
			t, copiedFiles := done[it.Key+" files"]
			if !ok || !copiedFiles {
				continue
			}
			base, _ := dataPath(mig.ID, t.Account, it.Key, fd)
			var seen []string
			for _, l := range res.Lines {
				if l.Reason != "password" || slices.Contains(seen, l.File) {
					continue
				}
				seen = append(seen, l.File)
				staged := path.Join(base, it.Site.Root, l.File)
				if !strings.HasPrefix(staged, base+"/") {
					rep.Log(slog.LevelWarn, "a .htaccess file outside the site's copy isn't changed", "site", siteTitle(it), "file", l.File)
					continue
				}
				if err := rewriteStaged(ctx, svc.Agent, mig.ID, staged, to); err != nil {
					rep.Log(slog.LevelWarn, "a .htaccess file still names the old server's password files", "site", siteTitle(it), "file", l.File, "err", err)
				}
			}
		}
	}
}

// placePasswordFile puts the copy of a site's password file in its
// account's .htpasswds directory, once it is a regular file that is what
// AuthUserFile and AuthGroupFile read.
func placePasswordFile(ctx context.Context, client agent.Client, files capabilities.AccountFiles, mig *store.Object[MigrationSpec, MigrationStatus],
	it capabilities.ArchiveItem, acct store.ID, file string, done map[string]TransferState) error {
	name := path.Base(file)
	d, ok := it.DataNamed(name)
	t, copied := done[it.Key+" "+name]
	if !ok || !copied {
		return errors.New("it wasn't copied")
	}
	src, _ := dataPath(mig.ID, t.Account, it.Key, d)
	// ReadFile reads only a regular file, reached through no link.
	f, err := agent.ReadFile.Call(ctx, client, agent.ReadFileInput{Path: src, MaxBytes: htaccess.MaxPasswordFile}, agent.CallOptions{Owner: mig.ID})
	if err != nil {
		return fmt.Errorf("reading its copy: %w", err)
	}
	if err := htaccess.CheckPasswordFile(f.Content); err != nil {
		return fmt.Errorf("its copy isn't a password file: %w", err)
	}
	return writeAccountFile(ctx, files, acct, file, f.Content)
}

// writeAccountFile writes a file of an account's, as the account's own.
func writeAccountFile(ctx context.Context, files capabilities.AccountFiles, acct store.ID, name string, data []byte) error {
	w, err := files.Create(ctx, acct, name, 0o640)
	if err != nil {
		return err
	}
	if _, err := w.Write(data); err != nil {
		_ = w.Close()
		return err
	}
	return w.Close()
}

// rewriteStaged has a copied .htaccess file name the password files where
// to says they are now.
func rewriteStaged(ctx context.Context, client agent.Client, id store.ID, p string, to map[string]string) error {
	f, err := agent.ReadFile.Call(ctx, client, agent.ReadFileInput{Path: p, MaxBytes: 1 << 20}, agent.CallOptions{Owner: id})
	if err != nil {
		// A file the copy no longer has names nothing.
		return nil
	}
	out, changed := htaccess.RewritePasswordFiles(f.Content, to)
	if !changed {
		return nil
	}
	_, err = agent.WriteFile.Call(ctx, client, agent.WriteFileInput{Path: p, Content: out, Mode: 0o644, Owner: system.Owner{User: remote.User, Group: remote.User}}, agent.CallOptions{Owner: id})
	return err
}
