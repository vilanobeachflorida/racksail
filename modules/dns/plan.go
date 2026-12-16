package dns

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The reconcilers are written against the untyped interface, so Apply
// sees the request as Plan did and can work out what the status reports.

// installSteps install Knot DNS, and Unbound when the resolver runs, the
// first time the server serves a zone.
func (m *Module) installSteps(ctx context.Context, rd store.Reader, resolver bool) ([]agent.Step, error) {
	steps, err := modules.InstallSteps(ctx, rd, m.Manifest(), "knot", modules.Install{})
	if err != nil {
		return nil, err
	}
	if resolver {
		more, err := modules.InstallSteps(ctx, rd, m.Manifest(), "unbound", modules.Install{})
		if err != nil {
			return nil, err
		}
		steps = append(steps, more...)
	}
	return steps, nil
}

// serverPlan is what keeps a server's DNS service in line: the zones' files
// in publish, Knot DNS's configuration, then what remove takes away, the
// services and the local resolver. When the server has nothing left to
// serve, it stops them.
func (m *Module) serverPlan(ctx context.Context, req reconcile.Request, server store.ID, env environment, publish, remove []agent.Step) (reconcile.Plan, error) {
	cfg, problems, err := m.knotConfig(ctx, req.Read, req.Secrets, server, req.Resource.ID, env)
	if err != nil {
		return reconcile.Plan{}, err
	}
	// The resource's own settings are refused here, before they can reach
	// the configuration; another's are left out of it until fixed.
	if err := problems[req.Resource.ID]; err != nil && !req.Resource.Deleted() {
		return reconcile.Plan{}, err
	}
	// systemd-resolved has port 53 on two of the server's addresses, so it
	// makes room while Knot DNS answers on all of them.
	giveBack := agent.TakeDNSPort.Titled("Give port 53 back to the server's own resolver", agent.DNSPortInput{For: agent.DNSPortKnot})
	if len(cfg.Zones) == 0 {
		steps := []agent.Step{ApplyServerConfig.Titled("Configure Knot DNS without the zone", ServerConfigInput{Config: cfg, Optional: true})}
		steps = append(steps, remove...)
		steps = append(steps,
			UseLocalResolver.Titled("Put back the server's resolver settings", LocalResolverInput{Enable: false}),
			RemoveResolverConfig.Step(agent.Empty{}),
			StopServices.Titled("Stop Knot DNS and the local resolver", StopServicesInput{Units: []string{unboundUnit, knotUnit}}),
			giveBack,
		)
		return reconcile.Plan{Steps: steps}, nil
	}
	resolver := env.resolverOn(server)
	steps, err := m.installSteps(ctx, req.Read, resolver)
	if err != nil {
		return reconcile.Plan{}, err
	}
	steps = append(steps, publish...)
	everywhere := slices.Contains(cfg.Listen, everyIPv4)
	if everywhere {
		steps = append(steps, agent.TakeDNSPort.Titled("Let Knot DNS answer on port 53", agent.DNSPortInput{For: agent.DNSPortKnot, Taken: true}))
	}
	steps = append(steps, ApplyServerConfig.Step(ServerConfigInput{Config: cfg}))
	steps = append(steps, remove...)
	steps = append(steps,
		agent.EnableUnits.Titled("Start Knot DNS at boot", agent.UnitsInput{Names: []string{knotUnit}}),
		agent.StartUnit.Titled("Start Knot DNS", agent.UnitInput{Name: knotUnit}),
	)
	if !everywhere {
		steps = append(steps, giveBack)
	}
	checks := []reconcile.HealthCheck{{Name: "Knot DNS runs", Type: reconcile.CheckUnit, Target: knotUnit}}
	if resolver {
		rc, err := resolverConfig(ctx, req.Read, server, env)
		if err != nil {
			return reconcile.Plan{}, err
		}
		steps = append(steps,
			ApplyResolverConfig.Step(ResolverConfigInput{Config: rc}),
			agent.EnableUnits.Titled("Start the local resolver at boot", agent.UnitsInput{Names: []string{unboundUnit}}),
			agent.StartUnit.Titled("Start the local resolver", agent.UnitInput{Name: unboundUnit}),
			UseLocalResolver.Step(LocalResolverInput{Enable: !env.settings.Resolver.KeepSystem}),
		)
		checks = append(checks, reconcile.HealthCheck{Name: "The local resolver runs", Type: reconcile.CheckUnit, Target: unboundUnit})
	} else {
		steps = append(steps,
			UseLocalResolver.Titled("Put back the server's resolver settings", LocalResolverInput{Enable: false}),
			RemoveResolverConfig.Step(agent.Empty{}),
			StopServices.Titled("Stop the local resolver", StopServicesInput{Units: []string{unboundUnit}}),
		)
	}
	return reconcile.Plan{Steps: steps, Checks: checks}, nil
}

// replan plans a change again once it holds the module's write lock, and
// returns the fresh plan with the function that lets go of the lock.
// Reconcilers of different kinds write the same knot.conf and zone files,
// so each writes what was worked out after the writer before it was done,
// and a plan made earlier can't put back what a newer one replaced.
func (m *Module) replan(ctx context.Context, req reconcile.Request, plan func(context.Context, reconcile.Request) (reconcile.Plan, error)) (reconcile.Plan, func(), error) {
	m.writing.Lock()
	fresh, err := plan(ctx, req)
	if err != nil {
		m.writing.Unlock()
		return reconcile.Plan{}, func() {}, err
	}
	return fresh, m.writing.Unlock, nil
}

// replanBuilt is replan for a plan that publishes zones again, which also
// returns what each zone's file was built from.
func (m *Module) replanBuilt(ctx context.Context, req reconcile.Request, plan func(context.Context, reconcile.Request) (reconcile.Plan, []*built, error)) (reconcile.Plan, []*built, func(), error) {
	var list []*built
	fresh, done, err := m.replan(ctx, req, func(ctx context.Context, req reconcile.Request) (reconcile.Plan, error) {
		p, b, err := plan(ctx, req)
		list = b
		return p, err
	})
	return fresh, list, done, err
}

// publishing is what publishing every zone of a server takes: the steps
// that write the zones' files, what hooks' patches to them change, and
// what each file was built from, which the zone's status reports.
type publishing struct {
	steps   []agent.Step
	effects []system.Effect
	built   []*built
}

// publishAll publishes every primary zone placed on a server, as changes
// that reach them all do.
func (m *Module) publishAll(ctx context.Context, rd store.Reader, server store.ID, env environment) (publishing, error) {
	set, err := readZoneSet(ctx, rd)
	if err != nil {
		return publishing{}, err
	}
	var p publishing
	for _, z := range set.zones {
		if z.Server != server || z.Spec.mode() != ModePrimary {
			continue
		}
		b, err := m.buildIn(ctx, rd, set, z, env)
		if err != nil {
			return publishing{}, err
		}
		p.steps = append(p.steps, m.publishStep(b))
		if b.patch != nil {
			p.effects = append(p.effects, b.patch.Effects(zoneFilePath(z.Spec.Name))...)
		}
		p.built = append(p.built, b)
	}
	return p, nil
}

// changing reports whether a reconcile carries out what the one before it
// didn't: a new generation, a delete, or one whose apply failed.
func changing(st store.Status, generation int64, deleted bool) bool {
	return deleted || st.ObservedGeneration != generation || st.Phase != store.PhaseReady
}

// rebuilt brings the statuses of zones whose files were published again
// for a change beyond their own, such as other name servers, secondaries
// or settings, in line with what their files hold now: the name servers
// and host records the registrar should have, which the delegation check
// expects and dns.records tells consumers, the TTL records without their
// own take, and how many records there are. Otherwise only a zone's own
// reconcile would report them, as late as the next resync. Zones that
// were never reconciled report all of it with their first reconcile, and
// those that waited to be published again are ready.
func (m *Module) rebuilt(ctx context.Context, list []*built) {
	svc := m.services()
	if svc == nil || svc.Store == nil || len(list) == 0 {
		return
	}
	now := time.Now()
	err := svc.Store.Write(ctx, store.WriteMeta{Actor: "system:dns"}, func(tx store.Tx) error {
		for _, b := range list {
			r, err := tx.Get(ctx, b.zone)
			switch {
			case store.ErrNotFound.Is(err):
				continue
			case err != nil:
				return err
			case r.Deleted():
				continue
			}
			z, err := Zone.Decode(r)
			if err != nil {
				return err
			}
			st := z.Status
			waited := waiting(z)
			if st.ObservedGeneration == 0 || (!waited && slices.Equal(st.Nameservers, b.nameservers) && sameGlue(st.Glue, b.glue) &&
				st.TTL == b.file.TTL && st.Records == b.records) {
				continue
			}
			st.Nameservers, st.Glue, st.TTL, st.Records = b.nameservers, b.glue, b.file.TTL, b.records
			if waited {
				st.Phase, st.Message, st.Code, st.Params = store.PhaseReady, "", "", nil
				st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionTrue, Reason: "Published", ObservedGeneration: z.Generation}, now)
			}
			raw, err := json.Marshal(st)
			if err != nil {
				return err
			}
			if err := tx.UpdateStatus(ctx, b.zone, raw); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil && svc.Log != nil {
		svc.Log.Warn("reporting what zones' files were published with", "error", err)
	}
}

// republishElsewhere has the primary zones placed on other servers than
// server published again, by reconciles on their servers, each server's
// together, for a change that reaches every zone. A reconcile that carries
// out nothing new, as the resync's, leaves them to their own resync.
func (m *Module) republishElsewhere(ctx context.Context, rd store.Reader, server store.ID, changed bool, reason string) error {
	if !changed {
		return nil
	}
	zones, err := allZones(ctx, rd)
	if err != nil {
		return err
	}
	var elsewhere []*store.Object[ZoneSpec, ZoneStatus]
	for _, z := range zones {
		if z.Server != server && z.Spec.mode() == ModePrimary {
			elsewhere = append(elsewhere, z)
		}
	}
	m.republishZones(ctx, elsewhere, reason)
	return nil
}

func (m *Module) publishStep(b *built) agent.Step {
	in := PublishZoneInput{Zone: b.file.Name, Content: string(b.file.Render()), Owner: b.zone}
	m.ledger.expect(in, b.stamps)
	return PublishZone.Titled("Publish "+b.file.Name, in)
}

// zoneReconciler keeps a zone served: its file, Knot DNS's configuration
// and the services, or the records at an outside DNS service.
type zoneReconciler struct{ m *Module }

func (zoneReconciler) Kind() string { return Zone.Name() }

// Concurrency is one: every zone of a server shares Knot DNS's
// configuration.
func (zoneReconciler) Concurrency() int { return 1 }

func (r zoneReconciler) Plan(ctx context.Context, req reconcile.Request) (reconcile.Plan, error) {
	z, err := Zone.Decode(req.Resource)
	if err != nil {
		return reconcile.Plan{}, err
	}
	if z.Spec.mode() == ModeExternal {
		return r.m.externalZonePlan(ctx, req.Read, z)
	}
	env, err := r.m.environment(ctx, req.Read, req.Facts)
	if err != nil {
		return reconcile.Plan{}, err
	}
	if z.Deleted() {
		return r.m.serverPlan(ctx, req, z.Server, env, nil,
			[]agent.Step{RemoveZone.Titled("Remove the file of "+z.Spec.Name, ZoneInput{Zone: z.Spec.Name})})
	}
	b, err := r.m.buildZone(ctx, req.Read, z, env)
	if err != nil {
		return reconcile.Plan{}, err
	}
	plan, err := r.m.serverPlan(ctx, req, z.Server, env, []agent.Step{r.m.publishStep(b)}, nil)
	if err != nil {
		return reconcile.Plan{}, err
	}
	if b.patch != nil {
		plan.Effects = append(plan.Effects, b.patch.Effects(zoneFilePath(z.Spec.Name))...)
	}
	return plan, nil
}

// Apply plans again under the module's write lock; see replan.
func (r zoneReconciler) Apply(ctx context.Context, req reconcile.Request, _ reconcile.Plan, ex reconcile.Executor) (any, error) {
	z, err := Zone.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	st := z.Status
	if waiting(z) {
		if err := r.m.markApplying(ctx, z.ID); err != nil {
			return st, failWith(&st.Status, z.Generation, err)
		}
	}
	plan, done, err := r.m.replan(ctx, req, r.Plan)
	if err != nil {
		r.m.handOn(ctx, req.Read, z)
		return st, failWith(&st.Status, z.Generation, err)
	}
	defer done()
	if err := r.m.applySteps(ctx, z.Generation, plan, ex, &st.Status); err != nil {
		r.m.handOn(ctx, req.Read, z)
		return st, err
	}
	// Knot DNS's configuration now names every zone of the server, so the
	// zones there that wait to be published again go out with this one.
	r.m.publishWaiting(ctx, req, ex, z.Server, z.ID)
	if z.Deleted() {
		r.m.republishParent(ctx, z, "A zone it delegated to, "+z.Spec.Name+", is gone.")
		return st, nil
	}
	if z.Spec.mode() == ModeExternal {
		return r.m.applyExternalZone(ctx, req, z, st)
	}
	env, err := r.m.environment(ctx, req.Read, req.Facts)
	if err != nil {
		return st, err
	}
	b, err := r.m.buildZone(ctx, req.Read, z, env)
	if err != nil {
		return st, err
	}
	// A parent zone served here delegates to the zone with its name
	// servers, so a new zone, or new name servers, change the parent too.
	if z.Status.ObservedGeneration == 0 || !slices.Equal(st.Nameservers, b.nameservers) {
		r.m.republishParent(ctx, z, "A zone it delegates to, "+z.Spec.Name+", is new or has other name servers.")
	}
	st.Records, st.Nameservers, st.Glue, st.File, st.TTL = b.records, b.nameservers, b.glue, zoneFilePath(z.Spec.Name), b.file.TTL
	before := st.DNSSEC
	signed, serial, err := r.m.readKeys(ctx, ex, z, before == nil)
	if err != nil {
		return st, err
	}
	st.DNSSEC = signed
	if serial > 0 {
		st.Serial = serial
	}
	r.m.keysChanged(ctx, z, before, signed)
	return st, nil
}

// MergeStatus implements reconcile.StatusMerger. A zone's reconcile owns
// its status, but republish and republishZones mark a ready zone to be
// published again when something beyond its settings changes, which can
// be while the zone is reconciled, after its file was built without the
// change. Apply has a zone that waits marked as being applied before it
// reads anything (see markApplying), so a zone that waits when its status
// is stored was marked after the reconcile read it: the mark stays, with
// what the reconcile found, and the zone is reconciled again. A reconcile
// that carried nothing out, as while the module is off, returns the status
// it read, which says pending; the mark stays then too, but the zone isn't
// reconciled again for it.
func (zoneReconciler) MergeStatus(_ context.Context, stored *store.Resource, applied json.RawMessage) (json.RawMessage, bool, error) {
	cur, err := Zone.Decode(stored)
	if err != nil {
		return nil, false, err
	}
	if !waiting(cur) {
		return applied, false, nil
	}
	var st ZoneStatus
	if err := json.Unmarshal(applied, &st); err != nil {
		return nil, false, err
	}
	carried := st.Phase != store.PhasePending
	st.Phase, st.Message, st.Code, st.Params = cur.Status.Phase, cur.Status.Message, cur.Status.Code, cur.Status.Params
	out, err := json.Marshal(st)
	return out, carried, err
}

// readKeys asks Knot DNS for a zone's keys and DS records, and the serial
// it serves.
func (m *Module) readKeys(ctx context.Context, ex reconcile.Executor, z *store.Object[ZoneSpec, ZoneStatus], first bool) (*ZoneSigned, uint32, error) {
	results, err := ex.Run(ctx, []agent.Step{ZoneKeys.Step(ZoneKeysInput{Zone: z.Spec.Name, Wait: first && !z.Spec.DNSSEC.Disabled})})
	if err != nil {
		return nil, 0, err
	}
	var out ZoneKeysOutput
	if len(results) == 1 && len(results[0].Output) > 0 {
		if err := json.Unmarshal(results[0].Output, &out); err != nil {
			return nil, 0, err
		}
	}
	now := time.Now().UTC()
	s := &ZoneSigned{Signed: !z.Spec.DNSSEC.Disabled && len(out.Keys) > 0, Keys: out.Keys, DS: out.DS, WaitingDS: out.WaitingDS, CheckedAt: &now}
	s.Waiting = len(out.WaitingDS) > 0
	if s.Signed {
		alg := z.Spec.DNSSEC.Algorithm
		if alg == "" {
			alg = defaultAlgorithm
			if settings, err := settingsOf(ctx, m.store()); err == nil && settings.Algorithm != "" {
				alg = settings.Algorithm
			}
		}
		s.Algorithm = alg
	}
	return s, out.Serial, nil
}

// keysChanged publishes what changed of a zone's keys.
func (m *Module) keysChanged(ctx context.Context, z *store.Object[ZoneSpec, ZoneStatus], before, after *ZoneSigned) {
	if after == nil || !after.Signed {
		return
	}
	data := KeysEvent{Zone: z.Spec.Name, DS: after.DS, WaitingDS: after.WaitingDS}
	if before == nil || !slices.Equal(before.DS, after.DS) {
		m.publish(ctx, z.Meta, EventKeysChanged, EventKeysChanged.Severity, "The DNSSEC keys of "+z.Spec.Name+" changed.", data)
		// A parent zone served here holds the zone's DS records itself.
		m.republishParent(ctx, z, "The DS records of "+z.Spec.Name+", which it delegates to, changed.")
	}
	if after.Waiting && (before == nil || !slices.Equal(before.WaitingDS, after.WaitingDS)) {
		m.publish(ctx, z.Meta, EventDSRequested, EventDSRequested.Severity,
			"A new key-signing key of "+z.Spec.Name+" waits until the parent zone has its DS record; give it to the domain's registrar.", data)
	}
}

// republishParent has the zone this server serves above a zone published
// again, as what it delegates to the zone changed.
func (m *Module) republishParent(ctx context.Context, z *store.Object[ZoneSpec, ZoneStatus], reason string) {
	rd := m.store()
	if rd == nil {
		return
	}
	parent, err := servingZone(ctx, rd, parentZone(z.Spec.Name))
	if err == nil && parent != nil && parent.ID != z.ID && parent.Spec.mode() == ModePrimary {
		m.republish(ctx, parent.ID, reason)
	}
}

// PlanAction runs a zone's actions in Knot DNS.
func (r zoneReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	z, err := Zone.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	if req.Action == "sync" {
		if z.Spec.mode() != ModeExternal {
			return reconcile.ActionPlan{}, ErrNotPrimary.New("zone", z.Spec.Name)
		}
		return reconcile.ActionPlan{Plan: reconcile.Plan{Effects: []system.Effect{syncEffect(z, "")}}}, nil
	}
	if z.Spec.mode() != ModePrimary {
		return reconcile.ActionPlan{}, ErrNotPrimary.New("zone", z.Spec.Name)
	}
	control := map[string]string{
		"sign": ControlSign, "roll_ksk": ControlRollKSK, "roll_zsk": ControlRollZSK, "confirm_ds": ControlKSKSubmitted, "notify": ControlNotify,
	}[req.Action]
	if control == "" {
		return reconcile.ActionPlan{}, fmt.Errorf("dns.zone has no action %q", req.Action)
	}
	if z.Spec.DNSSEC.Disabled && control != ControlNotify {
		return reconcile.ActionPlan{}, ErrUnsigned.New("zone", z.Spec.Name)
	}
	return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: []agent.Step{ZoneControl.Step(ZoneControlInput{Zone: z.Spec.Name, Action: control})}}}, nil
}

// ApplyAction sends an external zone's records again.
func (r zoneReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	if req.Action != "sync" {
		return nil, nil
	}
	z, err := Zone.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	return nil, r.m.pushZone(ctx, req.Read, z)
}

// recordReconciler publishes the file of a record's zone, or sends the
// record's set to the outside DNS service of an external zone.
type recordReconciler struct{ m *Module }

// plannedReader is how a change set being planned is read: it knows which
// resources the change set changed so far.
type plannedReader interface {
	Planned(id store.ID) bool
}

func (recordReconciler) Kind() string { return Record.Name() }

// Concurrency is one: records of one zone share its file.
func (recordReconciler) Concurrency() int { return 1 }

func (r recordReconciler) Plan(ctx context.Context, req reconcile.Request) (reconcile.Plan, error) {
	rec, err := Record.Decode(req.Resource)
	if err != nil {
		return reconcile.Plan{}, err
	}
	z, err := Zone.Get(ctx, req.Read, rec.Spec.Zone)
	switch {
	case err != nil && !store.ErrNotFound.Is(err):
		return reconcile.Plan{}, err
	case err != nil && !rec.Deleted():
		if err := r.m.checkWaitingZone(ctx, rec); err != nil {
			return reconcile.Plan{}, err
		}
		return reconcile.Plan{}, nil
	case err != nil || z.Deleted():
		// Its zone is going, and takes its file or records with it, or is
		// still to come, as when an undo brings both back, and publishes
		// them then.
		return reconcile.Plan{}, nil
	case z.Spec.mode() == ModeExternal:
		return reconcile.Plan{Effects: []system.Effect{syncEffect(z, absoluteName(rec.Spec.Name, z.Spec.Name)+" "+string(rec.Spec.Type))}}, nil
	}
	// A change set that changes the zone before its records, as an import
	// that creates it does, lists publishing the zone's file with the
	// zone's own plan; its records don't list it again, once each, which
	// for thousands of them would be most of what the change set holds.
	if p, ok := req.Read.(plannedReader); ok && p.Planned(z.ID) {
		return reconcile.Plan{}, nil
	}
	// The zone's file is built when the record is applied: a change set of
	// many records, as an import makes, plans each of them on top of the
	// ones before, and building the whole file for each would take time
	// growing with the square of their number.
	return reconcile.Plan{Effects: []system.Effect{
		{Type: system.EffectFile, Action: "write", Target: zoneFilePath(z.Spec.Name)},
		{Type: system.EffectService, Action: "reload", Target: knotUnit, Detail: z.Spec.Name},
	}}, nil
}

// publishFor publishes the file of a record's zone, unless the file last
// published holds the record as it is, as when the first of many records
// changed together published them all. It reports whether it published.
func (m *Module) publishFor(ctx context.Context, req reconcile.Request, ex reconcile.Executor, z *store.Object[ZoneSpec, ZoneStatus], rec *store.Object[RecordSpec, RecordStatus]) (bool, error) {
	if m.ledger.serves(z.Spec.Name, rec) {
		return false, nil
	}
	// The record's steps run on its own server; a zone placed on another
	// is published there by its own reconcile.
	if z.Server != rec.Server {
		m.republish(ctx, z.ID, "Its record "+absoluteName(rec.Spec.Name, z.Spec.Name)+" changed.")
		return false, nil
	}
	m.writing.Lock()
	defer m.writing.Unlock()
	env, err := m.environment(ctx, req.Read, req.Facts)
	if err != nil {
		return false, err
	}
	b, err := m.buildZone(ctx, req.Read, z, env)
	if err != nil {
		return false, err
	}
	step := m.publishStep(b)
	_, err = ex.Run(ctx, []agent.Step{step})
	if in, ok := publishInput(step); ok {
		if err != nil {
			m.ledger.forget(in.Zone)
		} else {
			m.ledger.published(in)
		}
	}
	return err == nil, err
}

func (r recordReconciler) Apply(ctx context.Context, req reconcile.Request, plan reconcile.Plan, ex reconcile.Executor) (any, error) {
	rec, err := Record.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	st := rec.Status
	if err := r.m.applySteps(ctx, rec.Generation, plan, ex, &st.Status); err != nil {
		return st, err
	}
	z, err := Zone.Get(ctx, req.Read, rec.Spec.Zone)
	if err != nil || z.Deleted() {
		if !rec.Deleted() {
			st.Message = "The record waits for its zone, which doesn't exist."
		}
		return st, nil
	}
	st.FQDN = absoluteName(rec.Spec.Name, z.Spec.Name)
	if z.Spec.mode() == ModeExternal {
		published, err := r.m.pushRecord(ctx, req.Read, z, rec)
		if err != nil {
			return st, failWith(&st.Status, rec.Generation, err)
		}
		st.Published = published
		return st, nil
	}
	published, err := r.m.publishFor(ctx, req, ex, z, rec)
	if err != nil {
		return st, failWith(&st.Status, rec.Generation, err)
	}
	if rec.Spec.Type == TypeALIAS && !rec.Deleted() {
		r.m.flatten(ctx, z, rec, &st)
	}
	// Only a reconcile that published the zone's file has news of it.
	if published {
		r.m.recount(ctx, req.Read, ex, z)
	}
	return st, nil
}

// recount keeps what a zone's status says of its records current once one
// of them changed: how many there are, and the serial Knot DNS serves.
func (m *Module) recount(ctx context.Context, rd store.Reader, ex reconcile.Executor, z *store.Object[ZoneSpec, ZoneStatus]) {
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return
	}
	recs, err := zoneRecords(ctx, rd, z.ID)
	if err != nil {
		return
	}
	var serial uint32
	if z.Spec.mode() == ModePrimary {
		if results, err := ex.Run(ctx, []agent.Step{ZoneKeys.Step(ZoneKeysInput{Zone: z.Spec.Name})}); err == nil && len(results) == 1 {
			var out ZoneKeysOutput
			if json.Unmarshal(results[0].Output, &out) == nil {
				serial = out.Serial
			}
		}
	}
	_ = svc.Store.Write(ctx, store.WriteMeta{Actor: "system:dns"}, func(tx store.Tx) error {
		r, err := tx.Get(ctx, z.ID)
		if err != nil || r.Deleted() {
			return err
		}
		cur, err := Zone.Decode(r)
		if err != nil {
			return err
		}
		cur.Status.Records = len(recs)
		if serial > 0 {
			cur.Status.Serial = serial
		}
		raw, err := json.Marshal(cur.Status)
		if err != nil {
			return err
		}
		return tx.UpdateStatus(ctx, z.ID, raw)
	})
}

// nameserversReconciler publishes the zones that name a set of name
// servers again, with its names and addresses.
type nameserversReconciler struct{ m *Module }

func (nameserversReconciler) Kind() string { return Nameservers.Name() }

func (r nameserversReconciler) Plan(ctx context.Context, req reconcile.Request) (reconcile.Plan, error) {
	plan, _, err := r.plan(ctx, req)
	return plan, err
}

// plan publishes every zone of the set's server again, and returns what
// each zone's file was built from.
func (r nameserversReconciler) plan(ctx context.Context, req reconcile.Request) (reconcile.Plan, []*built, error) {
	env, err := r.m.environment(ctx, req.Read, req.Facts)
	if err != nil {
		return reconcile.Plan{}, nil, err
	}
	p, err := r.m.publishAll(ctx, req.Read, req.Resource.Server, env)
	return reconcile.Plan{Steps: p.steps, Effects: p.effects}, p.built, err
}

// Apply plans again under the module's write lock; see replan. The zones
// published again report their new name servers and host records at once.
func (r nameserversReconciler) Apply(ctx context.Context, req reconcile.Request, _ reconcile.Plan, ex reconcile.Executor) (any, error) {
	obj, err := Nameservers.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	st := obj.Status
	plan, builds, done, err := r.m.replanBuilt(ctx, req, r.plan)
	if err != nil {
		return st, err
	}
	defer done()
	if err := r.m.applySteps(ctx, obj.Generation, plan, ex, &st.Status); err != nil {
		return st, err
	}
	r.m.rebuilt(ctx, builds)
	changed := changing(obj.Status.Status, obj.Generation, obj.Deleted())
	if err := r.m.republishElsewhere(ctx, req.Read, req.Resource.Server, changed, "The name servers it names changed."); err != nil || obj.Deleted() {
		return st, err
	}
	env, err := r.m.environment(ctx, req.Read, req.Facts)
	if err != nil {
		return st, err
	}
	st.Hosts = nil
	defaults := env.nameserverAddresses()
	for _, h := range obj.Spec.Hosts {
		addrs := h.Addresses
		if len(addrs) == 0 {
			addrs = defaults
		}
		st.Hosts = append(st.Hosts, GlueHost{Name: h.Name, Addresses: addrs})
	}
	zones, err := allZones(ctx, req.Read)
	if err != nil {
		return st, err
	}
	// The zones that name them: those without names of their own, unless
	// their reseller has its own names for the name servers.
	lookup := newNSLookup(req.Read)
	st.Zones = 0
	for _, z := range zones {
		if z.Spec.mode() != ModePrimary || len(z.Spec.Nameservers) > 0 {
			continue
		}
		if r := lookup.resellerOf(ctx, z.Scope); r != "" {
			vanity, err := lookup.vanityOf(ctx, r)
			if err != nil {
				return st, err
			}
			if len(vanity) > 0 {
				continue
			}
		}
		st.Zones++
	}
	return st, nil
}

// secondaryReconciler configures Knot DNS for a secondary: on this server
// for an outside one, and on the cluster server a cluster secondary is
// placed on.
type secondaryReconciler struct{ m *Module }

func (secondaryReconciler) Kind() string { return Secondary.Name() }

func (secondaryReconciler) Concurrency() int { return 1 }

func (r secondaryReconciler) Plan(ctx context.Context, req reconcile.Request) (reconcile.Plan, error) {
	plan, _, err := r.plan(ctx, req)
	return plan, err
}

// plan configures Knot DNS on the secondary's server, publishing the
// zones there again for an outside secondary, whose names join the NS
// records of the zones it copies, and returns what each zone's file was
// built from.
func (r secondaryReconciler) plan(ctx context.Context, req reconcile.Request) (reconcile.Plan, []*built, error) {
	env, err := r.m.environment(ctx, req.Read, req.Facts)
	if err != nil {
		return reconcile.Plan{}, nil, err
	}
	server := req.Resource.Server
	var p publishing
	if server == "" {
		if p, err = r.m.publishAll(ctx, req.Read, "", env); err != nil {
			return reconcile.Plan{}, nil, err
		}
	}
	plan, err := r.m.serverPlan(ctx, req, server, env, p.steps, nil)
	plan.Effects = append(plan.Effects, p.effects...)
	return plan, p.built, err
}

// Apply plans again under the module's write lock; see replan. The zones
// published again report their new name servers at once.
func (r secondaryReconciler) Apply(ctx context.Context, req reconcile.Request, _ reconcile.Plan, ex reconcile.Executor) (any, error) {
	obj, err := Secondary.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	st := obj.Status
	plan, builds, done, err := r.m.replanBuilt(ctx, req, r.plan)
	if err != nil {
		return st, err
	}
	defer done()
	if err := r.m.applySteps(ctx, obj.Generation, plan, ex, &st.Status); err != nil {
		return st, err
	}
	r.m.rebuilt(ctx, builds)
	// The zones' own servers tell the secondary about them, and those it
	// stopped copying name it no longer.
	changed := changing(obj.Status.Status, obj.Generation, obj.Deleted())
	if err := r.m.republishElsewhere(ctx, req.Read, req.Resource.Server, changed, "Its secondaries changed, which its server tells them about."); err != nil {
		return st, err
	}
	zones, err := allZones(ctx, req.Read)
	if err != nil {
		return st, err
	}
	st.Zones = 0
	for _, z := range zones {
		if z.Spec.mode() == ModePrimary && (len(obj.Spec.Zones) == 0 || slices.Contains(obj.Spec.Zones, z.ID)) {
			st.Zones++
		}
	}
	return st, nil
}

// connectionReconciler checks a connection to an outside DNS service.
type connectionReconciler struct{ m *Module }

func (connectionReconciler) Kind() string { return Connection.Name() }

func (connectionReconciler) Plan(ctx context.Context, req reconcile.Request) (reconcile.Plan, error) {
	return reconcile.Plan{}, nil
}

func (r connectionReconciler) Apply(ctx context.Context, req reconcile.Request, plan reconcile.Plan, ex reconcile.Executor) (any, error) {
	obj, err := Connection.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	st := obj.Status
	if err := r.m.applySteps(ctx, obj.Generation, plan, ex, &st.Status); err != nil || obj.Deleted() {
		return st, err
	}
	zones, err := r.m.providerZones(ctx, req.Read, obj)
	if err != nil {
		return st, failWith(&st.Status, obj.Generation, err)
	}
	st.Zones = zones
	return st, nil
}

func (connectionReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	return reconcile.ActionPlan{}, nil
}

// ApplyAction checks the connection.
func (r connectionReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	obj, err := Connection.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	zones, err := r.m.providerZones(ctx, req.Read, obj)
	if err != nil {
		return nil, err
	}
	if zones == nil {
		zones = []string{}
	}
	return CheckOutput{Zones: zones}, nil
}

// settingsReconciler applies the server's DNS settings to every zone and
// to the local resolver.
type settingsReconciler struct{ m *Module }

func (settingsReconciler) Kind() string { return Settings.Name() }

func (settingsReconciler) Concurrency() int { return 1 }

func (r settingsReconciler) Plan(ctx context.Context, req reconcile.Request) (reconcile.Plan, error) {
	plan, _, err := r.plan(ctx, req)
	return plan, err
}

// plan publishes every zone of this server again with the settings, and
// returns what each zone's file was built from.
func (r settingsReconciler) plan(ctx context.Context, req reconcile.Request) (reconcile.Plan, []*built, error) {
	env, err := r.m.environment(ctx, req.Read, req.Facts)
	if err != nil {
		return reconcile.Plan{}, nil, err
	}
	p, err := r.m.publishAll(ctx, req.Read, "", env)
	if err != nil {
		return reconcile.Plan{}, nil, err
	}
	plan, err := r.m.serverPlan(ctx, req, "", env, p.steps, nil)
	plan.Effects = append(plan.Effects, p.effects...)
	return plan, p.built, err
}

// Apply plans again under the module's write lock; see replan. The zones
// published again report the TTL their records take at once.
func (r settingsReconciler) Apply(ctx context.Context, req reconcile.Request, _ reconcile.Plan, ex reconcile.Executor) (any, error) {
	obj, err := Settings.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	st := obj.Status
	plan, builds, done, err := r.m.replanBuilt(ctx, req, r.plan)
	if err != nil {
		return st, err
	}
	defer done()
	if err := r.m.applySteps(ctx, obj.Generation, plan, ex, &st.Status); err != nil {
		return st, err
	}
	r.m.rebuilt(ctx, builds)
	changed := changing(obj.Status.Status, obj.Generation, obj.Deleted())
	if err := r.m.republishElsewhere(ctx, req.Read, "", changed, "The server's DNS settings changed."); err != nil || obj.Deleted() {
		return st, err
	}
	env, err := r.m.environment(ctx, req.Read, req.Facts)
	if err != nil {
		return st, err
	}
	zones, err := r.m.serving(ctx, req.Read, "")
	switch {
	case err != nil:
		return st, err
	case !env.resolverRuns() || !zones:
		st.Resolver = "off"
	case env.settings.Resolver.KeepSystem:
		st.Resolver = "running"
	default:
		st.Resolver = "server"
	}
	return st, nil
}

// serving reports whether a server serves any zone of its own.
func (m *Module) serving(ctx context.Context, rd store.Reader, server store.ID) (bool, error) {
	zones, err := allZones(ctx, rd)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(zones, func(z *store.Object[ZoneSpec, ZoneStatus]) bool {
		return z.Server == server && z.Spec.mode() == ModePrimary
	}), nil
}

// failWith marks a status failed with what went wrong.
func failWith(st *store.Status, generation int64, err error) error {
	e := i18n.From(err)
	st.Phase, st.Message, st.Code, st.Params = store.PhaseFailed, e.Message, e.Code, e.Params
	st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionFalse, Reason: "ApplyFailed", Message: e.Message, Code: e.Code, Params: e.Params, ObservedGeneration: generation}, time.Now())
	return err
}

// checkWaitingZone lets a record wait for a zone that doesn't exist only
// when the zone was its owner's, as when undoing the zone's deletion
// brings the record back first. Otherwise an account could put records
// under another's deleted zone, and they would come back with it, or
// keep the undo from being taken.
func (m *Module) checkWaitingZone(ctx context.Context, rec *store.Object[RecordSpec, RecordStatus]) error {
	missing := i18n.Invalid(i18n.Field("spec.zone", ErrZoneMissing, "zone", string(rec.Spec.Zone)))
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return missing
	}
	history, err := svc.Store.History(ctx, rec.Spec.Zone)
	switch {
	case store.ErrNotFound.Is(err) || (err == nil && len(history) == 0):
		return missing
	case err != nil:
		return err
	}
	last := history[len(history)-1]
	if !last.Deleted || (last.Kind != "" && last.Kind != Zone.Name()) || last.Scope != rec.Scope {
		return missing
	}
	return nil
}
