package migration

import (
	"context"
	"fmt"
	"log/slog"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/migration/htaccess"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
)

// A password-protected directory reads its users from the file its
// .htaccess files name with AuthUserFile, and its groups from
// AuthGroupFile's, which the old server keeps wherever it likes, often
// outside the site. Those named by an absolute path come over as data of
// the site, htpasswd-1 and on, copied from the source over SSH; once the
// import's accounts exist, the load puts them in the account's .htpasswds
// directory as the account's own, through the files module, and has the
// site's copied .htaccess files name them there before the site's files
// are put in place. A relative path is relative to the old server's
// Apache, which the migration can't know, so the plan lists it for
// setting by hand.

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

// sitePasswordFiles are the password files a site's .htaccess files name:
// those with absolute paths, sorted, which come over as htpasswd-1 and
// on, and the others, which don't.
func sitePasswordFiles(rep htaccess.Result) (abs, other []string) {
	for _, p := range rep.PasswordFiles {
		if path.IsAbs(p) && path.Clean(p) == p && len(p) <= 4096 && !strings.ContainsAny(p, "\x00\r\n") {
			abs = append(abs, p)
		} else {
			other = append(other, p)
		}
	}
	slices.Sort(abs)
	abs = slices.Compact(abs)
	if len(abs) > maxPasswordFiles {
		other = append(other, abs[maxPasswordFiles:]...)
		abs = abs[:maxPasswordFiles]
	}
	return abs, other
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
// the source, over SSH.
func passwordTransfers(mig *store.Object[MigrationSpec, MigrationStatus], items []capabilities.ArchiveItem) []hooks.ImportTransfer {
	ep := mig.Spec.Settings.Endpoint()
	if ep == nil {
		return nil
	}
	var out []hooks.ImportTransfer
	for _, it := range items {
		if it.Type != capabilities.ItemSite {
			continue
		}
		abs, _ := sitePasswordFiles(mig.Status.Htaccess[it.Key])
		for n, p := range abs {
			if _, ok := it.DataNamed(passwordDataName(n)); ok {
				out = append(out, hooks.ImportTransfer{Item: it.Key, Data: passwordDataName(n), Method: hooks.TransferRsync, SSH: ep, Path: p})
			}
		}
	}
	return out
}

// placePasswordFiles puts the password files of an import's sites in
// their accounts' .htpasswds directories and has the sites' copied
// .htaccess files name them there, before the sites' files are put in
// place. What it can't place stays as the old server had it, which the
// job's log says.
func (m *Module) placePasswordFiles(ctx context.Context, mig *store.Object[MigrationSpec, MigrationStatus], rec ImportRecord, rep jobs.Reporter) error {
	svc := m.services()
	copied := map[string]TransferState{}
	for _, t := range mig.Status.Transfers {
		if t.Error == "" && !t.SyncedAt.IsZero() {
			copied[t.Item+" "+t.Data] = t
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
			abs, _ := sitePasswordFiles(res)
			if len(abs) == 0 {
				continue
			}
			if files == nil {
				f, err := capabilities.Files.Get(svc.Capabilities)
				if err != nil {
					rep.Log(slog.LevelWarn, "the sites' password files stay behind while the files module is off", "err", err)
					return nil
				}
				files = f
			}
			root, err := files.Root(ctx, svc.Store, acct)
			if err != nil {
				return err
			}
			dir := passwordsDir + "/" + safeName(renamed(mig.Spec, it.Site.Domain))
			if err := files.MakeDir(ctx, acct, dir, 0o750); err != nil {
				return fmt.Errorf("making %s's %s: %w", it.Site.Domain, dir, err)
			}
			to := map[string]string{}
			for n, p := range abs {
				name := passwordDataName(n)
				d, ok := it.DataNamed(name)
				t, done := copied[it.Key+" "+name]
				if !ok || !done {
					continue
				}
				src, _ := dataPath(mig.ID, t.Account, it.Key, d)
				f, err := agent.ReadFile.Call(ctx, svc.Agent, agent.ReadFileInput{Path: src, MaxBytes: 1 << 20}, agent.CallOptions{Owner: mig.ID})
				if err != nil {
					return fmt.Errorf("reading the copy of %s: %w", p, err)
				}
				if err := writeAccountFile(ctx, files, acct, dir+"/"+name, f.Content); err != nil {
					return fmt.Errorf("putting %s in place: %w", p, err)
				}
				to[p] = path.Join(root, dir, name)
			}
			if len(to) == 0 {
				continue
			}
			fd, ok := it.DataNamed("files")
			t, done := copied[it.Key+" files"]
			if !ok || !done {
				continue
			}
			base, _ := dataPath(mig.ID, t.Account, it.Key, fd)
			var seen []string
			for _, l := range res.Lines {
				if l.Reason != "password" || slices.Contains(seen, l.File) {
					continue
				}
				seen = append(seen, l.File)
				if err := rewriteStaged(ctx, svc.Agent, mig.ID, path.Join(base, it.Site.Root, l.File), to); err != nil {
					return err
				}
			}
		}
	}
	return nil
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
