package architecture

// The kind, reconciler and agent operation internals.md shows, exactly as it
// shows them. TestExamplesAreShownAsTheyAre keeps the two the same, and
// TestZoneExampleRuns runs them.

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// ZoneSpec is what the user wants: the zone's name and settings.
type ZoneSpec struct {
	Name string `json:"name" doc:"The zone's domain name" example:"example.com"`
	// TSIGKey is a reference to the zone's transfer key, never the key itself.
	TSIGKey string `json:"tsigKey,omitempty" doc:"The key secondaries use to transfer the zone"`
}

// ZoneStatus is what the reconciler last saw. Embedding store.Status puts
// the phase, message, code, params and conditions at the top level of the
// status.
type ZoneStatus struct {
	store.Status
	Serial uint32 `json:"serial,omitempty"`
}

var Zone = store.Define[ZoneSpec, ZoneStatus](store.KindInfo{
	Name: "dns.zone", Prefix: "zone", Scope: store.ScopeAccount,
	Title: "Zone", Plural: "zones",
	Description: "A DNS zone served by the authoritative name server.",
	Indexes:     []store.Index{{Name: "name", Path: "name", Unique: true, Fold: true}},
	UI:          store.UIHints{Fields: map[string]store.FieldHint{"tsigKey": {Sensitive: true}}},
})

type zoneReconciler struct{}

func (zoneReconciler) Plan(ctx context.Context, z *store.Object[ZoneSpec, ZoneStatus], req reconcile.Request) (reconcile.Plan, error) {
	file := "/etc/knot/zones/" + z.Spec.Name + ".zone"
	if z.Deleted() {
		return reconcile.Plan{Steps: []agent.Step{agent.RemovePath.Step(agent.RemovePathInput{Path: file})}}, nil
	}
	// Each generation of the settings gets a serial of its own, so Knot can
	// tell whether it serves the file as written.
	serial := uint32(z.Generation)
	return reconcile.Plan{Steps: []agent.Step{
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: "/etc/knot/zones", Mode: 0o750, Parents: true}),
		agent.WriteFile.Step(agent.WriteFileInput{Path: file, Content: renderZone(z.Spec, serial), Mode: 0o640}),
		ReloadZone.Step(ReloadZoneInput{Zone: z.Spec.Name, Serial: serial}),
	}}, nil
}

func (zoneReconciler) Apply(ctx context.Context, z *store.Object[ZoneSpec, ZoneStatus], plan reconcile.Plan, ex reconcile.Executor) (ZoneStatus, error) {
	st := z.Status
	err := reconcile.ApplySteps(ctx, z.Generation, plan, ex, &st.Status, time.Now())
	if err == nil && !z.Deleted() {
		st.Serial = uint32(z.Generation)
	}
	return st, err
}

// ReloadZoneInput names a zone and the serial its file has.
type ReloadZoneInput struct {
	Zone   string `json:"zone" doc:"The zone's domain name"`
	Serial uint32 `json:"serial" doc:"The serial of the SOA record in the zone's file"`
}

// zoneName is compiled the first time it's used, so the processes that never
// check a zone's name don't keep it.
var zoneName = lazyregexp.New(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)

// Validate checks every field before anything runs.
func (in ReloadZoneInput) Validate() error {
	if !zoneName.MatchString(in.Zone) {
		return fmt.Errorf("%q isn't a domain name", in.Zone)
	}
	return nil
}

var ReloadZone = agent.Register(agent.Def[ReloadZoneInput, agent.Result]{
	Name:        "dns.ReloadZone",
	Summary:     "Load a zone's file",
	Description: "Has Knot DNS load a zone's file when the serial it serves isn't the file's, and changes nothing when it is.",
	Run: func(ctx context.Context, env *agent.Env, in ReloadZoneInput) (agent.Result, error) {
		// What Knot serves now; a zone it hasn't loaded yet has no serial.
		status, err := env.System.Exec.Run(ctx, system.Command{Path: "/usr/sbin/knotc", Args: []string{"zone-status", in.Zone, "+serial"}})
		if err == nil && strings.HasSuffix(strings.TrimSpace(string(status.Stdout)), "serial: "+strconv.FormatUint(uint64(in.Serial), 10)) {
			return agent.Unchanged(), nil
		}
		effect := system.Effect{Type: system.EffectService, Action: "reload", Target: "knot.service", Detail: in.Zone}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if _, err := env.System.Exec.Run(ctx, system.Command{Path: "/usr/sbin/knotc", Args: []string{"zone-reload", in.Zone}}); err != nil {
			return agent.Result{}, err
		}
		return agent.Changed(effect), nil
	},
})
