package home

import (
	"context"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// How often the module looks at what it watches while it is on.
const (
	upsEvery   = 15 * time.Second
	vpnEvery   = time.Minute
	meshEvery  = 2 * time.Minute
	namesEvery = 30 * time.Second
	firstLook  = 5 * time.Second
	sweepEvery = 24 * time.Hour
	// connectedFor is how recent a peer's handshake is while it is
	// connected; WireGuard repeats one every two minutes while traffic
	// flows.
	connectedFor = 3 * time.Minute
)

// observe reads the UPSes, the VPNs' peers, the mesh network, the sensors
// and the public address, each as often as it needs, and removes the
// secrets of clients long gone, until ctx ends.
func (m *Module) observe(ctx context.Context) {
	next := map[string]time.Time{}
	start := time.Now().Add(firstLook)
	for _, task := range []string{"ups", "vpn", "mesh", "sensors", "names", "sweep"} {
		next[task] = start
	}
	timer := time.NewTimer(firstLook)
	defer timer.Stop()
	wake := m.namesWake()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-wake:
			next["names"] = time.Now()
		}
		now := time.Now()
		every := map[string]time.Duration{
			"ups": upsEvery, "vpn": vpnEvery, "mesh": meshEvery, "sensors": m.sensorPeriod(ctx), "names": namesEvery,
			"sweep": sweepEvery,
		}
		for task, at := range next {
			if now.Before(at) {
				continue
			}
			m.runTask(ctx, task, now.UTC())
			next[task] = now.Add(every[task])
		}
		soonest := now.Add(time.Hour)
		for _, at := range next {
			if at.Before(soonest) {
				soonest = at
			}
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(max(time.Until(soonest), time.Second))
	}
}

// runTask runs one kind of background work, logging what failed.
func (m *Module) runTask(ctx context.Context, task string, now time.Time) {
	svc := m.services()
	if svc == nil {
		return
	}
	var err error
	switch task {
	case "ups":
		err = m.watchUPS(ctx, now)
	case "vpn":
		err = m.watchPeers(ctx, now)
	case "mesh":
		err = m.watchMesh(ctx, now)
	case "sensors":
		err = m.watchSensors(ctx, now)
	case "names":
		err = m.watchNames(ctx, now)
	case "sweep":
		err = m.keepMadeSecrets(ctx, now)
	}
	if err != nil && ctx.Err() == nil && svc.Log != nil {
		svc.Log.Warn("watching home extras", "task", task, "error", err)
	}
}

// actor is who the module's background work acts as.
func actor() *auth.Actor { return auth.System("home extras") }

// watchUPS turns the events NUT reported into the module's events and
// reads every UPS's status.
func (m *Module) watchUPS(ctx context.Context, now time.Time) error {
	svc := m.services()
	upses, err := listAll(ctx, svc.Store, UPS, nil)
	if err != nil || len(upses) == 0 {
		return err
	}
	byName := map[string]*store.Object[UPSSpec, UPSStatus]{}
	for _, u := range upses {
		byName[u.Spec.Name] = u
	}
	taken, err := TakeUPSEvents.Call(ctx, svc.Agent, NoInput{}, agent.CallOptions{})
	if err != nil {
		return err
	}
	for _, ev := range taken.Events {
		u, ok := byName[ev.UPS]
		if !ok {
			continue
		}
		m.upsEvent(ctx, u, ev)
	}
	c, err := m.nutConfig(ctx, svc.Store, svc.Secrets)
	if err != nil {
		return err
	}
	for _, u := range upses {
		if u.Status.Phase != store.PhaseReady {
			continue
		}
		target := localTarget(u.Spec.Name)
		for _, r := range c.Remote {
			if r.Name == u.Spec.Name {
				target = remoteTarget(r)
			}
		}
		reading, err := ReadUPS.Call(ctx, svc.Agent, UPSTargetInput{Target: target}, agent.CallOptions{Owner: u.ID})
		if err != nil {
			return err
		}
		if err := m.recordReading(ctx, u, reading, now); err != nil {
			return err
		}
	}
	return nil
}

// recordReading keeps what a UPS said in its status.
func (m *Module) recordReading(ctx context.Context, u *store.Object[UPSSpec, UPSStatus], reading UPSReading, now time.Time) error {
	return m.updateStatus(ctx, u.ID, func(r *store.Resource) error {
		o, err := UPS.Decode(r)
		if err != nil {
			return err
		}
		st := &o.Status
		st.CheckedAt, st.Reachable = now, reading.Reachable
		if reading.Reachable {
			s := reading.Status
			st.Flags, st.Manufacturer, st.Model, st.SerialNumber = s.Flags, s.Manufacturer, s.Model, s.Serial
			wasOn := st.OnBattery
			st.OnBattery, st.LowBattery, st.ReplaceBattery = s.OnBattery(), s.LowBattery(), s.Has("RB")
			st.Charge, st.Runtime, st.LoadPercent = s.BatteryCharge, s.BatteryRuntime, s.Load
			st.InputVoltage, st.OutputVoltage, st.NominalPower = s.InputVoltage, s.OutputVoltage, s.NominalPower
			switch {
			case st.OnBattery && !wasOn:
				st.PowerLostAt = now
			case !st.OnBattery:
				st.PowerLostAt = time.Time{}
			}
		}
		st.ShutdownAt = time.Time{}
		if st.OnBattery && u.Spec.ShutdownAfter > 0 && u.Spec.Load != "other" && !st.PowerLostAt.IsZero() {
			st.ShutdownAt = st.PowerLostAt.Add(time.Duration(u.Spec.ShutdownAfter) * time.Second)
		}
		return encodeStatus(r, o.Status)
	})
}

// upsEvent turns one of NUT's events into the module's event, runs the
// observe hooks of home.ups.event and keeps it in the UPS's status.
func (m *Module) upsEvent(ctx context.Context, u *store.Object[UPSSpec, UPSStatus], ev UPSEvent) {
	svc := m.services()
	typ, ok := upsEventTypes[ev.Event]
	if !ok {
		return
	}
	data := UPSEventData{UPS: u.Spec.Name, Event: ev.Event, Charge: u.Status.Charge, Runtime: u.Status.Runtime}
	var info events.Type
	for _, t := range m.Events() {
		if t.Name == typ {
			info = t
		}
	}
	publish(ctx, svc, events.Event{
		Type: typ, Time: ev.Time, Severity: info.Severity, Subject: u.ID, Kind: UPS.Name(), Scope: u.Scope, Actor: actor(),
		Message: upsMessage(u.Spec.Name, ev.Event),
	}, data)
	if svc.Hooks != nil {
		svc.Hooks.Notify(ctx, PointUPSEvent, actor(), data)
	}
	_ = m.updateStatus(ctx, u.ID, func(r *store.Resource) error {
		o, err := UPS.Decode(r)
		if err != nil {
			return err
		}
		if ev.Time.Before(o.Status.LastEventAt) {
			return nil
		}
		o.Status.LastEvent, o.Status.LastEventAt = ev.Event, ev.Time
		switch ev.Event {
		case "onbatt":
			o.Status.OnBattery = true
			if o.Status.PowerLostAt.IsZero() {
				o.Status.PowerLostAt = ev.Time
			}
		case "online":
			o.Status.OnBattery, o.Status.PowerLostAt, o.Status.ShutdownAt = false, time.Time{}, time.Time{}
		case "lowbatt":
			o.Status.LowBattery = true
		case "replbatt":
			o.Status.ReplaceBattery = true
		}
		return encodeStatus(r, o.Status)
	})
}

// upsMessage says in English what an event means.
func upsMessage(ups, event string) string {
	switch event {
	case "onbatt":
		return "The power went out: " + ups + " runs on its battery."
	case "online":
		return "The power is back: " + ups + " runs on line power again."
	case "lowbatt":
		return ups + "'s battery is low."
	case "fsd":
		return "The shutdown of " + ups + " was raised; the machines it powers shut down."
	case "shutdown":
		return "The server shuts down for " + ups + "."
	case "deadline":
		return "The power stayed out as long as " + ups + "'s settings allow, so the server shuts down."
	case "commbad", "nocomm":
		return "NUT lost the connection to " + ups + "."
	case "commok":
		return "NUT reaches " + ups + " again."
	case "replbatt":
		return ups + " asks for its battery to be replaced."
	}
	return ups + " reported " + event + "."
}

// watchPeers reads every VPN's peers: when they last connected, from where
// and how much they sent.
func (m *Module) watchPeers(ctx context.Context, now time.Time) error {
	svc := m.services()
	vpns, err := listAll(ctx, svc.Store, VPN, nil)
	if err != nil {
		return err
	}
	for _, v := range vpns {
		if v.Status.Phase != store.PhaseReady {
			continue
		}
		state, err := ReadWireGuard.Call(ctx, svc.Agent, InterfaceInput{Interface: v.Spec.Interface}, agent.CallOptions{Owner: v.ID})
		if err != nil {
			return err
		}
		byKey := map[string]WireGuardPeerState{}
		for _, p := range state.Peers {
			byKey[p.PublicKey] = p
		}
		peers, err := listAll(ctx, svc.Store, VPNPeer, map[string]string{"vpn": string(v.ID)})
		if err != nil {
			return err
		}
		connected := 0
		for _, p := range peers {
			seen, ok := byKey[p.Spec.PublicKey]
			on := ok && !seen.LastHandshake.IsZero() && now.Sub(seen.LastHandshake) < connectedFor
			if on {
				connected++
			}
			was := p.Status.Connected
			if err := m.updateStatus(ctx, p.ID, func(r *store.Resource) error {
				o, err := VPNPeer.Decode(r)
				if err != nil {
					return err
				}
				o.Status.CheckedAt, o.Status.Connected = now, on
				if ok {
					o.Status.Endpoint, o.Status.LastHandshake = seen.Endpoint, seen.LastHandshake
					o.Status.ReceivedBytes, o.Status.SentBytes = seen.ReceivedBytes, seen.SentBytes
				}
				return encodeStatus(r, o.Status)
			}); err != nil {
				return err
			}
			if on != was {
				typ, msg := EventPeerConnected, p.Spec.Name+" connected to "+v.Spec.Interface+"."
				if !on {
					typ, msg = EventPeerGone, p.Spec.Name+" hasn't been heard from on "+v.Spec.Interface+" for a while."
				}
				publish(ctx, svc, events.Event{Type: typ, Subject: p.ID, Kind: VPNPeer.Name(), Scope: p.Scope, Actor: actor(), Message: msg},
					PeerData{Peer: p.Spec.Name, VPN: v.Spec.Interface, Endpoint: seen.Endpoint})
			}
		}
		if err := m.updateStatus(ctx, v.ID, func(r *store.Resource) error {
			o, err := VPN.Decode(r)
			if err != nil {
				return err
			}
			o.Status.CheckedAt, o.Status.Up, o.Status.Peers, o.Status.Connected = now, state.Up, len(peers), connected
			return encodeStatus(r, o.Status)
		}); err != nil {
			return err
		}
	}
	return nil
}

// watchMesh counts the mesh network's devices and keeps each user's.
func (m *Module) watchMesh(ctx context.Context, now time.Time) error {
	svc := m.services()
	mesh, err := theMesh(ctx, svc.Store)
	if err != nil || mesh == nil || mesh.Status.Phase != store.PhaseReady {
		return err
	}
	nodes, err := ListMeshNodes.Call(ctx, svc.Agent, NoInput{}, agent.CallOptions{Owner: mesh.ID})
	if err != nil {
		return err
	}
	online := 0
	perUser := map[string]int{}
	for _, n := range nodes.Nodes {
		if n.Online {
			online++
		}
		perUser[n.User]++
	}
	if err := m.updateStatus(ctx, mesh.ID, func(r *store.Resource) error {
		o, err := Mesh.Decode(r)
		if err != nil {
			return err
		}
		o.Status.CheckedAt, o.Status.Nodes, o.Status.Online, o.Status.Users = now, len(nodes.Nodes), online, len(nodes.Users)
		return encodeStatus(r, o.Status)
	}); err != nil {
		return err
	}
	users, err := listAll(ctx, svc.Store, MeshUser, nil)
	if err != nil {
		return err
	}
	for _, u := range users {
		count := perUser[u.Spec.Name]
		if u.Status.Nodes == count {
			continue
		}
		if err := m.updateStatus(ctx, u.ID, func(r *store.Resource) error {
			o, err := MeshUser.Decode(r)
			if err != nil {
				return err
			}
			o.Status.Nodes = count
			return encodeStatus(r, o.Status)
		}); err != nil {
			return err
		}
	}
	return nil
}

// sensorCache keeps the latest sensor readings for the API and metrics.
type sensorCache struct {
	mu   sync.Mutex
	last SensorReadings
	at   time.Time
}

func (c *sensorCache) set(r SensorReadings, at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.last, c.at = r, at
}

func (c *sensorCache) get() SensorReadings {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.last
}

// sensorPeriod is how often the sensors are read.
func (m *Module) sensorPeriod(ctx context.Context) time.Duration {
	svc := m.services()
	if svc == nil {
		return defaultSensorPeriod * time.Second
	}
	all, err := listAll(ctx, svc.Store, Sensors, nil)
	if err != nil || len(all) == 0 || all[0].Spec.Interval == 0 {
		return defaultSensorPeriod * time.Second
	}
	return time.Duration(all[0].Spec.Interval) * time.Second
}

// watchSensors reads the sensors once they are set up, and raises and
// clears alerts as readings cross their limits.
func (m *Module) watchSensors(ctx context.Context, now time.Time) error {
	svc := m.services()
	all, err := listAll(ctx, svc.Store, Sensors, nil)
	if err != nil || len(all) == 0 || all[0].Status.Phase != store.PhaseReady {
		return err
	}
	settings := all[0]
	readings, err := ReadSensors.Call(ctx, svc.Agent, NoInput{}, agent.CallOptions{Owner: settings.ID})
	if err != nil {
		return err
	}
	m.readings.set(readings, now)
	alerting := sensorAlerts(settings.Spec, readings.Readings, settings.Status.Alerting, now)
	was := map[string]SensorState{}
	for _, a := range settings.Status.Alerting {
		was[a.Chip+"\x00"+a.Label] = a
	}
	is := map[string]bool{}
	for _, a := range alerting {
		key := a.Chip + "\x00" + a.Label
		is[key] = true
		if _, ok := was[key]; !ok {
			publish(ctx, svc, events.Event{
				Type: EventSensorAlert, Severity: events.SeverityWarning, Subject: settings.ID, Kind: Sensors.Name(), Scope: settings.Scope, Actor: actor(),
				Message: a.Label + " on " + a.Chip + " went past its limit.",
			}, SensorData{Chip: a.Chip, Label: a.Label, Type: string(a.Type), Value: a.Value, Limit: a.Limit})
		}
	}
	for key, a := range was {
		if !is[key] {
			publish(ctx, svc, events.Event{
				Type: EventSensorCleared, Severity: events.SeverityNotice, Subject: settings.ID, Kind: Sensors.Name(), Scope: settings.Scope, Actor: actor(),
				Message: a.Label + " on " + a.Chip + " is back within its limits.",
			}, SensorData{Chip: a.Chip, Label: a.Label, Type: string(a.Type), Value: a.Value, Limit: a.Limit})
		}
	}
	return m.updateStatus(ctx, settings.ID, func(r *store.Resource) error {
		o, err := Sensors.Decode(r)
		if err != nil {
			return err
		}
		o.Status.CheckedAt, o.Status.Installed, o.Status.Sensors, o.Status.Alerting = now, readings.Installed, len(readings.Readings), alerting
		return encodeStatus(r, o.Status)
	})
}

// sensorAlerts are the sensors past a limit: one of the settings', or the
// critical limit or alarm the chip reports. A sensor that stays past its
// limit keeps the time it first went past it.
func sensorAlerts(spec SensorsSpec, readings []system.SensorReading, before []SensorState, now time.Time) []SensorState {
	since := map[string]time.Time{}
	for _, a := range before {
		since[a.Chip+"\x00"+a.Label] = a.Since
	}
	limits := map[string]SensorAlert{}
	for _, a := range spec.Alerts {
		limits[a.Chip+"\x00"+a.Label] = a
	}
	out := []SensorState{}
	for _, r := range readings {
		key := r.Chip + "\x00" + r.Label
		limit, past := 0.0, false
		if a, ok := limits[key]; ok {
			switch {
			case a.Above != nil && r.Value > *a.Above:
				limit, past = *a.Above, true
			case a.Below != nil && r.Value < *a.Below:
				limit, past = *a.Below, true
			}
		}
		if !past && r.Critical != nil && r.Value >= *r.Critical && r.Type == system.SensorTemperature {
			limit, past = *r.Critical, true
		}
		if !past && r.Alarm {
			limit, past = r.Value, true
		}
		if !past {
			continue
		}
		s := SensorState{Chip: r.Chip, Label: r.Label, Type: r.Type, Value: r.Value, Limit: limit, Since: now}
		if t, ok := since[key]; ok {
			s.Since = t
		}
		out = append(out, s)
	}
	return out
}

// namesWake returns the channel that has the names checked at once.
func (m *Module) namesWake() chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.wakeNamesCh == nil {
		m.wakeNamesCh = make(chan struct{}, 1)
	}
	return m.wakeNamesCh
}

// wakeNames has the background work check names now, as when one was
// added.
func (m *Module) wakeNames(store.ID) {
	select {
	case m.namesWake() <- struct{}{}:
	default:
	}
}

// watchNames checks the names whose check is due.
func (m *Module) watchNames(ctx context.Context, now time.Time) error {
	svc := m.services()
	names, err := listAll(ctx, svc.Store, DynamicDNS, nil)
	if err != nil {
		return err
	}
	for _, n := range names {
		due := n.Status.CheckedAt.IsZero() || now.Sub(n.Status.CheckedAt) >= time.Duration(n.Spec.Interval)*time.Minute
		if !due || n.Status.Phase == store.PhasePending {
			continue
		}
		if _, err := m.checkName(ctx, n.ID); err != nil && svc.Log != nil {
			svc.Log.Warn("keeping a dynamic DNS name current", "name", n.Spec.Name, "error", err)
		}
	}
	return nil
}
