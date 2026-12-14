package cluster

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/updates"
)

// upgradeWait is how long an upgrade waits for the server's agent to come
// back on the new release.
const upgradeWait = 5 * time.Minute

// upgrade installs the panel's own release on a server: the binary for the
// server's architecture, checked against the release's signed manifest,
// which the server's agent downloads, verifies and swaps in with snapshots
// taken first, rolling back by itself if it doesn't come back healthy. It
// then waits for the agent to connect again on the new release.
func (m *Module) upgrade(ctx context.Context, obj *store.Object[ServerSpec, ServerStatus]) (UpgradeOutput, error) {
	ctx = context.WithValue(ctx, upgradeCall{}, true)
	out := UpgradeOutput{From: obj.Status.Version}
	if _, busy := m.upgrading.LoadOrStore(obj.ID, true); busy {
		return out, ErrUpgrade.New("server", obj.Spec.Name, "reason", "an upgrade of it is running already")
	}
	defer m.upgrading.Delete(obj.ID)
	svc := m.services()
	if svc == nil {
		return out, ErrUpgrade.New("server", obj.Spec.Name, "reason", "the cluster module hasn't started")
	}
	panel := updates.Build().Version
	want, err := updates.ParseVersion(panel)
	if err != nil {
		return out, ErrUpgrade.New("server", obj.Spec.Name, "reason", "the panel runs a development build, which only a release can be upgraded to")
	}
	client, err := m.agentOf(ctx, obj.ID)
	if err != nil {
		return out, err
	}
	facts, err := agent.GetFacts.Call(ctx, client, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return out, ErrUpgrade.Wrap(err, "server", obj.Spec.Name, "reason", err.Error())
	}
	if current := versionOf(ctx, client); current != "" {
		out.From = current
		if skew, _ := SkewOf(panel, current, ""); skew == SkewSame && strings.TrimPrefix(current, "v") == strings.TrimPrefix(panel, "v") {
			out.To = current
			return out, nil
		}
	}
	var mirrors []string
	if list, _, err := updates.Kind.List(ctx, svc.Store, store.Query{Limit: 1}); err == nil && len(list) > 0 {
		mirrors = list[0].Spec.Mirrors
	}
	c := updates.NewClient(mirrors)
	releases, err := c.Releases(ctx)
	if err != nil {
		return out, ErrUpgrade.Wrap(err, "server", obj.Spec.Name, "reason", err.Error())
	}
	tag := ""
	for _, r := range releases {
		if r.Version == want {
			tag = r.Tag
			break
		}
	}
	if tag == "" {
		return out, ErrUpgrade.New("server", obj.Spec.Name, "reason", "the panel's release "+panel+" isn't published")
	}
	root, _, err := c.TrustedRoot(ctx, filepath.Join(svc.Config.Paths.State, "updates"))
	if err != nil {
		return out, ErrUpgrade.Wrap(err, "server", obj.Spec.Name, "reason", err.Error())
	}
	rel, err := c.Manifest(ctx, root, tag)
	if err != nil {
		return out, ErrUpgrade.Wrap(err, "server", obj.Spec.Name, "reason", err.Error())
	}
	asset, ok := rel.Binary(facts.Arch)
	if !ok {
		return out, ErrUpgrade.New("server", obj.Spec.Name, "reason", tag+" has no binary for "+facts.Arch)
	}
	files, bundles := c.AssetURLs(tag, asset)
	in := updates.InstallReleaseInput{
		Tag: tag, Asset: asset.Name, Size: asset.Size, SHA256: asset.SHA256, URLs: files, BundleURLs: bundles,
		TrustedRootURLs: c.TrustedRootURLs(), Binary: updates.Binaries[0], Snapshot: snapshotLabel(want.String()),
	}
	if _, err := updates.InstallRelease.Call(ctx, client, in, agent.CallOptions{Owner: obj.ID}); err != nil {
		return out, ErrUpgrade.Wrap(err, "server", obj.Spec.Name, "reason", err.Error())
	}
	// The agent restarts on the new binary and connects again.
	deadline := time.Now().Add(upgradeWait)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return out, ctx.Err()
		case <-time.After(5 * time.Second):
		}
		client, err := m.agentOf(ctx, obj.ID)
		if err != nil {
			continue
		}
		callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		v := versionOf(callCtx, client)
		cancel()
		if v != "" && strings.TrimPrefix(v, "v") == strings.TrimPrefix(panel, "v") {
			out.To = v
			m.svcEnqueue(ctx, obj.ID)
			m.publish(ctx, EventUpgraded, obj, "The server "+obj.Spec.Name+" runs Racksail "+v+" now.",
				UpgradedData{Server: obj.ID, Name: obj.Spec.Name, From: out.From, To: v})
			return out, nil
		}
	}
	return out, ErrUpgrade.New("server", obj.Spec.Name, "reason", "it didn't come back on "+panel+" within five minutes; its agent rolls the release back by itself if it isn't healthy")
}

// snapshotLabel names the snapshots a server takes before an upgrade.
func snapshotLabel(version string) string {
	var b strings.Builder
	b.WriteString("cluster_upgrade_")
	for _, r := range strings.ToLower(version) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	l := strings.TrimRight(b.String(), "_")
	if len(l) > 64 {
		l = l[:64]
	}
	return l
}

// monitoringTargets gives monitoring the cluster's hub, and a metric per
// server for whether it answers and how much room it has.
type monitoringTargets struct{ m *Module }

// Targets implements capabilities.MonitoringTargets.
func (t monitoringTargets) Targets(ctx context.Context, rd store.Reader) ([]capabilities.MonitoringTarget, error) {
	servers, err := listServers(ctx, rd)
	if err != nil || len(servers) == 0 {
		return nil, err
	}
	out := []capabilities.MonitoringTarget{{
		Name: "Cluster hub", Scope: store.ServerScope(),
		Checks: []reconcile.HealthCheck{{Name: "hub", Type: "tcp", Target: hubCheckTarget(t.m)}},
	}}
	for _, s := range servers {
		if !s.Deleted() {
			out = append(out, capabilities.MonitoringTarget{Name: s.Spec.Name, Resource: s.ID, Kind: Server.Name(), Scope: s.Scope})
		}
	}
	return out, nil
}

// hubCheckTarget is where monitoring checks that the hub listens.
func hubCheckTarget(m *Module) string {
	if _, addr := m.running(); addr != "" {
		return addr
	}
	return hubAddress(m.services())
}

// Collect implements capabilities.MonitoringTargets.
func (t monitoringTargets) Collect(ctx context.Context) ([]capabilities.MetricSample, error) {
	svc := t.m.services()
	if svc == nil || svc.Store == nil {
		return nil, nil
	}
	servers, err := listServers(ctx, svc.Store)
	if err != nil {
		return nil, err
	}
	var out []capabilities.MetricSample
	for _, s := range servers {
		if s.Deleted() {
			continue
		}
		labels := map[string]string{"server": s.Spec.Name}
		up := 0.0
		if ok, _ := t.m.online(s.ID); ok {
			up = 1
		}
		out = append(out,
			capabilities.MetricSample{Name: "racksail_cluster_server_up", Help: "Whether the server's agent is connected to the panel", Labels: labels, Value: up, Resource: s.ID},
			capabilities.MetricSample{Name: "racksail_cluster_server_accounts", Help: "Accounts placed on the server", Labels: labels, Value: float64(s.Status.Accounts), Resource: s.ID},
		)
		if s.Status.MemoryBytes > 0 {
			out = append(out, capabilities.MetricSample{Name: "racksail_cluster_server_memory_available_ratio", Help: "The share of the server's memory still available",
				Labels: labels, Value: float64(s.Status.MemoryAvailableBytes) / float64(s.Status.MemoryBytes), Resource: s.ID})
		}
		if s.Status.DiskBytes > 0 {
			out = append(out, capabilities.MetricSample{Name: "racksail_cluster_server_disk_free_ratio", Help: "The share of the server's data filesystem still free",
				Labels: labels, Value: float64(s.Status.DiskFreeBytes) / float64(s.Status.DiskBytes), Resource: s.ID})
		}
	}
	return append(out, standbyMetrics(ctx, svc, time.Now().UTC())...), nil
}
