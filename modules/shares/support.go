package shares

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Events the module publishes beyond its kinds' own.
const (
	EventSnapshotTaken  = "shares.share.snapshot_taken"
	EventSnapshotFailed = "shares.share.snapshot_failed"
	EventRecycleCleaned = "shares.share.recycle_bin_cleaned"
	EventQuotaReached   = "shares.share.quota_reached"
	EventQuotaCleared   = "shares.share.quota_cleared"
	EventUserLockedOut  = "shares.user.locked_out"
)

// UserLockedOut says a share user gave too many wrong passwords and can't
// sign in for a while.
type UserLockedOut struct {
	User string `json:"user" doc:"The share user's name"`
	// Protocol is webdav: Samba keeps its own lockouts, which it doesn't
	// tell of.
	Protocol       string    `json:"protocol" enum:"webdav" doc:"What the user is locked out of"`
	WrongPasswords int       `json:"wrongPasswords" doc:"How many wrong passwords they gave"`
	Until          time.Time `json:"until" doc:"When the lockout ends"`
}

// SnapshotTaken says a share's schedule took a snapshot.
type SnapshotTaken struct {
	Share    string   `json:"share" doc:"The share's name"`
	Snapshot string   `json:"snapshot" doc:"The snapshot, named by when it was taken"`
	Pruned   []string `json:"pruned,omitempty" doc:"The snapshots removed for being past how many the share keeps"`
}

// SnapshotFailed says a share's scheduled snapshot couldn't be taken.
type SnapshotFailed struct {
	Share  string `json:"share" doc:"The share's name"`
	Reason string `json:"reason" doc:"Why the snapshot couldn't be taken"`
}

// RecycleCleaned says what a share's recycle bin let go of once it had
// kept it long enough.
type RecycleCleaned struct {
	Share string `json:"share" doc:"The share's name"`
	Files int    `json:"files" doc:"How many files were removed"`
	Bytes int64  `json:"bytes" doc:"The space freed, in bytes"`
}

// QuotaReached says a share takes most of its quota.
type QuotaReached struct {
	Share      string `json:"share" doc:"The share's name"`
	UsedBytes  int64  `json:"usedBytes" doc:"What the share takes, in bytes"`
	QuotaBytes int64  `json:"quotaBytes" doc:"Its quota, in bytes"`
	Percent    int    `json:"percent" doc:"How much of its quota it takes, in percent"`
}

// QuotaCleared says a share that took most of its quota takes less of it
// again.
type QuotaCleared struct {
	Share      string `json:"share" doc:"The share's name"`
	UsedBytes  int64  `json:"usedBytes" doc:"What the share takes, in bytes"`
	QuotaBytes int64  `json:"quotaBytes" doc:"Its quota, in bytes, or 0 when it has none any more"`
	Percent    int    `json:"percent" doc:"How much of its quota it takes, in percent"`
}

// Events implements modules.EventProvider.
func (m *Module) Events() []events.Type {
	return []events.Type{
		{Name: EventSnapshotTaken, Description: "A share's schedule took a snapshot of it.", Severity: events.SeverityInfo, Data: SnapshotTaken{}, Ends: []string{EventSnapshotFailed}},
		{Name: EventSnapshotFailed, Description: "A share's scheduled snapshot couldn't be taken.", Severity: events.SeverityWarning, Data: SnapshotFailed{}},
		{Name: EventRecycleCleaned, Description: "A share's recycle bin removed files it had kept as long as it keeps them.", Severity: events.SeverityInfo, Data: RecycleCleaned{}},
		{Name: EventQuotaReached, Description: "A share takes most of its quota.", Severity: events.SeverityWarning, Data: QuotaReached{}},
		{Name: EventQuotaCleared, Description: "A share that took most of its quota takes less of it again.", Severity: events.SeverityNotice, Data: QuotaCleared{}, Ends: []string{EventQuotaReached}},
		{Name: EventUserLockedOut, Description: "A share user gave too many wrong passwords over WebDAV and can't sign in for a while.", Severity: events.SeverityWarning, Data: UserLockedOut{}},
	}
}

// publish publishes one of the module's events, logging what it couldn't.
func publish(ctx context.Context, svc *modules.Services, e events.Event, data any) {
	if svc == nil || svc.Events == nil {
		return
	}
	if data != nil {
		if raw, err := json.Marshal(data); err == nil {
			e.Data = raw
		}
	}
	if err := svc.Events.Publish(ctx, e); err != nil && svc.Log != nil {
		svc.Log.Warn("publishing an event", "type", e.Type, "subject", e.Subject, "error", err)
	}
}

// Backups implements modules.BackupProvider: a share's data is its
// volume's files, less its recycle bin, which holds what people deleted.
// Its snapshots live beside it and aren't backups. Share users and groups
// hold nothing beyond their settings and passwords, which the panel keeps,
// and their Linux users, Samba accounts and WebDAV sign-ins are made again
// from those.
func (m *Module) Backups() []modules.Backup {
	return []modules.Backup{{
		Kind:    Share.Name(),
		Large:   true,
		Exclude: []string{recycleDir},
		Paths: func(ctx context.Context, r *store.Resource) ([]string, error) {
			s, err := Share.Decode(r)
			if err != nil {
				return nil, err
			}
			if s.Status.Path != "" {
				return []string{s.Status.Path}, nil
			}
			storage, err := m.storage()
			svc := m.services()
			if err != nil || storage == nil || svc == nil {
				return nil, err
			}
			p, err := volumePath(ctx, svc.Store, storage, s.ID)
			if err != nil || p == "" {
				return nil, err
			}
			return []string{p}, nil
		},
	}}
}

// HealthChecks implements modules.HealthProvider: the services shares use
// run, no share failed its last reconcile, and wrong passwords given over
// WebDAV are watched for.
func (m *Module) HealthChecks() []modules.HealthCheck {
	return []modules.HealthCheck{
		{Name: "shares", Check: func(ctx context.Context, svc *modules.Services) error {
			var failing []string
			if err := each(ctx, svc.Store, Share, func(s *store.Object[ShareSpec, ShareStatus]) error {
				if s.Status.Phase == store.PhaseFailed {
					failing = append(failing, s.Spec.Name)
				}
				return nil
			}); err != nil {
				return err
			}
			if len(failing) > 0 {
				return fmt.Errorf("shares that failed: %s", strings.Join(failing, ", "))
			}
			return nil
		}},
		{Name: "samba", Check: m.serviceRuns(smb, nil, smbdUnit, "Samba")},
		{Name: "nfs", Check: m.serviceRuns(nfs, nil, nfsUnit, "The NFS server")},
		{Name: "webdav", Check: m.serviceRuns(webdav, nil, webdavUnits[0], "The WebDAV server")},
		{Name: "bonjour", Check: m.serviceRuns(smb, settings.announceMacs, avahiUnit, "Avahi, which announces the shares to Macs,")},
		{Name: "wsdd", Check: m.serviceRuns(smb, settings.announceWindows, wsddUnit, "wsdd, which announces the server to Windows,")},
		{Name: "lockouts", Check: m.signIns.healthy},
	}
}

// serviceRuns checks that a service runs while a share is reached over
// it, and the settings, when wanted says so, want it.
func (m *Module) serviceRuns(protocol func(Protocols) bool, wanted func(settings) bool, unit, what string) func(ctx context.Context, svc *modules.Services) error {
	return func(ctx context.Context, svc *modules.Services) error {
		used := false
		if err := each(ctx, svc.Store, Share, func(s *store.Object[ShareSpec, ShareStatus]) error {
			used = used || protocol(s.Spec.Protocols)
			return nil
		}); err != nil || !used || svc.Agent == nil {
			return err
		}
		if wanted != nil {
			set, err := moduleSettings(ctx, svc.Store)
			if err != nil || !wanted(set) {
				return err
			}
		}
		st, err := agent.UnitStatus.Call(ctx, svc.Agent, agent.UnitStatusInput{Name: unit}, agent.CallOptions{})
		if err != nil {
			return err
		}
		if !st.Active() {
			return fmt.Errorf("%s isn't running: %s is %s", what, unit, st.ActiveState)
		}
		return nil
	}
}

// Hints implements modules.HintProvider.
func (m *Module) Hints() []modules.Hint {
	return []modules.Hint{
		{Kind: Share.Name(), Description: "A folder shared over SMB (Windows, macOS, Linux, phones), NFS (Unix machines on the network; the server's own shares only) " +
			"or WebDAV (through the edge with HTTPS). Its data is a volume in a storage pool, so it has a quota and, on a Btrfs or ZFS pool, snapshots. " +
			"access gives share users and share groups read or write; guest lets people in without signing in; readOnly lets nobody change files. " +
			"timeMachine makes it a backup destination for Macs; recycleBin keeps files deleted over SMB for keepDays. listSharesPools lists the pools. " +
			"existing, with pool and openFiles, makes a folder already on a pool the share's data where it is, such as one listStoragePoolFolders finds " +
			"at the top of disks taken in from an old server; on a read-only pool the share must be readOnly too.",
			Examples: []string{"Share a folder called Media over SMB for the family group to read", "Make a Time Machine share for alice with a 1 TB limit",
				"Let 192.168.1.40 mount Media over NFS read-only", "Turn on hourly snapshots for Documents, keeping 48",
				"Share the Movies folder of the old array where it is"}},
		{Kind: Share.Name(), Action: actionSnapshot, Description: "Takes a snapshot of the share now, which Windows lists among previous versions.",
			Examples: []string{"Take a snapshot of Documents before I reorganize it"}},
		{Kind: Share.Name(), Action: actionEmptyRecycle, Description: "Removes files from the share's recycle bin for good: all of them, or those deleted at least olderThanDays ago.",
			Examples: []string{"Empty the recycle bin of Media", "Remove what was deleted from Documents more than a month ago"}},
		{Kind: Share.Name(), Action: actionDeleteSnapshots, Description: "Removes the share's snapshots for good, all of them or those named in names, freeing their space; " +
			"turning snapshots off keeps those there are until this removes them.",
			Examples: []string{"Remove the snapshots of Media now that its snapshots are off", "Remove last week's snapshots of Documents"}},
		{Kind: User.Name(), Description: "Someone who signs in to shares over SMB and WebDAV with a name and password, never to the panel or the server. " +
			"Set a password of 8 characters to 72 bytes, on one line, with the password secret; disabled keeps them out without removing them; " +
			"groups puts them in share groups. Too many wrong passwords lock them out for a while, as the module's settings say.",
			Examples: []string{"Add a share user bob in the family group", "Turn off the share user carol", "Set a new password for alice"}},
		{Kind: User.Name(), Action: actionUnlock, Description: "Lets a share user locked out after too many wrong passwords sign in over SMB and WebDAV again at once.",
			Examples: []string{"Let alice sign in again"}},
		{Kind: Group.Name(), Description: "Share users given access to shares together; a share's access can name the group instead of each member.",
			Examples: []string{"Make a share group called family", "Give the family group write access to Photos"}},
	}
}

// PlanTransition implements modules.TransitionPlanner. Turning the module
// off stops the services shares use, keeping every share's data and
// settings; turning it on again starts them, but for what announces the
// server, which the shares set up as they are reconciled once it is on, so
// an announcer that can't run never keeps it off. Removing it also removes the
// WebDAV server's units, the share users' and groups' Linux users and
// groups and the configuration the module wrote; Samba, the NFS server
// and Apache are uninstalled from what the manifest names. Shares' data
// goes with their resources unless it is kept.
func (m *Module) PlanTransition(ctx context.Context, req modules.TransitionRequest) (reconcile.Plan, error) {
	w, err := loadWorld(ctx, req.Read, nil, nil)
	if err != nil {
		return reconcile.Plan{}, err
	}
	var steps []agent.Step
	switch {
	case req.To == modules.StateOn:
		for _, s := range []struct {
			used bool
			unit string
		}{
			{w.uses(smb), smbdUnit}, {w.uses(nfs), nfsUnit}, {w.uses(webdav), webdavUnits[0]},
		} {
			if s.used {
				steps = append(steps,
					agent.EnableUnits.Step(agent.UnitsInput{Names: []string{s.unit}}),
					agent.StartUnit.Step(agent.UnitInput{Name: s.unit}))
			}
		}
		return reconcile.Plan{Steps: steps}, nil
	case !req.Remove:
		// The shares stop being announced with them. Avahi stops too when
		// the module installed it and nothing else announces through it,
		// and keeps running while another module uses it.
		steps = []agent.Step{
			RemoveBonjour.Titled("Stop announcing the shares to Macs", agent.Empty{}),
			StopServices.Titled("Stop the services shares use", UnitsInput{Units: append([]string{smbdUnit, nmbdUnit, nfsUnit, wsddUnit}, webdavUnits...)}),
		}
		if _, shared := req.Shared.Unit(avahiUnit); !shared {
			steps = append(steps, ReleaseAvahi.Titled("Stop Avahi, which announces nothing now", agent.Empty{}))
		}
		return reconcile.Plan{Steps: steps}, nil
	}
	for _, name := range webdavUnits {
		steps = append(steps, agent.RemoveUnit.Step(agent.UnitInput{Name: name}))
	}
	steps = append(steps,
		RemoveWebDAV.Titled("Remove the WebDAV server's configuration and sign-ins", RemoveWebDAVInput{SignIns: true}),
		agent.DeleteUser.Step(agent.DeleteUserInput{Name: webdavUser}),
		agent.RemoveUnit.Step(agent.UnitInput{Name: wsddUnit}),
		agent.DeleteUser.Step(agent.DeleteUserInput{Name: wsddUser}),
	)
	// The Linux users and groups go even when the data stays: they are
	// made again from the share users and groups that are kept, and the
	// shares' files are given to the group again then.
	for _, u := range w.Users {
		steps = append(steps, agent.DeleteUser.Step(agent.DeleteUserInput{Name: unixUser(u.Name)}))
	}
	for _, g := range w.Groups {
		steps = append(steps, agent.DeleteGroup.Step(agent.NameInput{Name: unixGroup(g.Name)}))
	}
	steps = append(steps,
		agent.DeleteGroup.Step(agent.NameInput{Name: sharesGroup}),
		RemoveConfig.Titled("Remove the configuration the shares module wrote", agent.Empty{}),
	)
	return reconcile.Plan{Steps: steps}, nil
}
