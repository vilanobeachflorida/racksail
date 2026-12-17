package migration

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

// The migration copies every transfer method itself: rsync, dump and IMAP
// over the network, downloads over HTTPS, archive transfers out of the
// archive uploaded or fetched, out of those downloads fetched and out of
// those other archive transfers took out, mounted transfers from
// directories mounted here, and adopt transfers, whose data stays where it
// is. A source's own copier takes the transfers it says it copies. What
// neither can copy, such as an archive transfer of a source that has no
// archive, is known when the source is scanned, and the plan says so of
// each item, rather than each copy failing when it comes to it.

// UnsupportedTransfer is a transfer neither the migration nor its source
// can copy, which the plan warns of.
type UnsupportedTransfer struct {
	Item   string `json:"item" doc:"The key of the item whose data it is"`
	Data   string `json:"data" doc:"The name of the item's data"`
	Method string `json:"method" doc:"How the source copies it"`
	Reason string `json:"reason" doc:"Why it can't be copied here, in English"`
	// Why is the reason as a code the screens translate with Params.
	Why    string            `json:"why,omitempty" enum:"download_directory,no_download,no_archive,no_place,storage_off,mounted_by_hand,method" doc:"Why it can't be copied here, as a code the screens translate"`
	Params map[string]string `json:"params,omitempty" doc:"What the reason names"`
}

// Why a transfer can't be copied here.
const (
	whyDownloadDirectory = "download_directory"
	whyNoDownload        = "no_download"
	whyNoArchive         = "no_archive"
	whyNoPlace           = "no_place"
	whyStorageOff        = "storage_off"
	whyMountedByHand     = "mounted_by_hand"
	whyMethod            = "method"
)

// unsupportedError is why a transfer can't be copied, in English and as a
// code with what it names.
type unsupportedError struct {
	why    string
	params map[string]string
	text   string
}

func (e *unsupportedError) Error() string { return e.text }

// midSentence gives an item's title as it reads inside a sentence: one
// such as "The Unraid array" starts with a capital only on its own.
func midSentence(title string) string {
	if rest, ok := strings.CutPrefix(title, "The "); ok {
		return "the " + rest
	}
	return title
}

// cannot says why a transfer can't be copied; params are names and values
// of what the reason names, in turns.
func cannot(why, text string, params ...string) error {
	e := &unsupportedError{why: why, text: text}
	for i := 0; i+1 < len(params); i += 2 {
		if e.params == nil {
			e.params = map[string]string{}
		}
		e.params[params[i]] = params[i+1]
	}
	return e
}

// downloadDir holds the archives downloads fetch for archive transfers,
// and the archive a download reach fetched: a name no account's directory
// has, as safeName never starts one with a dot.
func downloadDir(o *opened) string { return remote.StagingDir(o.mig.ID) + "/.download" }

// nestedDir holds the archives archive transfers with an ID take out of
// others, until the copies that read them are done.
func nestedDir(o *opened) string { return remote.StagingDir(o.mig.ID) + "/.nested" }

// keptPath is where the archive a download or archive transfer with an ID
// keeps is staged.
func keptPath(o *opened, t hooks.ImportTransfer) string {
	if t.Method == hooks.TransferDownload {
		return downloadDir(o) + "/" + safeName(t.ID)
	}
	return nestedDir(o) + "/" + safeName(t.ID)
}

// textData reports whether data of a format is text, which compressed
// bytes never are, so a file of it kept compressed is decompressed as it is
// taken out of an archive.
func textData(f capabilities.ContentFormat) bool {
	return f == capabilities.FormatSQL || f == capabilities.FormatZone || f == capabilities.FormatPEM
}

// archiveSet is what archive transfers take data out of: the archive the
// source was reached by, under "", and those downloads and archive
// transfers with an ID keep, under their IDs, or why one couldn't be had.
type archiveSet struct {
	open map[string]*remote.Archive
	errs map[string]error
}

// has reports whether the archive of an ID was had, or failed.
func (a archiveSet) has(id string) bool {
	return a.open[id] != nil || a.errs[id] != nil || id == ""
}

func (a archiveSet) get(id string) (*remote.Archive, error) {
	if err := a.errs[id]; err != nil {
		return nil, fmt.Errorf("the archive %s couldn't be had: %w", id, err)
	}
	if ar := a.open[id]; ar != nil {
		return ar, nil
	}
	if id == "" {
		return nil, errors.New("the source is reached without an archive uploaded or fetched to take data out of")
	}
	return nil, fmt.Errorf("no download or archive transfer keeps the archive %s", id)
}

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
// source copies it itself, or the migration has what its method needs. An
// adopt transfer takes data over where it is, so its place has to be on a
// pool the storage module takes in to stay, never a directory a person
// mounted, which stays theirs.
func (o *opened) supported(t hooks.ImportTransfer, items map[string]capabilities.ArchiveItem, kept map[string]hooks.ImportTransfer) error {
	if c, ok := o.inner.(source.Copier); ok && c.Copies(t) {
		return nil
	}
	switch t.Method {
	case hooks.TransferRsync, hooks.TransferDump, hooks.TransferIMAP:
		return nil
	case hooks.TransferDownload:
		if t.KeepsArchive() {
			return nil
		}
		if it, ok := items[t.Item]; ok {
			if d, ok := it.DataNamed(t.Data); ok && directoryData(d.Format) {
				return cannot(whyDownloadDirectory, fmt.Sprintf("a download fetches a file, and %s's %s is a directory, which archive transfers take out of a download", midSentence(it.Title), t.Data),
					"item", it.Title, "data", t.Data)
			}
		}
		return nil
	case hooks.TransferArchive:
		return o.archiveOf(t.Archive, kept)
	case hooks.TransferMounted:
		place := placeOf(t)
		if _, ok := o.mounts()[place]; ok {
			return nil
		}
		if o.poolOf(place) == nil {
			return cannot(whyNoPlace, fmt.Sprintf("%s is no place of a pool the source has, nor a directory mounted here", place), "place", place)
		}
		if !o.m.hasStorage() {
			return cannot(whyStorageOff, "the storage module, which mounts the source's disks, is off")
		}
		return nil
	case hooks.TransferAdopt:
		place := placeOf(t)
		if o.poolOf(place) == nil {
			if _, ok := o.mounts()[place]; ok {
				return cannot(whyMountedByHand, fmt.Sprintf("%s is a directory mounted by hand, which stays as it is, so its data is copied rather than taken over where it is", place), "place", place)
			}
			return cannot(whyNoPlace, fmt.Sprintf("%s is no place of a pool the source has, nor a directory mounted here", place), "place", place)
		}
		if !o.m.hasStorage() {
			return cannot(whyStorageOff, "the storage module, which takes the source's disks in where they are, is off")
		}
		return nil
	}
	return cannot(whyMethod, fmt.Sprintf("%s isn't a method this server copies by: it copies by %s", t.Method, methodNames()), "methods", methodNames())
}

// archiveOf says why the archive of an ID can't be had, or nil when it
// can: the source's for "", when it was reached by one, a download's, one
// the source copies itself, or one an archive transfer takes out of
// another that can be had.
func (o *opened) archiveOf(id string, kept map[string]hooks.ImportTransfer) error {
	seen := map[string]bool{}
	for {
		if id == "" {
			if o.env.Archive == nil {
				return cannot(whyNoArchive, "the source is reached without an archive uploaded or fetched to take it out of")
			}
			return nil
		}
		t, ok := kept[id]
		if !ok || seen[id] {
			return cannot(whyNoDownload, fmt.Sprintf("no download or archive transfer keeps the archive %s", id), "download", id)
		}
		if c, own := o.inner.(source.Copier); t.Method == hooks.TransferDownload || own && c.Copies(t) {
			return nil
		}
		seen[id] = true
		id = t.Archive
	}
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
	if it, ok := o.poolItemOf(place); ok {
		return it.Pool
	}
	return nil
}

// kept reports whether the source's pool a place belongs to was taken in
// to stay, as adopt transfers need.
func (o *opened) kept(place string) bool {
	it, ok := o.poolItemOf(place)
	return ok && slices.ContainsFunc(o.mig.Status.Adopted, func(a AdoptedPool) bool { return a.Name == it.Pool.Name })
}

// poolItemOf is the item of the source's pool a place belongs to.
func (o *opened) poolItemOf(place string) (capabilities.ArchiveItem, bool) {
	inv := o.mig.Status.Inventory
	if inv == nil {
		return capabilities.ArchiveItem{}, false
	}
	for _, it := range inventoryItems(inv) {
		if it.Pool != nil && slices.Contains(it.Pool.Places(), place) {
			return it, true
		}
	}
	return capabilities.ArchiveItem{}, false
}

// ErrStorageOff says the source's disks can't be taken in.
var ErrStorageOff = i18n.Define("migration.storage_off", http.StatusConflict,
	"The source's disks are read where they are through the storage module, which is off. Turn it on and copy again.")

// adoptPools has the storage module take in the source's pools that the
// mounted and adopt transfers given read from, and every one of those
// given whose source takes them in whole (source.PoolTaker), read-only: as
// pools of this server's for adopt transfers, whose data stays where it
// is, and for the migration alone for mounted ones, whose data is copied.
// A pool to stay that is mounted for the migration alone, as for an
// earlier copy, is let go first and taken in again. It records where each
// of their places is mounted, and the pools kept, which stay read-only
// until the migration finishes. It answers why the places of each pool it
// couldn't take in can't be read.
func (m *Module) adoptPools(ctx context.Context, o *opened, items []capabilities.ArchiveItem, transfers []hooks.ImportTransfer) map[string]error {
	failed := map[string]error{}
	needs, order, remount := o.poolNeeds(items, transfers)
	if len(order) == 0 {
		return failed
	}
	fail := func(err error) map[string]error {
		for _, name := range order {
			for _, p := range needs[name].item.Pool.Places() {
				failed[p] = err
			}
		}
		return failed
	}
	alloc, err := capabilities.Storage.Get(m.services().Capabilities)
	if err != nil {
		return fail(ErrStorageOff.New())
	}
	if remount {
		if err := m.releasePools(ctx, o.mig); err != nil {
			return fail(err)
		}
		if err := m.dropMounts(ctx, o); err != nil {
			return fail(err)
		}
		needs, order, _ = o.poolNeeds(items, transfers)
	}
	for _, name := range order {
		n := needs[name]
		if err := m.adoptPool(ctx, o, alloc, n.item, n.keep); err != nil {
			for _, p := range n.item.Pool.Places() {
				failed[p] = err
			}
		}
	}
	return failed
}

// takesPools says whether the source's pools are taken in whole, and
// whether they stay (see source.PoolTaker).
func (o *opened) takesPools() (take, keep bool) {
	if t, ok := o.inner.(source.PoolTaker); ok {
		return t.TakesPools()
	}
	return false, false
}

// disksData is what a pool taken in is called among the migration's
// copies: its disks, which stay as this server's, as adopted data does, or
// are mounted to copy from.
const (
	disksData   = "disks"
	methodMount = "mount"
)

// poolStates are how taking in the pools among items went, for a source
// whose pools are taken in whole: one state each, as of a copy of its
// disks.
func (o *opened) poolStates(items []capabilities.ArchiveItem, unmounted map[string]error) []TransferState {
	take, keep := o.takesPools()
	if !take {
		return nil
	}
	var out []TransferState
	for _, it := range items {
		if it.Pool == nil {
			continue
		}
		st := TransferState{Item: it.Key, Data: disksData, Method: methodMount, SyncedAt: time.Now().UTC()}
		if keep {
			st.Method = string(hooks.TransferAdopt)
		}
		at, mounted := o.mig.Status.Mounts[it.Pool.Name]
		switch err := unmounted[it.Pool.Name]; {
		case err != nil:
			st.Error = err.Error()
		case !mounted:
			st.Error = "its disks weren't taken in"
		case keep:
			st.InPlace = at
		}
		out = append(out, st)
	}
	return out
}

// poolNeed is a pool of the source transfers read from that isn't taken in
// as they need yet.
type poolNeed struct {
	item capabilities.ArchiveItem
	keep bool
}

// poolNeeds are the pools the transfers read from, and those among the
// items when the source's are taken in whole, that aren't mounted here as
// they need, by name and in the order they come, and whether one that
// stays is mounted for the migration alone.
func (o *opened) poolNeeds(items []capabilities.ArchiveItem, transfers []hooks.ImportTransfer) (map[string]*poolNeed, []string, bool) {
	needs := map[string]*poolNeed{}
	var order []string
	remount := false
	mounts := o.mig.Status.Mounts
	need := func(it capabilities.ArchiveItem, place string, keep bool) {
		_, mounted := mounts[place]
		switch {
		case keep && o.kept(place):
			return
		case keep:
			// The storage module mounts every place of a pool it takes in.
			remount = remount || slices.ContainsFunc(it.Pool.Places(), func(p string) bool { _, ok := mounts[p]; return ok })
		case mounted:
			return
		}
		n := needs[it.Pool.Name]
		if n == nil {
			n = &poolNeed{item: it}
			needs[it.Pool.Name] = n
			order = append(order, it.Pool.Name)
		}
		n.keep = n.keep || keep
	}
	if take, keep := o.takesPools(); take {
		for _, it := range items {
			if it.Pool != nil {
				need(it, it.Pool.Name, keep)
			}
		}
	}
	for _, t := range transfers {
		if t.Method != hooks.TransferMounted && t.Method != hooks.TransferAdopt {
			continue
		}
		place := placeOf(t)
		if it, ok := o.poolItemOf(place); ok {
			need(it, place, t.Method == hooks.TransferAdopt)
		}
	}
	return needs, order, remount
}

// dropMounts forgets where the pools mounted for the migration alone were,
// once they were let go; the places of pools kept stay.
func (m *Module) dropMounts(ctx context.Context, o *opened) error {
	keep := map[string]bool{}
	for _, a := range o.mig.Status.Adopted {
		for _, it := range inventoryItems(o.mig.Status.Inventory) {
			if it.Pool != nil && it.Pool.Name == a.Name {
				for _, p := range it.Pool.Places() {
					keep[p] = true
				}
			}
		}
	}
	drop := func(mounts map[string]string) {
		for p := range mounts {
			if !keep[p] {
				delete(mounts, p)
			}
		}
	}
	drop(o.mig.Status.Mounts)
	return m.setStatus(ctx, o.mig.ID, func(st *MigrationStatus) { drop(st.Mounts) })
}

// adoptPool takes in one of the source's pools through the change
// pipeline and records where its places are mounted.
func (m *Module) adoptPool(ctx context.Context, o *opened, alloc capabilities.StorageAllocation, it capabilities.ArchiveItem, keep bool) error {
	svc := m.services()
	key, err := o.poolKey(ctx, it)
	if err != nil {
		return err
	}
	plan, err := alloc.Adopt(ctx, svc.Store, capabilities.AdoptRequest{
		Owner: capabilities.Owner{ID: o.mig.ID, Kind: KindMigration, Scope: o.mig.Scope}, Pool: *it.Pool, Keep: keep, Key: key,
	})
	if err != nil {
		return err
	}
	if len(plan.Changes) > 0 {
		cs, err := svc.Pipeline.Submit(ctx, changeset.Request{Actor: auth.System(ID), Title: "Take in the disks of " + midSentence(it.Title) + " for " + o.mig.Spec.Name, Changes: plan.Changes})
		if err != nil {
			return err
		}
		if cs.Job != "" {
			j, err := svc.Jobs.Wait(ctx, cs.Job)
			if err != nil {
				return err
			}
			if j.State != jobs.StateSucceeded {
				return fmt.Errorf("taking in the disks of %s didn't finish: %s", it.Title, j.State)
			}
		}
	}
	if o.mig.Status.Mounts == nil {
		o.mig.Status.Mounts = map[string]string{}
	}
	maps.Copy(o.mig.Status.Mounts, plan.Mounts)
	adopted := AdoptedPool{Name: it.Pool.Name, Pool: plan.Pool.ID}
	record := func(st *MigrationStatus) {
		if keep && plan.Pool.ID != "" && !slices.ContainsFunc(st.Adopted, func(a AdoptedPool) bool { return a.Pool == plan.Pool.ID }) {
			st.Adopted = append(st.Adopted, adopted)
		}
	}
	record(&o.mig.Status)
	return m.setStatus(ctx, o.mig.ID, func(st *MigrationStatus) {
		if st.Mounts == nil {
			st.Mounts = map[string]string{}
		}
		maps.Copy(st.Mounts, plan.Mounts)
		record(st)
	})
}

// poolKey is the key an encrypted pool's disks are opened with, as the
// source reads it among its secrets; none for a pool not encrypted.
func (o *opened) poolKey(ctx context.Context, it capabilities.ArchiveItem) ([]byte, error) {
	encrypted := it.Pool.Encrypted || slices.ContainsFunc(it.Pool.Disks, func(d capabilities.PoolDisk) bool { return d.Encrypted })
	if !encrypted {
		return nil, nil
	}
	r, ok := o.inner.(source.SecretReader)
	if !ok {
		return nil, fmt.Errorf("%s is encrypted, and the source doesn't read the key it opens it with", it.Title)
	}
	list, err := r.Secrets(ctx, []capabilities.ArchiveItem{it})
	if err != nil {
		return nil, err
	}
	for _, sec := range list {
		if sec.Item == it.Key && sec.Name == "key" {
			return []byte(sec.Value), nil
		}
	}
	return nil, fmt.Errorf("%s is encrypted, and the source has no key for it", it.Title)
}

// releasePools has the storage module unmount the source's disks it took
// in for the migration alone; the pools kept stay, the server's own.
func (m *Module) releasePools(ctx context.Context, mig *store.Object[MigrationSpec, MigrationStatus]) error {
	if len(mig.Status.Mounts) == 0 {
		return nil
	}
	svc := m.services()
	alloc, err := capabilities.Storage.Get(svc.Capabilities)
	if err != nil {
		return nil
	}
	changes, err := alloc.Release(ctx, svc.Store, mig.ID, false)
	if err != nil || len(changes) == 0 {
		return err
	}
	cs, err := svc.Pipeline.Submit(ctx, changeset.Request{Actor: auth.System(ID), Title: "Let go of the disks " + mig.Spec.Name + " read", Changes: changes})
	if err != nil {
		return err
	}
	if cs.Job != "" {
		j, err := svc.Jobs.Wait(ctx, cs.Job)
		if err != nil {
			return err
		}
		if j.State != jobs.StateSucceeded {
			return fmt.Errorf("letting go of the source's disks didn't finish: %s", j.State)
		}
	}
	return nil
}

// ErrPoolMigrating refuses to make a pool writable that a migration still
// reads where it is.
var ErrPoolMigrating = i18n.Define("migration.pool_migrating", http.StatusConflict,
	"{pool} stays as it came until {migration} finishes, since what it imported is read from it where it is. Finish the migration first.")

// checkWritable refuses to make a pool writable while an unfinished
// migration took it in.
func (m *Module) checkWritable(ctx context.Context, c *hooks.Context) error {
	svc := m.services()
	if c.Change == nil || svc == nil {
		return nil
	}
	var refusal error
	err := eachMigration(ctx, svc.Store, func(mig *store.Object[MigrationSpec, MigrationStatus]) {
		if refusal != nil || mig.Deleted() || mig.Status.Stage == StageFinished {
			return
		}
		for _, a := range mig.Status.Adopted {
			if a.Pool == c.Change.ID {
				refusal = ErrPoolMigrating.New("pool", a.Name, "migration", mig.Spec.Name)
				return
			}
		}
	})
	if err != nil {
		return err
	}
	return refusal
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
// and lists what can't, for the plan, and the software the copies need.
func (o *opened) unsupportedOf(ctx context.Context, inv *hooks.ImportInventory) ([]UnsupportedTransfer, []string, error) {
	data := withData(inventoryItems(inv))
	if len(data) == 0 {
		return nil, nil, nil
	}
	transfers, err := o.importer.Transfers(ctx, data)
	if err != nil {
		return nil, nil, err
	}
	return o.unsupported(transfers, data), transferSoftware(transfers), nil
}

// transferSoftware is what copying transfers takes on this server, by the
// packages the module's manifest names: rsync, with sshpass for a source
// signed in to with a password; mbsync and openssl for mail from an IMAP
// server; and curl for downloads, with openssl to read a pinned
// certificate's key. Any source's importer may answer with any method, so
// this goes by what it answered rather than by how it is reached.
func transferSoftware(transfers []hooks.ImportTransfer) []string {
	var out []string
	for _, t := range transfers {
		if t.SSH != nil && t.SSH.Password != "" && t.SSH.Key == "" {
			out = append(out, "sshpass")
		}
		switch t.Method {
		case hooks.TransferRsync:
			out = append(out, "rsync")
		case hooks.TransferIMAP:
			out = append(out, "isync", "openssl")
		case hooks.TransferDownload:
			out = append(out, "curl")
			if t.HTTP != nil && t.HTTP.CertSHA256 != "" {
				out = append(out, "openssl")
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// unsupported lists the transfers that can't be copied, of the items
// given.
func (o *opened) unsupported(transfers []hooks.ImportTransfer, data []capabilities.ArchiveItem) []UnsupportedTransfer {
	items := map[string]capabilities.ArchiveItem{}
	for _, it := range data {
		items[it.Key] = it
	}
	kept := map[string]hooks.ImportTransfer{}
	for _, t := range transfers {
		if t.KeepsArchive() {
			kept[t.ID] = t
		}
	}
	// An archive kept that can't be had shows in what is taken out of it.
	var out []UnsupportedTransfer
	for _, t := range transfers {
		if t.KeepsArchive() {
			continue
		}
		if err := o.supported(t, items, kept); err != nil {
			u := UnsupportedTransfer{Item: t.Item, Data: t.Data, Method: string(t.Method), Reason: err.Error()}
			var why *unsupportedError
			if errors.As(err, &why) {
				u.Why, u.Params = why.why, why.params
			}
			out = append(out, u)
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

// copyArchives takes the data of the archive transfers the source doesn't
// copy itself out of their archives, archive by archive and those of one
// archive in one pass over it, an archive kept out of another before what
// is taken out of it. It fills their states, keeps the archives taken out
// in set, and reports which transfers it took.
func (m *Module) copyArchives(ctx context.Context, o *opened, transfers []hooks.ImportTransfer, dests []copyDest, states []TransferState, set archiveSet, ownCopy func(hooks.ImportTransfer) bool, rep jobs.Reporter) map[int]bool {
	done := map[int]bool{}
	var pending []int
	for i, t := range transfers {
		if t.Method == hooks.TransferArchive && !ownCopy(t) {
			pending = append(pending, i)
		}
	}
	fail := func(i int, err error) {
		if t := transfers[i]; t.KeepsArchive() {
			set.errs[t.ID] = err
		} else {
			states[i].Error = err.Error()
		}
		done[i] = true
	}
	for len(pending) > 0 && jobs.Stopped(ctx) == nil {
		// The next archive is the first one named whose own is there, or
		// failed.
		k := slices.IndexFunc(pending, func(i int) bool { return set.has(transfers[i].Archive) })
		if k < 0 {
			for _, i := range pending {
				fail(i, fmt.Errorf("the archive %s isn't kept by any transfer", transfers[i].Archive))
			}
			break
		}
		from := transfers[pending[k]].Archive
		var idx, rest []int
		for _, i := range pending {
			if transfers[i].Archive == from {
				idx = append(idx, i)
			} else {
				rest = append(rest, i)
			}
		}
		pending = rest
		archive, err := set.get(from)
		if err != nil {
			for _, i := range idx {
				fail(i, err)
			}
			continue
		}
		name := from
		if name == "" {
			name = "the source's archive"
		}
		rep.Progress(0, int64(len(transfers)), "Taking data out of "+name)
		m.copyArchive(ctx, o, archive, idx, transfers, dests, states, set)
		for _, i := range idx {
			done[i] = true
		}
	}
	return done
}

// copyArchive takes the data of the archive transfers at idx, all of one
// archive, out of it in one pass, filling their states and keeping the
// archives those with an ID take out in set.
func (m *Module) copyArchive(ctx context.Context, o *opened, archive *remote.Archive, idx []int, transfers []hooks.ImportTransfer, dests []copyDest, states []TransferState, set archiveSet) {
	members := make([]remote.ExtractMember, len(idx))
	for k, i := range idx {
		t := transfers[i]
		members[k] = remote.ExtractMember{Path: t.Path, Dest: dests[i].path, Directory: dests[i].dir, Exclude: t.Exclude, Decompress: dests[i].decompress}
	}
	stats, err := archive.Extract(ctx, members, o.room(ctx))
	for k, i := range idx {
		t := transfers[i]
		if err == nil && !stats[k].Found {
			err := fmt.Errorf("the archive has no %s", t.Path)
			if t.KeepsArchive() {
				set.errs[t.ID] = err
			} else {
				states[i].Error = err.Error()
			}
			continue
		}
		switch {
		case t.KeepsArchive() && err != nil:
			set.errs[t.ID] = err
		case t.KeepsArchive():
			ar, oerr := remote.OpenArchive(ctx, m.services().Agent, o.mig.ID, dests[i].path)
			if oerr != nil {
				set.errs[t.ID] = oerr
			} else {
				set.open[t.ID] = ar
			}
		case err != nil:
			states[i].Error = err.Error()
		default:
			states[i].SizeBytes, states[i].Files, states[i].Copied = stats[k].Bytes, stats[k].Files, stats[k].Files
		}
	}
}

// dropNested removes the archives archive transfers took out of others
// once the copies that read them are done: they take room only while
// they are read, and copying again takes them out anew.
func (m *Module) dropNested(ctx context.Context, o *opened, transfers []hooks.ImportTransfer) {
	if !slices.ContainsFunc(transfers, func(t hooks.ImportTransfer) bool { return t.KeepsArchive() && t.Method == hooks.TransferArchive }) {
		return
	}
	if _, err := agent.RemovePath.Call(context.WithoutCancel(ctx), m.services().Agent, agent.RemovePathInput{Path: nestedDir(o), Recursive: true}, agent.CallOptions{Owner: o.mig.ID}); err != nil {
		m.log().Warn("removing the archives taken out of others", "migration", o.mig.ID, "err", err)
	}
}

// copyDest is where a transfer's data goes in the staging directory, and
// whether a file compressed in an archive is decompressed as it is taken
// out.
type copyDest struct {
	path       string
	dir        bool
	decompress bool
}

// room is the most a copy may add to the staging directory's disk.
func (o *opened) room(ctx context.Context) int64 {
	return o.m.stagingRoom(ctx).forCopies()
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

// keepMountedOwners gives what a mounted transfer's copy wrote the owners
// its files have where its place is mounted.
func (m *Module) keepMountedOwners(ctx context.Context, o *opened, t hooks.ImportTransfer, dest copyDest) (remote.OwnersStats, error) {
	root, rel, err := placePath(t, o.mounts())
	if err != nil {
		return remote.OwnersStats{}, err
	}
	return remote.KeepMountedOwners(ctx, m.services().Agent, o.mig.ID, root, rel, dest.path)
}

// keptOwners records what giving a copy the owners its files have on the
// source did, and warns of those refused.
func keptOwners(st *TransferState, owners remote.OwnersStats, rep jobs.Reporter) {
	st.OwnersKept, st.OwnersRefused, st.RefusedOwners = owners.Set, owners.Refused, owners.RefusedOwners
	if owners.Refused > 0 {
		rep.Log(slog.LevelWarn, "files whose owners this server keeps for itself stay the migration user's", "item", st.Item, "data", st.Data,
			"files", owners.Refused, "owners", owners.RefusedOwners)
	}
}

// checkAdopted checks an adopt transfer's data is where it says, in a
// place taken in where it is, and answers where, which the import reads
// in place.
func (m *Module) checkAdopted(ctx context.Context, o *opened, t hooks.ImportTransfer) (string, error) {
	if !o.kept(placeOf(t)) {
		return "", fmt.Errorf("%s isn't on a pool taken in to stay, so its data isn't taken over where it is", t.Path)
	}
	root, rel, err := placePath(t, o.mig.Status.Mounts)
	if err != nil {
		return "", err
	}
	mnt, err := remote.OpenMounted(ctx, m.services().Agent, o.mig.ID, root)
	if err != nil {
		return "", err
	}
	if rel == "" {
		return root, nil
	}
	parent, name := path.Split(rel)
	entries, _, err := mnt.List(ctx, strings.TrimSuffix(parent, "/"), 0)
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		if path.Base(e.Name) != name {
			continue
		}
		// The import reads what is there in place, so a link the old
		// server's owner left could lead it anywhere on this server, and a
		// device or a pipe isn't data. Nothing swaps one in later: the pool
		// stays read-only until a person makes it writable, and the
		// containers' agent checks every level of a bind mount for links
		// each time it makes the container.
		if e.Type != remote.EntryDir && e.Type != remote.EntryFile {
			what := "a device, a pipe or a socket"
			if e.Type == remote.EntryLink {
				what = "a link"
			}
			return "", fmt.Errorf("%s is %s on the source's disks, not a directory or a file, so it isn't taken over where it is", t.Path, what)
		}
		return path.Join(root, rel), nil
	}
	return "", fmt.Errorf("%s isn't on the source's disks", t.Path)
}

// keepOpened keeps in the status what opening the source found of the
// archive it reads: the upload as the agent had it, with the SHA-256 it was
// checked to make, unless a piece arrived since, and the archive a download
// reach fetched.
func (o *opened) keepOpened(st *MigrationStatus) {
	if u := o.upload; u != nil {
		cur := st.Upload
		if cur == nil || cur.Archive != u.state.Archive || !cur.UpdatedAt.After(u.checked) {
			st.Upload = u.state
		}
	}
	if o.fetched != nil {
		st.Fetched = o.fetched
	}
}

// placeOf is the place a mounted or adopt transfer's path starts with.
func placeOf(t hooks.ImportTransfer) string {
	place, _, _ := strings.Cut(t.Path, "/")
	return place
}
