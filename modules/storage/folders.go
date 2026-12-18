package storage

import (
	"context"
	"encoding/json"
	"net/http"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// A pool taken in from another server, an Unraid array say, keeps its
// files in folders at its top. Its page lists them, so whoever took the
// disks in can see that their files are all there before they make the
// pool writable, and share a folder where it is rather than copy it into
// a new share.

// Errors of folders taken in place.
var (
	ErrFolderUnmounted = i18n.Define("storage.folder_unmounted", http.StatusConflict, "The pool {pool} isn't mounted, so its folders can't be taken in place now. Its problems say why.")
	ErrFolderNotOnPool = i18n.Define("storage.folder_not_on_pool", http.StatusUnprocessableEntity, "{folder} isn't a folder of the pool {pool}, which is mounted at {mount}.")
	ErrFolderOwn       = i18n.Define("storage.folder_own", http.StatusConflict, "{folder} is where Racksail keeps its own data on the pool {pool}, so it can't be taken in place.")
	ErrFolderUsed      = i18n.Define("storage.folder_used", http.StatusConflict, "{place} keeps the data of the {kind} {owner}, so {folder} can't be taken in place: a folder is taken in place once, never inside or around another volume.")
	ErrFolderVolume    = i18n.Define("storage.folder_volume", http.StatusConflict, "{place} is the volume {volume}, so {folder} can't be taken in place: a folder is taken in place once, never inside or around another volume.")
)

// ownNames are the names at the top of a pool that are Racksail's own: the
// folders the module puts the volumes it makes in, one for each purpose
// (volumePath), and SnapRAID's parity and content files, which a parity
// pool's disks keep at their top. Hidden names, those that start with a
// dot, are its own too, such as .snapshots, a parity pool's .cache on
// another pool, and the folder of the server's own data on a server that
// runs from a USB stick (usb.DataFolder).
var ownNames = []string{
	string(capabilities.VolumeShare) + "s", string(capabilities.VolumeApp) + "s",
	string(capabilities.VolumeVM) + "s", string(capabilities.VolumeBackup) + "s",
	"snapraid.parity", "snapraid.content", usb.DataFolder,
}

// ownFolder reports whether a name at the top of a pool is Racksail's own,
// or hidden.
func ownFolder(name string) bool {
	return strings.HasPrefix(name, ".") || slices.Contains(ownNames, name)
}

// overlaps reports whether one directory is another, holds it or lies
// inside it.
func overlaps(a, b string) bool {
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

// resourceWords name a resource as a sentence does: its kind's title in
// lowercase, and its name, or its ID when its spec has none.
func resourceWords(kinds *store.KindRegistry, r *store.Resource) (kind, name string) {
	kind = r.Kind
	if kinds != nil {
		if k, ok := kinds.Get(r.Kind); ok && k.Info().Title != "" {
			kind = strings.ToLower(k.Info().Title)
		}
	}
	name = string(r.ID)
	var named struct {
		Name string `json:"name"`
	}
	if json.Unmarshal(r.Spec, &named) == nil && named.Name != "" {
		name = named.Name
	}
	return kind, name
}

var _ capabilities.ExistingChecker = (*allocation)(nil)

// CheckExisting implements capabilities.ExistingChecker.
func (a *allocation) CheckExisting(ctx context.Context, rd store.Reader, pool store.ID, dir string, owner store.ID) error {
	var kinds *store.KindRegistry
	if svc := a.m.services(); svc != nil {
		kinds = svc.Kinds
	}
	return checkExisting(ctx, rd, kinds, pool, dir, owner)
}

// checkExisting says why a folder a person chose can't become a volume as
// it is. It is held to more than a volume's own validation holds an
// existing directory to, which takes whatever a migration found, such as
// an Unraid share called backups: a folder at the top of the pool where
// the module puts volumes would hold the next ones it makes there.
func checkExisting(ctx context.Context, rd store.Reader, kinds *store.KindRegistry, id store.ID, dir string, owner store.ID) error {
	pool, err := Pool.Get(ctx, rd, id)
	if err != nil || pool.Deleted() || pool.Labels[capabilities.OwnerLabel] != "" {
		// Disks mounted for a migration to copy from aren't the server's.
		return ErrPoolMissing.New("pool", string(id))
	}
	mount := poolMount(pool.Spec.Name)
	rel, under := strings.CutPrefix(dir, mount+"/")
	if !under || rel == "" || path.Clean(dir) != dir || slices.Contains(strings.Split(rel, "/"), "..") {
		return ErrFolderNotOnPool.New("folder", dir, "pool", pool.Spec.Name, "mount", mount)
	}
	if top, _, _ := strings.Cut(rel, "/"); ownFolder(top) {
		return ErrFolderOwn.New("folder", dir, "pool", pool.Spec.Name)
	}
	if !pool.Status.Mounted {
		// What is below the mount point then is the system disk's.
		return ErrFolderUnmounted.New("pool", pool.Spec.Name)
	}
	volumes, err := listAll(ctx, rd, Volume, store.Query{Index: map[string]string{"pool": string(pool.ID)}})
	if err != nil {
		return err
	}
	for _, v := range volumes {
		made := store.ID(v.Labels[capabilities.OwnerLabel])
		place := volumeLocation(pool.Spec, string(made), v.Spec)
		if (owner != "" && made == owner) || !overlaps(place, dir) {
			continue
		}
		if made != "" {
			if r, err := rd.Get(ctx, made); err == nil && !r.Deleted() {
				kind, name := resourceWords(kinds, r)
				return ErrFolderUsed.New("place", place, "kind", kind, "owner", name, "folder", dir)
			}
		}
		return ErrFolderVolume.New("place", place, "volume", v.Spec.Name, "folder", dir)
	}
	return nil
}

// PoolFolder is a folder at the top of a pool.
type PoolFolder struct {
	Name string `json:"name" doc:"The folder's name" example:"Movies"`
	Path string `json:"path" doc:"Where the folder is on the server" example:"/mnt/racksail/media/Movies"`
	// Volume is a volume that is the folder, or that lies inside it, as a
	// share made of the folder where it is is.
	Volume store.ID `json:"volume,omitempty" doc:"The volume that is the folder or lies inside it, such as the one a share made of the folder where it is keeps its files in; left out while the folder is in no volume"`
	Inside bool     `json:"inside,omitempty" doc:"Whether that volume is a folder inside this one, rather than this folder itself"`
	// Owner and the rest name what the volume keeps the data of, when the
	// person may see it.
	Owner     store.ID `json:"owner,omitempty" doc:"The resource the volume keeps the data of, such as a share"`
	OwnerKind string   `json:"ownerKind,omitempty" doc:"That resource's kind" example:"shares.share"`
	OwnerName string   `json:"ownerName,omitempty" doc:"That resource's name" example:"Movies"`
}

// PoolFolders are the folders at the top of a pool.
type PoolFolders struct {
	Mount   string       `json:"mount" doc:"Where the pool is mounted, the merged view of a parity pool's disks"`
	Mounted bool         `json:"mounted" doc:"Whether the pool is mounted; its folders are only listed while it is"`
	Folders []PoolFolder `json:"folders" doc:"The folders at the top of the pool, by name, leaving out hidden ones and those that are Racksail's own"`
}

type poolFoldersInput struct {
	ID store.ID `path:"id" doc:"The pool's ID"`
}

type poolFoldersOutput struct {
	Body PoolFolders
}

// poolFolders lists the folders at the top of a pool's mount, with the
// volume that is each or lies inside it. The agent reads that one
// directory alone, without following links, so it neither changes
// anything, on a read-only pool too, nor walks the trees below, however
// many files they hold.
func (m *Module) poolFolders(ctx context.Context, id store.ID) (PoolFolders, error) {
	svc, err := m.running()
	if err != nil {
		return PoolFolders{}, err
	}
	pool, err := Pool.Get(ctx, svc.Store, id)
	if err != nil {
		return PoolFolders{}, err
	}
	mount := poolMount(pool.Spec.Name)
	out := PoolFolders{Mount: mount, Mounted: pool.Status.Mounted, Folders: []PoolFolder{}}
	if !out.Mounted {
		// What is below the mount point then is the system disk's.
		return out, nil
	}
	client, err := capabilities.AgentOf(ctx, svc.Capabilities, svc.Agent, pool.Server)
	if err != nil {
		return PoolFolders{}, err
	}
	list, err := agent.ListDir.Call(ctx, client, agent.PathInput{Path: mount}, agent.CallOptions{Owner: pool.ID})
	if err != nil {
		return PoolFolders{}, err
	}
	volumes, err := listAll(ctx, svc.Store, Volume, store.Query{Index: map[string]string{"pool": string(pool.ID)}})
	if err != nil {
		return PoolFolders{}, err
	}
	for _, e := range list.Entries {
		name := path.Base(e.Path)
		// A link is no folder of the pool, wherever it leads.
		if !e.IsDir() || ownFolder(name) {
			continue
		}
		f := PoolFolder{Name: name, Path: mount + "/" + name}
		if err := folderUse(ctx, svc, pool.Spec, volumes, &f); err != nil {
			return PoolFolders{}, err
		}
		out.Folders = append(out.Folders, f)
	}
	slices.SortFunc(out.Folders, func(a, b PoolFolder) int {
		if c := strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out, nil
}

// folderUse fills in the volume that is a folder, or else the first that
// lies inside it, and what that keeps the data of when the person may see
// it.
func folderUse(ctx context.Context, svc *modules.Services, pool PoolSpec, volumes []*store.Object[VolumeSpec, VolumeStatus], f *PoolFolder) error {
	var found *store.Object[VolumeSpec, VolumeStatus]
	for _, v := range volumes {
		place := volumeLocation(pool, v.Labels[capabilities.OwnerLabel], v.Spec)
		if place == f.Path {
			found, f.Inside = v, false
			break
		}
		if found == nil && strings.HasPrefix(place, f.Path+"/") {
			found, f.Inside = v, true
		}
	}
	if found == nil {
		return nil
	}
	f.Volume = found.ID
	made := store.ID(found.Labels[capabilities.OwnerLabel])
	if made == "" {
		return nil
	}
	r, err := svc.Store.Get(ctx, made)
	if store.ErrNotFound.Is(err) || err == nil && r.Deleted() {
		return nil
	}
	if err != nil {
		return err
	}
	readable, err := api.Readable(ctx, svc.Authorizer, []*store.Resource{r})
	if err != nil || len(readable) == 0 {
		return err
	}
	_, name := resourceWords(svc.Kinds, r)
	f.Owner, f.OwnerKind, f.OwnerName = r.ID, r.Kind, name
	return nil
}
