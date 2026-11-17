package migration

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

// The migration copies every transfer method itself: rsync, dump and IMAP
// over the network, downloads over HTTPS, archive transfers out of the
// archive uploaded or fetched, mounted transfers from directories mounted
// here, and adopt transfers, whose data stays where it is. A source's own
// copier takes the transfers it says it copies. What neither can copy, such
// as an archive transfer of a source that has no archive, is known when
// the source is scanned, and the plan says so of each item, rather than
// each copy failing when it comes to it.

// UnsupportedTransfer is a transfer neither the migration nor its source
// can copy, which the plan warns of.
type UnsupportedTransfer struct {
	Item   string `json:"item" doc:"The key of the item whose data it is"`
	Data   string `json:"data" doc:"The name of the item's data"`
	Method string `json:"method" doc:"How the source copies it"`
	Reason string `json:"reason" doc:"Why it can't be copied here"`
}

// downloadDir holds the archives downloads fetch for archive transfers,
// and the archive a download reach fetched: a name no account's directory
// has, as safeName never starts one with a dot.
func downloadDir(o *opened) string { return remote.StagingDir(o.mig.ID) + "/.download" }

// mounts are where the places mounted and adopt transfers' paths start
// with are on this server: the storage module's mounts of the source's
// pools, and the directory of a mounted source.
func (o *opened) mounts() map[string]string {
	out := map[string]string{}
	for k, v := range o.mig.Status.Mounts {
		out[k] = v
	}
	if o.env.Mounted != nil {
		if _, taken := out[source.MountedPlace]; !taken {
			out[source.MountedPlace] = o.env.Mounted.Root()
		}
	}
	return out
}

// supported says why a transfer can't be copied, or nil when it can: the
// source copies it itself, or the migration has what its method needs.
func (o *opened) supported(t hooks.ImportTransfer, items map[string]capabilities.ArchiveItem, downloads map[string]bool) error {
	if c, ok := o.inner.(source.Copier); ok && c.Copies(t) {
		return nil
	}
	switch t.Method {
	case hooks.TransferRsync, hooks.TransferDump, hooks.TransferIMAP:
		return nil
	case hooks.TransferDownload:
		if t.ID != "" {
			return nil
		}
		if it, ok := items[t.Item]; ok {
			if d, ok := it.DataNamed(t.Data); ok && directoryData(d.Format) {
				return fmt.Errorf("a download fetches a file, and %s's %s is a directory, which archive transfers take out of a download", it.Title, t.Data)
			}
		}
		return nil
	case hooks.TransferArchive:
		if t.Archive != "" {
			if !downloads[t.Archive] {
				return fmt.Errorf("no download is called %s", t.Archive)
			}
			return nil
		}
		if o.env.Archive == nil {
			return fmt.Errorf("the source is reached without an archive uploaded or fetched to take it out of")
		}
		return nil
	case hooks.TransferMounted, hooks.TransferAdopt:
		place, _, _ := strings.Cut(t.Path, "/")
		if _, ok := o.mounts()[place]; ok {
			return nil
		}
		if o.poolOf(place) == nil {
			return fmt.Errorf("%s is no place of a pool the source has, nor a directory mounted here", place)
		}
		if t.Method == hooks.TransferAdopt && !o.m.hasStorage() {
			return fmt.Errorf("the storage module, which takes disks in where they are, is off")
		}
		if t.Method == hooks.TransferMounted && !o.m.hasStorage() {
			return fmt.Errorf("the storage module, which mounts the source's disks, is off")
		}
		return nil
	}
	return fmt.Errorf("%s isn't a method this server copies by: it copies by %s", t.Method, methodNames())
}

// methodNames lists the methods the migration copies by.
func methodNames() string {
	out := make([]string, len(hooks.TransferMethods))
	for i, m := range hooks.TransferMethods {
		out[i] = string(m)
	}
	return strings.Join(out, ", ")
}

// poolOf is the source's pool a place belongs to, from the inventory.
func (o *opened) poolOf(place string) *capabilities.PoolItem {
	inv := o.mig.Status.Inventory
	if inv == nil {
		return nil
	}
	for _, it := range inventoryItems(inv) {
		if it.Pool != nil && slices.Contains(it.Pool.Places(), place) {
			return it.Pool
		}
	}
	return nil
}

// inventoryItems are every item an inventory has, the source's own and
// its accounts'.
func inventoryItems(inv *hooks.ImportInventory) []capabilities.ArchiveItem {
	all := slices.Clone(inv.Items)
	for _, a := range inv.Accounts {
		all = append(all, a.Items...)
	}
	return all
}

// unsupportedOf asks the source how every item with data would come over
// and lists what can't, for the plan.
func (o *opened) unsupportedOf(ctx context.Context, inv *hooks.ImportInventory) ([]UnsupportedTransfer, error) {
	data := withData(inventoryItems(inv))
	if len(data) == 0 {
		return nil, nil
	}
	transfers, err := o.importer.Transfers(ctx, data)
	if err != nil {
		return nil, err
	}
	return o.unsupported(transfers, data), nil
}

// unsupported lists the transfers that can't be copied, of the items
// given.
func (o *opened) unsupported(transfers []hooks.ImportTransfer, data []capabilities.ArchiveItem) []UnsupportedTransfer {
	items := map[string]capabilities.ArchiveItem{}
	for _, it := range data {
		items[it.Key] = it
	}
	downloads := map[string]bool{}
	for _, t := range transfers {
		if t.Method == hooks.TransferDownload && t.ID != "" {
			downloads[t.ID] = true
		}
	}
	var out []UnsupportedTransfer
	for _, t := range transfers {
		if t.Method == hooks.TransferDownload && t.ID != "" {
			continue
		}
		if err := o.supported(t, items, downloads); err != nil {
			out = append(out, UnsupportedTransfer{Item: t.Item, Data: t.Data, Method: string(t.Method), Reason: err.Error()})
		}
	}
	return out
}

// hasStorage reports whether the storage module's pools are there to
// mount the source's disks.
func (m *Module) hasStorage() bool {
	svc := m.services()
	if svc == nil || svc.Capabilities == nil {
		return false
	}
	_, err := capabilities.Storage.Get(svc.Capabilities)
	return err == nil
}

// placePath splits a mounted or adopt transfer's path into the directory
// its place is mounted at and the path below it.
func placePath(t hooks.ImportTransfer, mounts map[string]string) (root, rel string, err error) {
	full, err := t.Under(mounts)
	if err != nil {
		return "", "", err
	}
	place, _, _ := strings.Cut(t.Path, "/")
	root = mounts[place]
	rel = strings.TrimPrefix(strings.TrimPrefix(full, root), "/")
	return path.Clean(root), rel, nil
}

// copyArchive takes the data of the archive transfers at idx, all of one
// archive, out of it in one pass, filling their states.
func (m *Module) copyArchive(ctx context.Context, o *opened, archive *remote.Archive, idx []int, transfers []hooks.ImportTransfer, dests []copyDest, states []TransferState) {
	members := make([]remote.ExtractMember, len(idx))
	for k, i := range idx {
		t := transfers[i]
		members[k] = remote.ExtractMember{Path: t.Path, Dest: dests[i].path, Directory: dests[i].dir, Exclude: t.Exclude}
	}
	stats, err := archive.Extract(ctx, members, o.room(ctx))
	for k, i := range idx {
		switch {
		case err != nil:
			states[i].Error = err.Error()
		case !stats[k].Found:
			states[i].Error = fmt.Sprintf("the archive has no %s", transfers[i].Path)
		default:
			states[i].SizeBytes, states[i].Files, states[i].Copied = stats[k].Bytes, stats[k].Files, stats[k].Files
		}
	}
}

// copyDest is where a transfer's data goes in the staging directory.
type copyDest struct {
	path string
	dir  bool
}

// room is the most a copy may write: what the staging directory's disk
// has free beyond what the server keeps, or the most any copy writes when
// the server can't tell.
func (o *opened) room(ctx context.Context) int64 {
	if r := o.m.stagingRoom(ctx); r.ok {
		return max(min(r.free, remote.MaxExtractBytes), 1)
	}
	return remote.MaxExtractBytes
}

// copyMounted copies a mounted transfer's data from where its place is
// mounted.
func (m *Module) copyMounted(ctx context.Context, o *opened, t hooks.ImportTransfer, dest copyDest) (remote.CopyStats, error) {
	root, rel, err := placePath(t, o.mounts())
	if err != nil {
		return remote.CopyStats{}, err
	}
	return remote.CopyMountedPath(ctx, m.services().Agent, o.mig.ID, remote.CopyMountedInput{
		Root: root, Path: rel, Dest: dest.path, Directory: dest.dir, Exclude: t.Exclude, MaxBytes: o.room(ctx),
	})
}

// checkAdopted checks an adopt transfer's data is where it says, in a
// place taken in where it is, which the import reads in place.
func (m *Module) checkAdopted(ctx context.Context, o *opened, t hooks.ImportTransfer) error {
	root, rel, err := placePath(t, o.mounts())
	if err != nil {
		return err
	}
	mnt, err := remote.OpenMounted(ctx, m.services().Agent, o.mig.ID, root)
	if err != nil {
		return err
	}
	if rel == "" {
		return nil
	}
	parent, name := path.Split(rel)
	entries, _, err := mnt.List(ctx, strings.TrimSuffix(parent, "/"), 0)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if path.Base(e.Name) == name {
			return nil
		}
	}
	return fmt.Errorf("%s isn't on the source's disks", t.Path)
}

// keepOpened keeps in the status what opening the source found of the
// archive it reads: the SHA-256 an upload was checked to make, and the
// archive a download reach fetched.
func (o *opened) keepOpened(st *MigrationStatus) {
	if o.uploadChecked != "" && st.Upload != nil {
		st.Upload.SHA256 = o.uploadChecked
	}
	if o.fetched != nil {
		st.Fetched = o.fetched
	}
}
