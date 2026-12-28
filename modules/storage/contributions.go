package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// auditEnroll records that someone asked to enroll the ZFS module's key.
func auditEnroll(actor *auth.Actor) events.AuditRecord {
	r := events.AuditRecord{
		Time: time.Now().UTC(), Action: "storage.pool.create", Kind: Pool.Name(), Scope: store.ServerScope(),
		Outcome: events.OutcomeSuccess, Summary: "Asked the firmware to enroll the key the ZFS module is signed with",
	}
	if actor != nil {
		r.Actor = *actor
	}
	return r
}

// Hooks implements modules.HookProvider: a pool isn't removed while it
// still has volumes or is another pool's cache, and a volume isn't while
// what it was made for still uses it, unless those go in the same change;
// and the configuration the module generates can be patched.
func (m *Module) Hooks(svc *modules.Services) []hooks.Registration {
	m.bind(svc)
	if svc != nil && svc.Hooks != nil && svc.Hooks.Registry != nil {
		declareConfigPoints(svc.Hooks.Registry)
	}
	return []hooks.Registration{{
		Point: hooks.KindPoint(Pool.Name(), "delete", changeset.StagePlan), Kind: hooks.Modify, Owner: "module:storage",
		Failure: hooks.Block, Deadline: 5 * time.Second,
		OnModify: func(ctx context.Context, c *hooks.Context) error {
			rd, ok := store.ReaderFrom(ctx)
			if !ok {
				return nil
			}
			for _, i := range c.Changes {
				if err := poolInUse(ctx, rd, c.ChangeSet, c.ChangeSet.Changes[i].ID); err != nil {
					return err
				}
			}
			return nil
		},
	}, {
		Point: hooks.KindPoint(Volume.Name(), "delete", changeset.StagePlan), Kind: hooks.Modify, Owner: "module:storage",
		Failure: hooks.Block, Deadline: 5 * time.Second,
		OnModify: func(ctx context.Context, c *hooks.Context) error {
			rd, ok := store.ReaderFrom(ctx)
			if !ok {
				return nil
			}
			var kinds *store.KindRegistry
			if svc != nil {
				kinds = svc.Kinds
			}
			for _, i := range c.Changes {
				if err := volumeInUse(ctx, rd, kinds, c.ChangeSet, c.ChangeSet.Changes[i]); err != nil {
					return err
				}
			}
			return nil
		},
	}}
}

// volumeInUse refuses deleting a volume made for a resource that still
// keeps its data there, such as a share's files or an app's data, which
// would vanish from under it. The resource lets its volumes go itself:
// deleting it adds the deletes of its volumes, or keeps them, to the same
// change, which are the module's own and never pass here; and an undo
// puts back what it undoes. A volume whose owner is gone, goes in the same
// change or is in another scope, so wasn't made for it, goes as any other.
func volumeInUse(ctx context.Context, rd store.Reader, kinds *store.KindRegistry, cs *changeset.ChangeSet, ch changeset.ResourceChange) error {
	owner := store.ID(ch.Labels[capabilities.OwnerLabel])
	if owner == "" || ch.Op != changeset.OpDelete || ch.Source.Type == hooks.OwnerModule || cs.UndoOf != "" {
		return nil
	}
	if slices.ContainsFunc(cs.Changes, func(c changeset.ResourceChange) bool { return c.ID == owner && c.Op == changeset.OpDelete }) {
		return nil
	}
	o, err := rd.Get(ctx, owner)
	switch {
	case store.ErrNotFound.Is(err):
		return nil
	case err != nil:
		return err
	case o.Deleted() || ch.Scope.Level != store.ScopeServer && o.Scope != ch.Scope:
		return nil
	}
	var volume VolumeSpec
	if err := json.Unmarshal(ch.Before, &volume); err != nil || volume.Name == "" {
		volume.Name = string(ch.ID)
	}
	kind, name := resourceWords(kinds, o)
	return ErrVolumeOwned.New("volume", volume.Name, "kind", kind, "owner", name)
}

// poolInUse refuses removing a pool that volumes or another pool's cache
// still use, unless the change set removes them too. A cache another pool
// no longer uses keeps its pool until the mover has moved the files it
// still holds onto that pool's disks.
func poolInUse(ctx context.Context, rd store.Reader, cs *changeset.ChangeSet, id store.ID) error {
	deleted := func(target store.ID) bool {
		return slices.ContainsFunc(cs.Changes, func(c changeset.ResourceChange) bool { return c.ID == target && c.Op == changeset.OpDelete })
	}
	pool, err := Pool.Get(ctx, rd, id)
	if err != nil {
		return nil
	}
	volumes, err := listAll(ctx, rd, Volume, store.Query{Index: map[string]string{"pool": string(id)}})
	if err != nil {
		return err
	}
	left := 0
	for _, v := range volumes {
		if !deleted(v.ID) {
			left++
		}
	}
	if left > 0 {
		return ErrPoolHasVolumes.New("pool", pool.Spec.Name, "count", strconv.Itoa(left))
	}
	pools, err := listAll(ctx, rd, Pool, store.Query{})
	if err != nil {
		return err
	}
	on := func(dir string) bool { return strings.HasPrefix(dir, poolMount(pool.Spec.Name)+"/") }
	for _, p := range pools {
		if p.ID == id || deleted(p.ID) {
			continue
		}
		if p.Spec.Cache != nil && p.Spec.Cache.Pool == id || p.Server == pool.Server && on(p.Status.Cache) {
			return ErrBusy.New("pool", pool.Spec.Name, "reason", "it is the cache of the pool "+p.Spec.Name)
		}
		if p.Server == pool.Server && slices.ContainsFunc(p.Status.Unread, on) {
			return ErrBusy.New("pool", pool.Spec.Name, "reason", "what it holds of the pool "+p.Spec.Name+" couldn't be read in full, so it may still hold files the mover hasn't moved onto that pool's disks. Check its disks")
		}
		if p.Server == pool.Server && slices.ContainsFunc(p.Status.Draining, on) {
			return ErrBusy.New("pool", pool.Spec.Name, "reason", "it still holds files of the pool "+p.Spec.Name+" that the mover hasn't moved onto that pool's disks")
		}
	}
	return nil
}

// Backups implements modules.BackupProvider: a volume's data is its
// directory on its pool.
func (m *Module) Backups() []modules.Backup {
	return []modules.Backup{{
		Kind:  Volume.Name(),
		Large: true,
		Paths: func(ctx context.Context, r *store.Resource) ([]string, error) {
			obj, err := Volume.Decode(r)
			if err != nil {
				return nil, err
			}
			svc := m.services()
			if svc == nil {
				return nil, ErrNotStarted.New()
			}
			pool, err := Pool.Get(ctx, svc.Store, obj.Spec.Pool)
			if err != nil {
				return nil, err
			}
			return []string{volumeLocation(pool.Spec, obj.Labels[capabilities.OwnerLabel], obj.Spec)}, nil
		},
		// What a VM or database writes while it runs is copied by its own
		// module, which pauses it; temporary files aren't worth keeping.
		Exclude: []string{"*.tmp", ".Trash-*", "lost+found"},
	}}
}

// HealthChecks implements modules.HealthProvider.
func (m *Module) HealthChecks() []modules.HealthCheck {
	return []modules.HealthCheck{
		{Name: "pools", Check: func(ctx context.Context, svc *modules.Services) error {
			pools, err := listAll(ctx, svc.Store, Pool, store.Query{})
			if err != nil {
				return err
			}
			var failing []string
			for _, p := range pools {
				if p.Status.Health == HealthFailing {
					failing = append(failing, p.Spec.Name)
				}
			}
			if len(failing) > 0 {
				return fmt.Errorf("these pools can't keep their data: %v", failing)
			}
			return nil
		}},
		{Name: "hd-idle", Check: func(ctx context.Context, svc *modules.Services) error {
			disks, err := listAll(ctx, svc.Store, Disk, store.Query{})
			if err != nil {
				return err
			}
			if !slices.ContainsFunc(disks, spinsDown) {
				return nil
			}
			st, err := agent.UnitStatus.Call(ctx, svc.Agent, agent.UnitStatusInput{Name: system.SpinDownUnit}, agent.CallOptions{})
			if err != nil {
				return err
			}
			if !st.Active() {
				return errors.New("hd-idle, which spins idle disks down, isn't running")
			}
			return nil
		}},
		{Name: "smartd", Check: func(ctx context.Context, svc *modules.Services) error {
			disks, err := listAll(ctx, svc.Store, Disk, store.Query{})
			if err != nil || len(disks) == 0 {
				return err
			}
			set, err := settings(ctx, svc.Store)
			if err != nil || !set.Monitoring {
				return err
			}
			st, err := agent.UnitStatus.Call(ctx, svc.Agent, agent.UnitStatusInput{Name: "smartmontools.service"}, agent.CallOptions{})
			if err != nil {
				return err
			}
			if !st.Active() {
				return errors.New("smartd, which watches the disks, isn't running")
			}
			return nil
		}},
	}
}

// Hints implements modules.HintProvider.
func (m *Module) Hints() []modules.Hint {
	return []modules.Hint{
		{Kind: Disk.Name(), Description: "A disk Racksail watches, found by its serial number. Its status has its SMART health, temperature and problems.",
			Examples: []string{"Which disks are failing?", "How hot are my disks?", "Spin the backup disk down after 20 minutes idle."}},
		{Kind: Disk.Name(), Action: "burn_in", Description: "Tests a new disk before it holds data. It destroys what is on the disk and takes hours to days; the confirm input is the disk's serial number.",
			Examples: []string{"Burn in the new 8 TB disk before I add it to the array."}},
		{Kind: Pool.Name(), Description: "Disks that keep data together under /mnt/racksail/<name>: btrfs, mdadm, zfs, or parity (disks with their own filesystems, mergerfs and SnapRAID). Status has health, space and a forecast of when it fills.",
			Examples: []string{"Make a mirror of the two new SSDs.", "When will tank be full?", "Is my array healthy?"}},
		{Kind: Pool.Name(), Action: "replace_disk", Description: "Rebuilds a pool onto a new disk in place of a failing or missing one. The confirm input is the new disk's serial number; a job follows the rebuild.",
			Examples: []string{"Replace the failing disk in tank with the new one."}},
		{Kind: Pool.Name(), Action: "make_writable", Description: "Makes a pool taken in read-only, such as an Unraid array, the server's own. A parity pool's parity disks are formatted and parity built anew, encrypted with the pool's key when its disks are encrypted; confirm with the pool's name.",
			Examples: []string{"I've copied what I need; make the imported array writable."}},
		{Kind: Pool.Name(), Action: "build_parity", Description: "Gives up what a parity pool's parity holds and works it out anew from every file, which takes hours, or a day for large disks. For parity SnapRAID can't read, or that can't be trusted after the server's memory failed; until it is done a disk that fails loses its files. Confirm with the pool's name.",
			Examples: []string{"I replaced the bad memory; build the parity of array from scratch."}},
		{Kind: Pool.Name(), Action: "remove_disk", Description: "Takes a disk out of a pool that keeps its data without it. A Btrfs pool moves the disk's data onto its other disks first, which need room for it, and a job follows until the disk is empty; confirm with the pool's name.",
			Examples: []string{"Take the old 2 TB disk out of tank."}},
		{Kind: Volume.Name(), Description: "A place on a pool for a share, an app, a VM or backups, with its own quota and snapshots on Btrfs and ZFS.",
			Examples: []string{"Give the media share a 2 TB quota.", "Take a snapshot of the photos volume before I reorganise it."}},
	}
}

// InboxSources implements modules.InboxProvider: disks that fail, need
// attention or are gone, and pools that are degraded, fill up or wait to be
// made writable.
func (m *Module) InboxSources(svc *modules.Services) []inbox.Registration {
	m.bind(svc)
	return []inbox.Registration{{
		Name: "storage",
		Source: inbox.SourceFunc(func(ctx context.Context, q inbox.Query) ([]inbox.Item, error) {
			return m.inboxItems(ctx, svc)
		}),
		// The items say what ails a disk or a pool for as long as it
		// lasts, so neither the events that said so nor the disks' and
		// pools' own items as resources say it again.
		Covers:   []string{EventDiskFailing, EventDiskWarning, EventDiskMissing, EventPoolFailing, EventPoolDegraded},
		Degraded: []string{Disk.Name(), Pool.Name()},
	}}
}

func (m *Module) inboxItems(ctx context.Context, svc *modules.Services) ([]inbox.Item, error) {
	var out []inbox.Item
	set, err := settings(ctx, svc.Store)
	if err != nil {
		return nil, err
	}
	disks, err := listAll(ctx, svc.Store, Disk, store.Query{})
	if err != nil {
		return nil, err
	}
	access := func(meta store.Meta) inbox.Access { return inbox.Access{Resource: &meta} }
	for _, d := range disks {
		name := d.Spec.Serial
		if d.Spec.Label != "" {
			name = d.Spec.Label
		}
		params := map[string]string{"disk": name, "serial": d.Spec.Serial}
		item := inbox.Item{
			ID: "storage-disk-" + string(d.ID) + "-" + d.Status.Health, Category: inbox.CategoryResource, Subject: d.ID, Kind: Disk.Name(),
			Scope: store.ServerScope(), Params: params, Time: d.Status.CheckedAt, Access: access(d.Meta),
			Actions: []inbox.Action{{Type: inbox.ActionOpenResource, Title: "Open the disk", Target: string(d.ID)}},
		}
		if item.Time.IsZero() {
			item.Time = d.UpdatedAt
		}
		switch {
		case !d.Status.Present && d.Status.ObservedGeneration > 0:
			item.Code, item.Severity = "disk_missing", events.SeverityError
			item.Title, item.Message = "The disk "+name+" is gone", "Racksail watches it, but it isn't in the server any more."
		case d.Status.Health == HealthFailing:
			item.Code, item.Severity = "disk_failing", events.SeverityCritical
			item.Title, item.Message = "The disk "+name+" is failing", problemsMessage(d.Status)+" Replace it before it fails completely."
		case d.Status.Health == HealthWarning:
			item.Code, item.Severity = "disk_warning", events.SeverityWarning
			item.Title, item.Message = "The disk "+name+" needs attention", problemsMessage(d.Status)
		default:
			continue
		}
		item.Version = d.Status.Health + strconv.Itoa(len(d.Status.Problems))
		out = append(out, item)
	}
	pools, err := listAll(ctx, svc.Store, Pool, store.Query{})
	if err != nil {
		return nil, err
	}
	for _, p := range pools {
		// Each item gets its own params, so what one says, such as how full
		// the pool is, isn't in the others.
		newItem := func() inbox.Item {
			return inbox.Item{
				Category: inbox.CategoryResource, Subject: p.ID, Kind: Pool.Name(), Scope: store.ServerScope(), Params: map[string]string{"pool": p.Spec.Name},
				Time: p.UpdatedAt, Access: access(p.Meta), Actions: []inbox.Action{{Type: inbox.ActionOpenResource, Title: "Open the pool", Target: string(p.ID)}},
			}
		}
		if p.Status.Health == HealthDegraded || p.Status.Health == HealthFailing {
			item := newItem()
			item.ID, item.Version = "storage-pool-"+string(p.ID)+"-health", p.Status.Health
			item.Code, item.Severity = "pool_degraded", events.SeverityError
			if p.Status.Health == HealthFailing {
				item.Code, item.Severity = "pool_failing", events.SeverityCritical
			}
			item.Title, item.Message = "The pool "+p.Spec.Name+" needs attention", poolProblemMessage(p.Status)
			out = append(out, item)
		}
		if p.Status.SizeBytes > 0 && p.Status.UsedBytes*100 >= int64(set.CapacityWarnPercent)*p.Status.SizeBytes {
			item := newItem()
			pct := int(p.Status.UsedBytes * 100 / p.Status.SizeBytes)
			item.ID, item.Version = "storage-pool-"+string(p.ID)+"-full", strconv.Itoa(pct/5)
			item.Code, item.Severity = "pool_full", events.SeverityWarning
			item.Params["percent"] = strconv.Itoa(pct)
			item.Title, item.Message = "The pool "+p.Spec.Name+" is "+strconv.Itoa(pct)+"% full", "Free some space or add a disk."
			out = append(out, item)
		} else if d := p.Status.Forecast.DaysToFull; d != nil && *d <= set.ForecastWarnDays {
			item := newItem()
			item.ID, item.Version = "storage-pool-"+string(p.ID)+"-forecast", strconv.Itoa(*d/7)
			item.Code, item.Severity = "pool_filling", events.SeverityWarning
			item.Params["days"] = strconv.Itoa(*d)
			item.Title, item.Message = "The pool "+p.Spec.Name+" fills in about "+strconv.Itoa(*d)+" days", "At the pace it grew this month. Free some space or add a disk."
			out = append(out, item)
		}
		if p.Spec.ReadOnly && p.Labels[capabilities.OwnerLabel] == "" {
			item := newItem()
			item.ID, item.Version = "storage-pool-"+string(p.ID)+"-readonly", "1"
			item.Code, item.Severity = "pool_read_only", events.SeverityNotice
			item.Title, item.Message = "The pool "+p.Spec.Name+" is read-only", "It was taken in as it came. Make it writable once you've checked it."
			out = append(out, item)
		}
	}
	return out, nil
}
