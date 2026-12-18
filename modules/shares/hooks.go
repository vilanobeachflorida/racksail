package shares

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// owner is how the module's hooks are named.
const owner = "module:shares"

// configServices are the configuration points other modules and add-ons
// patch Samba's settings at: the global settings, and each share's. A
// patch may only set what sambaGlobalPatches and sambaSharePatches list,
// to values no looser than Racksail's own, and the agent holds smb.conf
// to the same.
func configServices() []hooks.ConfigService {
	return []hooks.ConfigService{
		{
			Point:       "system.samba.global",
			Description: "Patches to Samba's global settings: the protocol floor, encryption, signing, logging and the networks let in.",
			Check: func(ctx context.Context, doc map[string]any) error {
				_, err := checkSambaPatch(sambaGlobalPatches, doc)
				return err
			},
		},
		{
			Point:       "system.samba.share",
			Description: "Patches to one share's Samba settings, such as the networks let in, files hidden or refused, and its connections.",
			Check: func(ctx context.Context, doc map[string]any) error {
				_, err := checkSambaPatch(sambaSharePatches, doc)
				return err
			},
			Invariants: []hooks.Invariant{hooks.KeepValue("share", "the share the settings are for")},
		},
	}
}

// Hooks implements modules.HookProvider.
func (m *Module) Hooks(svc *modules.Services) []hooks.Registration {
	m.use(svc)
	if svc != nil && svc.Hooks != nil && svc.Hooks.Registry != nil {
		for _, c := range configServices() {
			if _, ok := svc.Hooks.Registry.ConfigService(c.Point); !ok {
				if err := svc.Hooks.Registry.DeclareConfig(c); err != nil && svc.Log != nil {
					svc.Log.Error("declaring a configuration point", "point", c.Point, "error", err)
				}
			}
		}
	}
	modify := func(kind, op string, fn func(ctx context.Context, c *hooks.Context) error) hooks.Registration {
		return hooks.Registration{
			Point: hooks.KindPoint(kind, op, changeset.StagePlan), Kind: hooks.Modify, Owner: owner,
			Failure: hooks.Block, Deadline: 5 * time.Second, OnModify: fn,
		}
	}
	validate := func(op string) hooks.Registration {
		return hooks.Registration{
			Point: hooks.KindPoint(Share.Name(), op, changeset.StageValidate), Kind: hooks.Validate, Owner: owner,
			Failure: hooks.Block, Deadline: 5 * time.Second, OnValidate: m.checkPool,
		}
	}
	observe := func(kind, op string, fn func(ctx context.Context, c *hooks.Context)) hooks.Registration {
		return hooks.Registration{
			Point: hooks.KindPoint(kind, op, changeset.StageApplied), Kind: hooks.Observe, Owner: owner, OnObserve: fn,
		}
	}
	return []hooks.Registration{
		validate("create"),
		validate("update"),
		modify(Share.Name(), "create", m.shareChanged),
		modify(Share.Name(), "update", m.shareChanged),
		modify(Share.Name(), "delete", m.shareChanged),
		modify(User.Name(), "delete", m.dropUser),
		modify(Group.Name(), "delete", m.dropGroup),
		modify(modules.Kind.Name(), "update", m.settingsChanged),
		observe(Share.Name(), "create", m.reconcileAgain),
		observe(Share.Name(), "update", m.reconcileAgain),
		observe(modules.Kind.Name(), "update", m.settingsApplied),
	}
}

// changeSpec decodes the spec a change leaves.
func changeSpec[S any](c changeset.ResourceChange) (S, error) {
	var s S
	if len(c.After) == 0 {
		return s, nil
	}
	err := json.Unmarshal(c.After, &s)
	return s, err
}

// checkPool refuses a share its pool can't keep: one there is no pool
// for, in a pool that is read-only, with a quota a pool can't keep or
// snapshots it can't take. A share made of a folder where it is can be
// made in a read-only pool, as a migration takes one in place, but stays
// read-only for as long as the pool is.
func (m *Module) checkPool(ctx context.Context, c *hooks.Context) error {
	svc := m.services()
	if svc == nil || svc.Capabilities == nil || c.Change == nil || c.Change.Op == changeset.OpDelete {
		return nil
	}
	spec, err := changeSpec[ShareSpec](*c.Change)
	if err != nil {
		return err
	}
	storage, err := capabilities.Storage.Get(svc.Capabilities)
	if err != nil {
		return err
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		rd = svc.Store
	}
	// A share that has its volume is held to the pool the volume is in,
	// which is the one that was the default when it was made if it names
	// none; a new one to the pool its volume will be made in.
	vol, has, err := shareVolume(ctx, rd, storage, c.Change.ID)
	if err != nil {
		return err
	}
	at := spec.Pool
	if has {
		at = vol.Pool
	}
	pool, err := poolOf(ctx, rd, storage, at)
	if err != nil {
		return err
	}
	create := c.Change.Op == changeset.OpCreate
	switch {
	case create && spec.Existing != "" && !has:
		if err := checkFolder(ctx, rd, storage, pool, spec.Existing, c.Change.ID); err != nil {
			return err
		}
	case create && pool.ReadOnly && !has:
		// Only a new volume needs the pool writable: a share made from a
		// directory already on it, as a migration takes one in place,
		// comes with its volume.
		return ErrPoolReadOnly.New("pool", pool.Name)
	}
	if pool.ReadOnly && !spec.ReadOnly {
		// Making it writable is what is refused: a share that is writable
		// already takes other changes all the same.
		before, err := changeSpec[ShareSpec](changeset.ResourceChange{After: c.Change.Before})
		if err != nil {
			return err
		}
		if create || before.ReadOnly {
			return i18n.Invalid(ErrStaysReadOnly.New("share", spec.Name, "pool", pool.Name).At("spec.readOnly"))
		}
	}
	if spec.QuotaBytes > 0 && !pool.Quotas {
		return ErrNoQuotas.New("pool", pool.Name)
	}
	if !spec.Snapshots.Enabled {
		return nil
	}
	if spec.Existing != "" {
		return ErrSnapshotsInPlace.New("share", spec.Name)
	}
	if !has {
		return snapshotsPossible(spec.Name, pool, nil)
	}
	return snapshotsPossible(spec.Name, pool, &vol)
}

// checkFolder says why a folder can't become a new share's data where it
// is: it has to be a folder of the share's pool, and the storage module,
// which knows the folders of a pool that are its own and the volumes
// there, may refuse it too.
func checkFolder(ctx context.Context, rd store.Reader, storage capabilities.StorageAllocation, pool capabilities.StoragePool, dir string, share store.ID) error {
	if !strings.HasPrefix(dir, pool.Mount+"/") {
		return i18n.Invalid(i18n.Field("spec.existing", i18n.ErrBadValue, "reason",
			fmt.Sprintf("%s isn't a folder of the pool %s, which is mounted at %s", dir, pool.Name, pool.Mount)))
	}
	check, ok := storage.(capabilities.ExistingChecker)
	if !ok {
		return nil
	}
	err := check.CheckExisting(ctx, rd, pool.ID, dir, share)
	var e *i18n.Error
	if errors.As(err, &e) && e.Status < http.StatusInternalServerError {
		return i18n.Invalid(e.At("spec.existing"))
	}
	return err
}

// poolOf finds the pool a share names, or the default one.
func poolOf(ctx context.Context, rd store.Reader, storage capabilities.StorageAllocation, id store.ID) (capabilities.StoragePool, error) {
	pools, err := storage.Pools(ctx, rd)
	if err != nil {
		return capabilities.StoragePool{}, err
	}
	i := slices.IndexFunc(pools, func(p capabilities.StoragePool) bool { return p.ID == id || id == "" && p.Default })
	if i < 0 {
		if id != "" {
			return capabilities.StoragePool{}, store.ErrNotFound.New("what", string(id))
		}
		return capabilities.StoragePool{}, ErrNoPool.New()
	}
	return pools[i], nil
}

// snapshotsPossible says why a share can't take snapshots, nil when it
// can: its pool keeps snapshots, of Btrfs subvolumes or ZFS datasets, and
// is writable, and its volume, once there is one, is a subvolume or a
// dataset rather than a folder taken in place from another server.
func snapshotsPossible(share string, pool capabilities.StoragePool, vol *capabilities.StorageVolume) error {
	switch {
	case !pool.Snapshots:
		return ErrNoSnapshots.New("share", share)
	case pool.ReadOnly:
		return ErrSnapshotsReadOnly.New("share", share, "pool", pool.Name)
	case vol != nil && vol.Snapshots == "":
		return ErrSnapshotsInPlace.New("share", share)
	}
	return nil
}

// snapshotting finds a share's pool and volume and says how its snapshots
// are taken, refusing a share that can't take them.
func snapshotting(ctx context.Context, rd store.Reader, storage capabilities.StorageAllocation, obj *store.Object[ShareSpec, ShareStatus]) (capabilities.StorageVolume, error) {
	if storage == nil {
		return capabilities.StorageVolume{}, ErrNoSnapshots.New("share", obj.Spec.Name)
	}
	vol, has, err := shareVolume(ctx, rd, storage, obj.ID)
	if err != nil {
		return capabilities.StorageVolume{}, err
	}
	if !has {
		return capabilities.StorageVolume{}, ErrNoVolume.New("share", obj.Spec.Name)
	}
	pool, err := poolOf(ctx, rd, storage, vol.Pool)
	if err != nil {
		return capabilities.StorageVolume{}, err
	}
	return vol, snapshotsPossible(obj.Spec.Name, pool, &vol)
}

// shareChanged adds what a share needs of other modules to its change: its
// volume from the storage module, released with the share, and the
// firewall's openings and the edge's WebDAV publication for the shares as
// the change set leaves them.
func (m *Module) shareChanged(ctx context.Context, c *hooks.Context) error {
	svc := m.services()
	if svc == nil || svc.Capabilities == nil {
		return nil
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		rd = svc.Store
	}
	storage, err := capabilities.Storage.Get(svc.Capabilities)
	if err != nil {
		return err
	}
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		var changes []changeset.Change
		switch ch.Op {
		case changeset.OpCreate, changeset.OpUpdate:
			spec, err := changeSpec[ShareSpec](ch)
			if err != nil {
				return err
			}
			if ch.Op == changeset.OpUpdate {
				before, err := changeSpec[ShareSpec](changeset.ResourceChange{After: ch.Before})
				if err != nil {
					return err
				}
				if before.QuotaBytes == spec.QuotaBytes {
					continue
				}
			} else if has, err := hasVolume(ctx, rd, storage, ch.ID); err != nil {
				return err
			} else if has {
				// A share a migration takes in place comes with its volume.
				continue
			}
			plan, err := storage.Allocate(ctx, rd, volumeRequest(capabilities.Owner{ID: ch.ID, Kind: ch.Kind, Scope: ch.Scope}, spec))
			if err != nil {
				return err
			}
			changes = plan.Changes
		case changeset.OpDelete:
			if changes, err = storage.Release(ctx, rd, ch.ID, false); err != nil {
				return err
			}
		}
		if err := capabilities.Contribute(c.ChangeSet, changes); err != nil {
			return err
		}
	}
	return m.contributeAccess(ctx, rd, c.ChangeSet, true)
}

// plannedShares are the shares as a change set leaves them: those rd has,
// with the change set's own changes of shares on top, whatever rd already
// shows of them.
func plannedShares(ctx context.Context, rd store.Reader, cs *changeset.ChangeSet) ([]ShareSpec, error) {
	byID := map[store.ID]ShareSpec{}
	var order []store.ID
	if err := each(ctx, rd, Share, func(o *store.Object[ShareSpec, ShareStatus]) error {
		byID[o.ID] = o.Spec
		order = append(order, o.ID)
		return nil
	}); err != nil {
		return nil, err
	}
	for _, ch := range cs.Changes {
		if ch.Kind != Share.Name() {
			continue
		}
		switch ch.Op {
		case changeset.OpDelete:
			delete(byID, ch.ID)
		case changeset.OpCreate, changeset.OpUpdate:
			spec, err := changeSpec[ShareSpec](ch)
			if err != nil {
				return nil, err
			}
			if _, ok := byID[ch.ID]; !ok {
				order = append(order, ch.ID)
			}
			byID[ch.ID] = spec
		}
	}
	var out []ShareSpec
	for _, id := range order {
		if s, ok := byID[id]; ok {
			out = append(out, s)
		}
	}
	return out, nil
}

// contributeAccess makes the firewall's openings and the edge's WebDAV
// publication those the shares need, as the change set leaves them: SMB's
// and NFS's ports, and those the server is announced over while a share
// is reached over SMB, from the networks the settings let in, and WebDAV
// at its host name while any share is reached over it. Without the
// network module's firewall or the edge, the shares go ahead without them.
func (m *Module) contributeAccess(ctx context.Context, rd store.Reader, cs *changeset.ChangeSet, on bool) error {
	svc := m.services()
	if svc == nil || svc.Modules == nil {
		return nil
	}
	modID, ok := svc.Modules.Resource(moduleID)
	if !ok {
		return nil
	}
	modOwner := capabilities.Owner{ID: modID, Kind: modules.Kind.Name(), Scope: store.ServerScope()}
	set, err := moduleSettings(ctx, rd)
	if err != nil {
		return err
	}
	for _, ch := range cs.Changes {
		if ch.Kind == modules.Kind.Name() && ch.ID == modID && ch.Op == changeset.OpUpdate {
			spec, err := changeSpec[modules.ModuleSpec](ch)
			if err != nil {
				return err
			}
			if set, err = settingsFrom(spec.Settings); err != nil {
				return err
			}
			on = on && spec.Enabled
		}
	}
	var specs []ShareSpec
	if on {
		if specs, err = plannedShares(ctx, rd, cs); err != nil {
			return err
		}
	}
	uses := func(p func(Protocols) bool) bool {
		return slices.ContainsFunc(specs, func(s ShareSpec) bool { return p(s.Protocols) })
	}
	if firewall, err := capabilities.Firewall.Get(svc.Capabilities); err == nil {
		from := set.allowed()
		var openings []capabilities.FirewallOpening
		if uses(smb) {
			openings = append(openings, capabilities.FirewallOpening{Name: "smb", Protocol: "tcp", Port: 445, From: from, Description: "SMB file sharing"})
			if set.announceMacs() {
				openings = append(openings, capabilities.FirewallOpening{Name: "mdns", Protocol: "udp", Port: mdnsPort, From: from,
					Description: "Bonjour, which Macs find the server and its shares with"})
			}
			if set.announceWindows() {
				openings = append(openings,
					capabilities.FirewallOpening{Name: "wsd", Protocol: "udp", Port: wsdPort, From: from,
						Description: "WS-Discovery, which Windows finds the server with"},
					capabilities.FirewallOpening{Name: "wsd-http", Protocol: "tcp", Port: wsdHTTPPort, From: from,
						Description: "WS-Discovery's description of the server, for Windows"},
				)
			}
		}
		if uses(nfs) {
			openings = append(openings, capabilities.FirewallOpening{Name: "nfs", Protocol: "tcp", Port: 2049, From: from, Description: "NFS file sharing"})
		}
		changes, err := firewall.Open(ctx, rd, capabilities.OpeningsRequest{Owner: modOwner, Openings: openings})
		if err != nil {
			return err
		}
		if err := capabilities.Contribute(cs, changes); err != nil {
			return err
		}
	} else if !unavailable(err) {
		return err
	}
	edge, err := capabilities.Edge.Get(svc.Capabilities)
	if err != nil {
		if unavailable(err) {
			return nil
		}
		return err
	}
	var changes []changeset.Change
	if uses(webdav) {
		plan, err := edge.Publish(ctx, rd, capabilities.PublishRequest{Owner: modOwner, Publications: []capabilities.EdgePublication{{
			Name: webdavPublication, Host: set.WebDAVHost, Access: capabilities.EdgePublic,
			Upstream: capabilities.EdgeUpstream{Network: "unix", Address: webdavSocket},
			// The WebDAV server sees every client come from the edge, so the
			// edge tells the network module whose sign-ins fail.
			SignIns: capabilities.EdgeWebDAVSignIns,
		}}})
		if err != nil {
			return err
		}
		changes = plan.Changes
	} else if changes, err = edge.Unpublish(ctx, rd, modID); err != nil {
		return err
	}
	return capabilities.Contribute(cs, changes)
}

// unavailable reports whether a capability's provider is off or missing,
// which the shares go ahead without.
func unavailable(err error) bool {
	return capabilities.ErrUnavailable.Is(err) || capabilities.ErrNotProvided.Is(err)
}

// settingsFrom reads the module's settings out of its core.module spec.
func settingsFrom(raw map[string]any) (settings, error) {
	var s settings
	data, err := json.Marshal(raw)
	if err != nil {
		return s, err
	}
	err = json.Unmarshal(data, &s)
	return s, err
}

// settingsChanged follows changes of the module's own settings, and its
// turning on and off, with the firewall's openings and the WebDAV
// publication.
func (m *Module) settingsChanged(ctx context.Context, c *hooks.Context) error {
	svc := m.services()
	if svc == nil || svc.Modules == nil {
		return nil
	}
	modID, ok := svc.Modules.Resource(moduleID)
	if !ok || !slices.ContainsFunc(c.Changes, func(i int) bool { return c.ChangeSet.Changes[i].ID == modID }) {
		return nil
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		rd = svc.Store
	}
	return m.contributeAccess(ctx, rd, c.ChangeSet, true)
}

// dropUser takes a share user who is deleted out of every share's access,
// in the same change, so no share names someone who is gone.
func (m *Module) dropUser(ctx context.Context, c *hooks.Context) error {
	gone := m.deletedIDs(c)
	return m.dropMembers(ctx, c, func(g Grant) bool { return slices.Contains(gone, g.User) }, nil)
}

// dropGroup takes a share group that is deleted out of every share's
// access and every share user's groups.
func (m *Module) dropGroup(ctx context.Context, c *hooks.Context) error {
	gone := m.deletedIDs(c)
	return m.dropMembers(ctx, c, func(g Grant) bool { return g.Group != "" && slices.Contains(gone, g.Group) }, gone)
}

func (m *Module) deletedIDs(c *hooks.Context) []store.ID {
	var out []store.ID
	for _, i := range c.Changes {
		if ch := c.ChangeSet.Changes[i]; ch.Op == changeset.OpDelete {
			out = append(out, ch.ID)
		}
	}
	return out
}

// dropMembers updates the shares whose access names what drop picks, and
// the share users in the groups that are gone.
func (m *Module) dropMembers(ctx context.Context, c *hooks.Context, drop func(Grant) bool, groups []store.ID) error {
	svc := m.services()
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		if svc == nil {
			return nil
		}
		rd = svc.Store
	}
	var changes []changeset.Change
	err := each(ctx, rd, Share, func(o *store.Object[ShareSpec, ShareStatus]) error {
		if !slices.ContainsFunc(o.Spec.Access, drop) {
			return nil
		}
		spec := o.Spec
		spec.Access = slices.DeleteFunc(slices.Clone(spec.Access), drop)
		raw, err := json.Marshal(spec)
		if err != nil {
			return err
		}
		changes = append(changes, changeset.Change{Op: changeset.OpUpdate, Kind: Share.Name(), ID: o.ID, Scope: o.Scope, Spec: raw})
		return nil
	})
	if err != nil {
		return err
	}
	if len(groups) > 0 {
		err = each(ctx, rd, User, func(o *store.Object[UserSpec, UserStatus]) error {
			if !slices.ContainsFunc(o.Spec.Groups, func(g store.ID) bool { return slices.Contains(groups, g) }) {
				return nil
			}
			spec := o.Spec
			spec.Groups = slices.DeleteFunc(slices.Clone(spec.Groups), func(g store.ID) bool { return slices.Contains(groups, g) })
			raw, err := json.Marshal(spec)
			if err != nil {
				return err
			}
			changes = append(changes, changeset.Change{Op: changeset.OpUpdate, Kind: User.Name(), ID: o.ID, Scope: o.Scope, Spec: raw})
			return nil
		})
		if err != nil {
			return err
		}
	}
	// What the change set deletes anyway isn't updated too.
	changes = slices.DeleteFunc(changes, func(ch changeset.Change) bool {
		return slices.ContainsFunc(c.ChangeSet.Changes, func(rc changeset.ResourceChange) bool {
			return rc.ID == ch.ID && rc.Op == changeset.OpDelete
		})
	})
	return capabilities.Contribute(c.ChangeSet, changes)
}

// reconcileAgain reconciles the shares a change set made or changed once
// all of it is applied: the storage module makes a share's volume after
// the share is planned, and the share is served once the volume is there.
func (m *Module) reconcileAgain(ctx context.Context, c *hooks.Context) {
	svc := m.services()
	if svc == nil || svc.Modules == nil {
		return
	}
	for _, i := range c.Changes {
		svc.Modules.Enqueue(c.ChangeSet.Changes[i].ID, "its change set was applied")
	}
}

// settingsApplied reconciles the shares once the module's settings
// changed, so smb.conf and the shares' addresses follow them.
func (m *Module) settingsApplied(ctx context.Context, c *hooks.Context) {
	svc := m.services()
	if svc == nil || svc.Modules == nil || svc.Store == nil {
		return
	}
	modID, ok := svc.Modules.Resource(moduleID)
	if !ok || !slices.ContainsFunc(c.Changes, func(i int) bool { return c.ChangeSet.Changes[i].ID == modID }) {
		return
	}
	_ = each(ctx, svc.Store, Share, func(o *store.Object[ShareSpec, ShareStatus]) error {
		svc.Modules.Enqueue(o.ID, "the shares module's settings changed")
		return nil
	})
}

// errNoServices is what work outside the change pipeline answers before
// the module has the panel's services.
var errNoServices = errors.New("the shares module isn't started")
