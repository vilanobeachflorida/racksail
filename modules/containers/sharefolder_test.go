package containers

import (
	"context"
	"errors"
	"io/fs"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// An app mounts a folder of a share rather than all of it, as Plex mounts
// the films of one that holds more, and the folder is made when it isn't
// there, with the owner and permissions of what it is in.
func TestAppsMountAFolderOfAShare(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	files := e.Machine.Backend().Files
	media := create(t, e, shareKind, store.ServerScope(), shareSpec{Name: "media"}, nil)
	vol, err := f.storage.Allocate(ctx, e.Store, capabilities.VolumeRequest{
		Owner: capabilities.Owner{ID: media, Kind: shareKind, Scope: store.ServerScope()}, Name: "media", Purpose: capabilities.VolumeShare,
	})
	if err != nil {
		t.Fatal(err)
	}
	share := vol.Volume.Path
	mkdirAll(t, e, share)
	theirs := system.Owner{User: "nobody", Group: "users"}
	if err := files.Chown(ctx, share, theirs); err != nil {
		t.Fatal(err)
	}
	if err := files.Chmod(ctx, share, 0o777|fs.ModeSetgid); err != nil {
		t.Fatal(err)
	}
	if err := files.Mkdir(ctx, share+"/Movies", 0o755, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	id := create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{
		Name: "plex", Image: "plexinc/pms-docker:latest", Volumes: []AppVolume{
			{Type: VolumeShare, Share: media, Folder: "Movies", Path: "/movies", ReadOnly: true},
			{Type: VolumeShare, Share: media, Folder: "TV Shows/New", Path: "/tv"},
		},
	}, nil)
	c, _ := e.Machine.ContainerSpecOf(docker, "plex")
	for target, source := range map[string]string{"/movies": share + "/Movies", "/tv": share + "/TV Shows/New"} {
		if !slices.ContainsFunc(c.Mounts, func(m system.ContainerMount) bool { return m.Target == target && m.Source == source }) {
			t.Errorf("the container mounts %+v, not %s at %s", c.Mounts, source, target)
		}
	}
	for _, dir := range []string{share + "/TV Shows", share + "/TV Shows/New"} {
		info, err := files.Stat(ctx, dir)
		if err != nil || !info.IsDir() || info.Owner != theirs.User || info.Group != theirs.Group || info.Mode != fs.ModeDir|fs.ModeSetgid|0o777 {
			t.Errorf("%s was made %+v, not as the share it is in: %v", dir, info, err)
		}
	}
	if info, err := files.Stat(ctx, share+"/Movies"); err != nil || info.Owner != "root" || info.Perm() != 0o755 {
		t.Errorf("a folder that was there was changed: %+v, %v", info, err)
	}

	// While the storage module is off, the folder is found from where it
	// was mounted last.
	app, err := AppKind.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	m := moduleOf(t, e)
	gone := store.NewID("share")
	moved := slices.Clone(app.Spec.Volumes)
	for i := range moved {
		moved[i].Share = gone
	}
	if got := m.sharePaths(ctx, e.Store, moved, app.Status.Volumes); got[gone] != share {
		t.Errorf("the share is at %q, and %+v were mounted", got[gone], app.Status.Volumes)
	}

	// The archive says which folder it is.
	f.shares.Exported(media, capabilities.ArchiveExport{Items: []capabilities.ArchiveItem{{
		Type: capabilities.ItemShare, Key: "share:media", Title: "media", Resource: media,
		Share: &capabilities.ShareItem{Name: "media", Protocols: []string{"smb"}},
	}}})
	res, err := e.Store.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	out, err := (&appArchive{m: m}).Export(ctx, e.Store, res, "/srv/racksail/archive")
	if err != nil || len(out.Items) != 1 || !slices.Contains(out.Items[0].App.Volumes, capabilities.AppVolume{Share: "share:media", Folder: "TV Shows/New", Path: "/tv"}) {
		t.Errorf("the archive has the app as %+v, %v", out.Items, err)
	}

	// Nothing out of the share is mounted through it.
	for _, folder := range []string{"../appdata", "/etc", "Movies/", "Movies/../..", ".", "a\nb"} {
		err := refusal(t, e, changeset.Change{Op: changeset.OpCreate, Kind: AppKind.Name(), Scope: store.ServerScope(), Spec: spec(t, AppSpec{
			Name: "other", Image: "nginx:1.27", Volumes: []AppVolume{{Type: VolumeShare, Share: media, Folder: folder, Path: "/data"}},
		})})
		if e := i18n.From(err); e == nil || !slices.ContainsFunc(e.Fields, func(f i18n.FieldError) bool { return f.Path == "spec.volumes[0].folder" }) {
			t.Errorf("the folder %q: %v", folder, err)
		}
		if err := (ShareFolderInput{Share: share, Folder: folder}).Validate(); err == nil {
			t.Errorf("the agent was let make %q", folder)
		}
	}
	err = refusal(t, e, changeset.Change{Op: changeset.OpCreate, Kind: AppKind.Name(), Scope: store.ServerScope(), Spec: spec(t, AppSpec{
		Name: "other", Image: "nginx:1.27", Volumes: []AppVolume{{Type: VolumeData, Name: "data", Folder: "Movies", Path: "/data"}},
	})})
	if e := i18n.From(err); e == nil || len(e.Fields) != 1 || e.Fields[0].Path != "spec.volumes[0].folder" {
		t.Errorf("a data volume naming a share's folder: %v", err)
	}
	if err := files.Symlink(ctx, "/etc", share+"/link"); err != nil {
		t.Fatal(err)
	}
	for _, folder := range []string{"link", "link/racksail"} {
		if _, err := MakeShareFolder.Call(ctx, e.Agent, ShareFolderInput{Share: share, Folder: folder}, agent.CallOptions{}); err == nil {
			t.Errorf("%s was followed out of the share", folder)
		}
	}
	if err := (ShareFolderInput{Share: "/etc", Folder: "racksail"}).Validate(); err == nil {
		t.Error("the agent was let make a folder in /etc")
	}
}

// An app a migration brings over mounts the folders its template names. A
// folder that isn't in the share taken in place, such as one the old
// server kept on a disk that stayed behind, is left out with a note, as no
// container is made without it and the disks may be read-only.
func TestImportedAppsMountFoldersOfShares(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	archive := &appArchive{m: moduleOf(t, e)}
	files := path.Join(system.DataDisksDir, "array/media")
	mkdirAll(t, e, files+"/Movies")
	if err := e.Machine.Backend().Files.Symlink(ctx, "/etc", files+"/Away"); err != nil {
		t.Fatal(err)
	}
	const template = `<Container version="2"><Name>plex</Name><Repository>lscr.io/linuxserver/plex</Repository><Network>host</Network>` +
		`<Config Target="/tv" Type="Path" Mode="rw">/mnt/user/media/TV Shows/</Config><Config Target="/movies" Type="Path" Mode="ro">/mnt/user/media/Movies/</Config>` +
		`<Config Target="/away" Type="Path" Mode="ro">/mnt/user/media/Away</Config></Container>`
	volumes := []capabilities.AppVolume{
		{Share: "share:media", Folder: "TV Shows", Path: "/tv"},
		{Share: "share:media", Folder: "Movies", Path: "/movies", ReadOnly: true},
		{Share: "share:media", Folder: "Away", Path: "/away", ReadOnly: true},
	}
	plain := templateItem("app:plain", "plain", "plexinc/pms-docker:latest", "", volumes...)
	share := store.NewID("share")
	req := capabilities.ArchiveImport{
		Scope: store.ServerScope(), Source: capabilities.ArchiveSource{Product: "unraid"},
		Items: []capabilities.ArchiveItem{templateItem("app:plex", "plex", "lscr.io/linuxserver/plex", template, volumes...), plain},
		IDs:   map[string]store.ID{"share:media": share},
		Data:  []capabilities.ImportData{{Item: "share:media", Name: "files", Type: capabilities.ContentFiles, Path: files, Unpacked: true, InPlace: true}},
	}
	for _, item := range req.Items {
		if err := item.Validate(); err != nil {
			t.Fatal(err)
		}
	}
	plan, err := archive.Import(ctx, e.Store, req)
	if err != nil {
		t.Fatal(err)
	}
	for name, app := range importedApps(t, plan) {
		if len(app.Volumes) != 1 || app.Volumes[0] != (AppVolume{Type: VolumeShare, Share: share, Folder: "Movies", Path: "/movies", ReadOnly: true}) {
			t.Errorf("%s mounts %+v", name, app.Volumes)
		}
	}
	if len(plan.Notes) != 4 || plan.Notes[0].Key != "app:plex" || plan.Notes[0].Code != "app_folder_missing" || plan.Notes[0].Params["path"] != "/tv" || !strings.Contains(plan.Notes[0].Message, files+"/TV Shows") {
		t.Errorf("notes %+v", plan.Notes)
	}

	// Copied, the folders come with the share's files, which aren't here
	// yet.
	req.Data[0].InPlace = false
	if plan, err = archive.Import(ctx, e.Store, req); err != nil {
		t.Fatal(err)
	}
	if plex := importedApps(t, plan)["plex"]; len(plan.Notes) != 0 || len(plex.Volumes) != 3 || plex.Volumes[0].Folder != "TV Shows" {
		t.Errorf("with copies: %+v, notes %+v", plex.Volumes, plan.Notes)
	}

	// An item that names what isn't in a share isn't an item.
	for _, v := range []capabilities.AppVolume{{Share: "share:media", Folder: "../appdata", Path: "/a"}, {Share: "share:media", Folder: "/etc", Path: "/a"}} {
		if err := templateItem("app:bad", "bad", "alpine:3.20", "", v).Validate(); err == nil {
			t.Errorf("an item mounting %q is valid", v.Folder)
		}
	}
	if errors.Is(checkShareFolder("Movies"), system.ErrInvalid) {
		t.Error("a plain folder is refused")
	}
}
