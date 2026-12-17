package backups

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// What runs for backups is restic, in a transient unit per backup,
// restore, check or test, all in the backups' slice, and the scheduler in
// the panel that starts them. Monitoring records the slice, and the
// module's metrics say how each policy, destination and replication last
// did.

// monitor implements capabilities.MonitoringTargets.
type monitor struct{ m *Module }

var _ capabilities.MonitoringTargets = monitor{}

// Targets implements capabilities.MonitoringTargets: the backups' slice,
// whose usage is restic's, once a destination is set up.
func (mon monitor) Targets(ctx context.Context, rd store.Reader) ([]capabilities.MonitoringTarget, error) {
	dests, err := listAll(ctx, rd, Destination.Name(), nil)
	if err != nil || len(dests) == 0 {
		return nil, err
	}
	var deps []store.ID
	for _, d := range dests {
		if !d.Deleted() {
			deps = append(deps, d.ID)
		}
	}
	return []capabilities.MonitoringTarget{{
		Name: "Backups", Scope: store.ServerScope(), Slice: backupSlice, DependsOn: deps,
	}}, nil
}

// Collect implements capabilities.MonitoringTargets.
func (mon monitor) Collect(ctx context.Context) ([]capabilities.MetricSample, error) {
	m := mon.m
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return nil, nil
	}
	now := m.clock()
	var out []capabilities.MetricSample
	add := func(name, help string, value float64, resource store.ID, labels map[string]string) {
		out = append(out, capabilities.MetricSample{Name: name, Help: help, Value: value, Resource: resource, Labels: labels})
	}
	policies, err := listAll(ctx, svc.Store, Policy.Name(), nil)
	if err != nil {
		return nil, err
	}
	for _, res := range policies {
		p, err := Policy.Decode(res)
		if err != nil || p.Deleted() {
			continue
		}
		labels := map[string]string{"policy": p.Spec.Name}
		if !p.Status.LastSuccess.IsZero() {
			add("racksail_backups_last_success_timestamp_seconds", "When a policy's backup last worked at every destination, in Unix seconds", float64(p.Status.LastSuccess.Unix()), p.ID, labels)
			add("racksail_backups_since_success_seconds", "How long ago a policy's backup last worked at every destination", now.Sub(p.Status.LastSuccess).Seconds(), p.ID, labels)
		}
		ok := 0.0
		if p.Status.Last != nil && p.Status.Last.Outcome == OutcomeSucceeded {
			ok = 1
		}
		add("racksail_backups_last_run_succeeded", "Whether a policy's last backup worked at every destination", ok, p.ID, labels)
		if l := p.Status.Last; l != nil {
			add("racksail_backups_last_run_added_bytes", "What a policy's last backup added at its destinations", float64(l.Added), p.ID, labels)
			if !l.Finished.IsZero() {
				add("racksail_backups_last_run_seconds", "How long a policy's last backup ran", l.Finished.Sub(l.Started).Seconds(), p.ID, labels)
			}
		}
	}
	dests, err := listAll(ctx, svc.Store, Destination.Name(), nil)
	if err != nil {
		return nil, err
	}
	for _, res := range dests {
		d, err := Destination.Decode(res)
		if err != nil || d.Deleted() {
			continue
		}
		labels := map[string]string{"destination": d.Spec.Name, "type": d.Spec.Type}
		add("racksail_backups_destination_size_bytes", "What a destination's repository takes", float64(d.Status.SizeBytes), d.ID, labels)
		add("racksail_backups_destination_backups", "How many backups a destination's repository holds", float64(d.Status.Snapshots), d.ID, labels)
		for _, t := range []struct {
			name, help string
			sum        *TestSummary
		}{
			{"racksail_backups_check_passed", "Whether a destination's last integrity check found nothing wrong", d.Status.Check},
			{"racksail_backups_restore_test_passed", "Whether a destination's last restore test restored what it should have", d.Status.Test},
		} {
			if t.sum == nil {
				continue
			}
			v := 0.0
			if t.sum.Passed {
				v = 1
			}
			add(t.name, t.help, v, d.ID, labels)
		}
	}
	replications, err := listAll(ctx, svc.Store, Replication.Name(), nil)
	if err != nil {
		return nil, err
	}
	for _, res := range replications {
		rp, err := Replication.Decode(res)
		if err != nil || rp.Deleted() || rp.Status.Last.IsZero() {
			continue
		}
		labels := map[string]string{"replication": rp.Spec.Name}
		add("racksail_backups_replica_age_seconds", "How old the standby's newest copy of a replication is", now.Sub(rp.Status.Last).Seconds(), rp.ID, labels)
		add("racksail_backups_replica_sent_bytes", "What a replication's last copy sent", float64(rp.Status.Sent), rp.ID, labels)
	}
	if key, _, err := Key.List(ctx, svc.Store, store.Query{Limit: 1}); err == nil && len(key) == 1 && !key[0].Spec.Confirmed.IsZero() {
		add("racksail_backups_key_age_days", "How old the backup key is, in days", now.Sub(key[0].Spec.Confirmed).Hours()/24, key[0].ID, nil)
	}
	return out, nil
}

// HealthChecks implements modules.HealthProvider: once something is backed
// up, the scheduler must keep looking at what is due, and restic must be
// on the server.
func (m *Module) HealthChecks() []modules.HealthCheck {
	return []modules.HealthCheck{
		{Name: "scheduler", Check: m.checkScheduler},
		{Name: "restic", Check: m.checkRestic},
	}
}

// errSchedulerStale says the scheduler stopped looking at what is due.
var errSchedulerStale = errors.New("the backup scheduler hasn't looked at what is due for five minutes, so backups don't start")

func (m *Module) checkScheduler(ctx context.Context, svc *modules.Services) error {
	m.use(svc)
	m.mu.Lock()
	running, last := m.stop != nil, m.lastTick
	m.mu.Unlock()
	if !running {
		if svc == nil || svc.Agent == nil {
			return nil
		}
		return errors.New("the backup scheduler isn't running")
	}
	// The first look waits for the panel to settle.
	if last.IsZero() {
		return nil
	}
	if time.Since(last) > 5*time.Minute {
		return errSchedulerStale
	}
	return nil
}

func (m *Module) checkRestic(ctx context.Context, svc *modules.Services) error {
	if svc == nil || svc.Store == nil || svc.Agent == nil {
		return nil
	}
	dests, _, err := Destination.List(ctx, svc.Store, store.Query{Limit: 1})
	if err != nil || len(dests) == 0 {
		return err
	}
	st, err := agent.StatPath.Call(ctx, svc.Agent, agent.PathInput{Path: resticBinary()}, agent.CallOptions{})
	if err != nil {
		return fmt.Errorf("restic %s isn't installed, so nothing can be backed up: %w", resticRelease.Version, err)
	}
	if !st.Exists {
		return fmt.Errorf("restic %s isn't installed, so nothing can be backed up", resticRelease.Version)
	}
	return nil
}

// Hints implements modules.HintProvider.
func (m *Module) Hints() []modules.Hint {
	return []modules.Hint{
		{Kind: Destination.Name(), Description: "Where backups go: a restic repository on a disk of this server, S3-compatible storage, an SFTP server, " +
			"a rest-server or Backblaze B2. An SFTP server's host key is the person's to give: they read it in the panel's form and check it with the " +
			"server's owner. The backup key must be made first, with the key ceremony; secrets go in the change's secrets, never in the spec.",
			Examples: []string{"Add a Backblaze B2 bucket called acme-backups as a backup destination", "Limit uploads to offsite to 5 MB a second",
				"Back up to the USB disk mounted at /mnt/racksail/usb1"}},
		{Kind: Destination.Name(), Action: "check", Description: "Checks a destination's repository and test-restores a sample of its newest backup, as the monthly test does.",
			Examples: []string{"Check that the offsite backups can be restored"}},
		{Kind: Policy.Name(), Description: "What is backed up, how often and to which destinations: the server itself, every account, the accounts " +
			"on some hosting plans (target.plans, which takes accounts opened on or moved to them later too), some accounts, single resources such " +
			"as one site or database, or directories. Accounts on a hosting plan are backed up no more often, and kept no longer, than their plan " +
			"says; followPlans backs them up exactly as their plan says.",
			Examples: []string{"Back up every account nightly to offsite and keep 14 daily backups", "Back up the server and its panel every week",
				"Follow the hosting plans' backup policies for every account", "Send the Pro plan's accounts to the offsite destination every night"}},
		{Kind: Policy.Name(), Action: "run", Description: "Starts a backup of what a policy takes now, beside its schedule.",
			Examples: []string{"Back up nightly now"}},
		{Kind: Schedule.Name(), Description: "Takes read-only Btrfs snapshots of what it targets every few minutes and keeps as many as it says, " +
			"for quick restores from the time browser.",
			Examples: []string{"Snapshot every account's files every hour and keep a day of them"}},
		{Kind: Restore.Name(), Description: "Puts data back from a restore point, as listBackupsPoints names them: files and folders by their paths, " +
			"or resources' data, in their place or another; a DNS zone restored into itself gets its records back too. What is there is snapshotted first so the restore can be put back.",
			Examples: []string{"Restore wp-config.php of example.com from yesterday's backup", "Restore the shop database from last night into a new database"}},
		{Kind: Archive.Name(), Description: "A portable archive of an account, to download or to move it to another server, with its secrets " +
			"encrypted to the backup key or to an age or SSH key given.",
			Examples: []string{"Make an archive of the acme account I can download"}},
		{Kind: Replication.Name(), Description: "Copies what it targets to a standby server of the cluster with Btrfs send and receive, sending only what changed.",
			Examples: []string{"Copy every account to web2 every 15 minutes"}},
	}
}
