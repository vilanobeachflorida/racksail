package home

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// monitoring is the module's monitoring.targets: NUT, the VPNs and
// Headscale as they run, and the readings of the UPSes, the VPNs' peers,
// the mesh network and the sensors.
type monitoring struct{ m *Module }

func (p *monitoring) Targets(ctx context.Context, rd store.Reader) ([]capabilities.MonitoringTarget, error) {
	var out []capabilities.MonitoringTarget
	upses, err := listAll(ctx, rd, UPS, nil)
	if err != nil {
		return nil, err
	}
	for _, u := range upses {
		units := []string{nutMonitorUnit}
		if u.Spec.Connection != "network" {
			units = []string{"nut-driver@" + u.Spec.Name + ".service", nutServerUnit, nutMonitorUnit}
		}
		t := capabilities.MonitoringTarget{Name: "UPS " + u.Spec.Name, Resource: u.ID, Kind: UPS.Name(), Scope: u.Scope, Units: units}
		for _, unit := range units {
			t.Checks = append(t.Checks, reconcile.HealthCheck{Name: strings.TrimSuffix(unit, ".service"), Type: reconcile.CheckUnit, Target: unit})
		}
		out = append(out, t)
	}
	vpns, err := listAll(ctx, rd, VPN, nil)
	if err != nil {
		return nil, err
	}
	for _, v := range vpns {
		out = append(out, capabilities.MonitoringTarget{
			Name: "VPN " + v.Spec.Interface, Resource: v.ID, Kind: VPN.Name(), Scope: v.Scope, Units: []string{"systemd-networkd.service"},
			Checks: []reconcile.HealthCheck{{Name: "systemd-networkd", Type: reconcile.CheckUnit, Target: "systemd-networkd.service"}},
		})
	}
	if mesh, err := theMesh(ctx, rd); err != nil {
		return nil, err
	} else if mesh != nil {
		out = append(out, capabilities.MonitoringTarget{
			Name: "Headscale", Resource: mesh.ID, Kind: Mesh.Name(), Scope: mesh.Scope, Units: []string{headscaleUnit},
			Checks: []reconcile.HealthCheck{{Name: "Headscale", Type: reconcile.CheckUnit, Target: headscaleUnit}},
		})
	}
	return out, nil
}

// sensorMetrics are the metric of each type of sensor, with its unit.
var sensorMetrics = map[system.SensorType]struct{ name, help string }{
	system.SensorTemperature: {"racksail_home_sensor_temperature_celsius", "A temperature sensor's reading, in degrees Celsius."},
	system.SensorFan:         {"racksail_home_sensor_fan_rpm", "A fan's speed, in revolutions per minute."},
	system.SensorVoltage:     {"racksail_home_sensor_voltage_volts", "A voltage sensor's reading, in volts."},
	system.SensorPower:       {"racksail_home_sensor_power_watts", "A power sensor's reading, in watts."},
	system.SensorCurrent:     {"racksail_home_sensor_current_amperes", "A current sensor's reading, in amperes."},
	system.SensorEnergy:      {"racksail_home_sensor_energy_joules", "An energy meter's reading, in joules."},
	system.SensorHumidity:    {"racksail_home_sensor_humidity_percent", "A humidity sensor's reading, in percent."},
}

func (p *monitoring) Collect(ctx context.Context) ([]capabilities.MetricSample, error) {
	svc := p.m.services()
	if svc == nil {
		return nil, nil
	}
	var out []capabilities.MetricSample
	gauge := func(name, help string, labels map[string]string, value float64, resource store.ID) {
		out = append(out, capabilities.MetricSample{Name: name, Help: help, Labels: labels, Value: value, Resource: resource})
	}
	upses, err := listAll(ctx, svc.Store, UPS, nil)
	if err != nil {
		return nil, err
	}
	for _, u := range upses {
		l := map[string]string{"ups": u.Spec.Name}
		gauge("racksail_home_ups_on_battery", "Whether the UPS runs on its battery.", l, boolValue(u.Status.OnBattery), u.ID)
		gauge("racksail_home_ups_reachable", "Whether the UPS answered the last time it was read.", l, boolValue(u.Status.Reachable), u.ID)
		if c := u.Status.Charge; c != nil {
			gauge("racksail_home_ups_battery_charge_percent", "The UPS's battery charge, in percent.", l, *c, u.ID)
		}
		if r := u.Status.Runtime; r != nil {
			gauge("racksail_home_ups_battery_runtime_seconds", "How long the UPS's battery lasts at the present load, in seconds.", l, float64(*r), u.ID)
		}
		if v := u.Status.LoadPercent; v != nil {
			gauge("racksail_home_ups_load_percent", "How much of its capacity the UPS gives, in percent.", l, *v, u.ID)
		}
		if v := u.Status.InputVoltage; v != nil {
			gauge("racksail_home_ups_input_volts", "The voltage coming into the UPS, in volts.", l, *v, u.ID)
		}
	}
	vpns, err := listAll(ctx, svc.Store, VPN, nil)
	if err != nil {
		return nil, err
	}
	for _, v := range vpns {
		l := map[string]string{"interface": v.Spec.Interface}
		gauge("racksail_home_vpn_peers", "How many peers the VPN has.", l, float64(v.Status.Peers), v.ID)
		gauge("racksail_home_vpn_peers_connected", "How many of the VPN's peers were connected when last checked.", l, float64(v.Status.Connected), v.ID)
	}
	peers, err := listAll(ctx, svc.Store, VPNPeer, nil)
	if err != nil {
		return nil, err
	}
	for _, peer := range peers {
		l := map[string]string{"peer": string(peer.ID)}
		out = append(out,
			capabilities.MetricSample{Name: "racksail_home_vpn_peer_received_bytes", Help: "Bytes the server received from the peer since its interface came up.", Counter: true, Labels: l, Value: float64(peer.Status.ReceivedBytes), Resource: peer.ID},
			capabilities.MetricSample{Name: "racksail_home_vpn_peer_sent_bytes", Help: "Bytes the server sent the peer since its interface came up.", Counter: true, Labels: l, Value: float64(peer.Status.SentBytes), Resource: peer.ID},
		)
	}
	if mesh, err := theMesh(ctx, svc.Store); err == nil && mesh != nil {
		gauge("racksail_home_mesh_nodes", "How many devices have joined the mesh network.", nil, float64(mesh.Status.Nodes), mesh.ID)
		gauge("racksail_home_mesh_nodes_online", "How many of the mesh network's devices were online when last checked.", nil, float64(mesh.Status.Online), mesh.ID)
	}
	for _, r := range p.m.readings.get().Readings {
		metric, ok := sensorMetrics[r.Type]
		if !ok {
			continue
		}
		gauge(metric.name, metric.help, map[string]string{"chip": r.Chip, "label": r.Label}, r.Value, "")
	}
	var errs []error
	for _, s := range out {
		errs = append(errs, s.Validate())
	}
	return out, errors.Join(errs...)
}

func boolValue(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// vpnProvider is the module's home.vpn.
type vpnProvider struct{ m *Module }

func (p *vpnProvider) Networks(ctx context.Context, rd store.Reader) ([]capabilities.VPNNetwork, error) {
	var out []capabilities.VPNNetwork
	vpns, err := listAll(ctx, rd, VPN, nil)
	if err != nil {
		return nil, err
	}
	for _, v := range vpns {
		n4, n6, err := vpnNetworks(v.Spec)
		if err != nil {
			continue
		}
		prefixes := []netip.Prefix{n4}
		if n6.IsValid() {
			prefixes = append(prefixes, n6)
		}
		out = append(out, capabilities.VPNNetwork{Name: v.Spec.Interface, Kind: "wireguard", Prefixes: prefixes, Resource: v.ID})
	}
	mesh, err := theMesh(ctx, rd)
	if err != nil {
		return nil, err
	}
	if mesh != nil {
		// Hooks may change the networks Headscale gives addresses in, so
		// they are those it was last configured with, and the spec's until
		// it was.
		nets := mesh.Status.Prefixes
		if len(nets) == 0 {
			nets = []string{mesh.Spec.Prefix4, mesh.Spec.Prefix6}
		}
		var prefixes []netip.Prefix
		for _, s := range nets {
			if p, err := netip.ParsePrefix(s); err == nil {
				prefixes = append(prefixes, p.Masked())
			}
		}
		out = append(out, capabilities.VPNNetwork{Name: "mesh", Kind: "mesh", Prefixes: prefixes, Resource: mesh.ID})
	}
	return out, nil
}

// power is the module's home.ups.
type power struct{ m *Module }

func (p *power) Power(ctx context.Context, rd store.Reader) (capabilities.PowerState, error) {
	var st capabilities.PowerState
	upses, err := listAll(ctx, rd, UPS, nil)
	if err != nil {
		return st, err
	}
	for _, u := range upses {
		if u.Spec.Load == "other" {
			continue
		}
		s := u.Status
		st.UPS = append(st.UPS, u.Spec.Name)
		if s.OnBattery {
			st.OnBattery = true
			if st.Since.IsZero() || !s.PowerLostAt.IsZero() && s.PowerLostAt.Before(st.Since) {
				st.Since = s.PowerLostAt
			}
		}
		st.LowBattery = st.LowBattery || s.LowBattery
		if s.Charge != nil && (st.Charge == nil || *s.Charge < *st.Charge) {
			v := *s.Charge
			st.Charge = &v
		}
		if s.Runtime != nil && (st.Runtime == nil || *s.Runtime < *st.Runtime) {
			v := *s.Runtime
			st.Runtime = &v
		}
		if !s.ShutdownAt.IsZero() && (st.ShutdownAt.IsZero() || s.ShutdownAt.Before(st.ShutdownAt)) {
			st.ShutdownAt = s.ShutdownAt
		}
	}
	slices.Sort(st.UPS)
	return st, nil
}

// singleSignOn is the module's home.sso: OpenID Connect clients for apps
// other modules run.
type singleSignOn struct{ m *Module }

func (p *singleSignOn) Issuer(context.Context) (string, error) { return p.m.issuer(), nil }

// clientSecretName is the name of the secret the module makes for a
// client another module asks for.
const clientSecretName = "client-secret"

func (p *singleSignOn) Ensure(ctx context.Context, rd store.Reader, req capabilities.SignOnRequest) (capabilities.SignOnPlan, error) {
	if err := req.Owner.Validate(); err != nil {
		return capabilities.SignOnPlan{}, err
	}
	svc := p.m.services()
	if svc == nil || svc.Secrets == nil {
		return capabilities.SignOnPlan{}, fmt.Errorf("the home module can't make clients before it starts")
	}
	owned, err := capabilities.OwnedBy(ctx, rd, OIDCClient.Name(), req.Owner.ID)
	if err != nil {
		return capabilities.SignOnPlan{}, err
	}
	spec := OIDCClientSpec{Name: req.Name, RedirectURIs: slices.Clone(req.RedirectURIs), LogoutURIs: slices.Clone(req.LogoutURIs)}
	op, id := changeset.OpCreate, store.NewID(OIDCClient.Info().Prefix)
	if len(owned) > 0 {
		op, id = changeset.OpUpdate, owned[0].ID
		var have OIDCClientSpec
		if err := json.Unmarshal(owned[0].Spec, &have); err != nil {
			return capabilities.SignOnPlan{}, err
		}
		spec.ClientID = have.ClientID
	} else {
		spec.ClientID = ownedClientID(req.Name, req.Owner.ID)
	}
	// The secret is made here and kept as the client's own, so the
	// changes carry only its reference and a hook may add them. It is
	// listed first, so it goes if the client never comes or is deleted
	// for good.
	if err := p.m.noteMadeSecret(ctx, id); err != nil {
		return capabilities.SignOnPlan{}, err
	}
	ref := secrets.NewRef(id, clientSecretName)
	if _, err := svc.Secrets.Get(ctx, ref); secrets.ErrNotFound.Is(err) {
		raw := make([]byte, 32)
		if _, err := rand.Read(raw); err != nil {
			return capabilities.SignOnPlan{}, err
		}
		if err := svc.Secrets.Put(ctx, ref, []byte(base64.RawURLEncoding.EncodeToString(raw))); err != nil {
			return capabilities.SignOnPlan{}, err
		}
	} else if err != nil {
		return capabilities.SignOnPlan{}, err
	}
	spec.Secret = string(ref)
	tmp := &store.Object[OIDCClientSpec, OIDCClientStatus]{Spec: spec}
	if err := validateOIDCClient(ctx, tmp, nil); err != nil {
		return capabilities.SignOnPlan{}, err
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return capabilities.SignOnPlan{}, err
	}
	ch := changeset.Change{Op: op, Kind: OIDCClient.Name(), ID: id, Scope: store.ServerScope(), Spec: raw, Labels: req.Owner.Labels(nil)}
	return capabilities.SignOnPlan{Changes: []changeset.Change{ch}, ClientID: spec.ClientID, Secret: string(ref), Issuer: p.m.issuer()}, nil
}

// ownedClientID makes the client ID of an app another module runs: its
// name's, with the end of its owner's ID, so two apps of one name get
// their own, within the 64 characters a client ID takes.
func ownedClientID(name string, owner store.ID) string {
	suffix := strings.ToLower(string(owner))
	if i := strings.LastIndexByte(suffix, '_'); i >= 0 {
		suffix = suffix[i+1:]
	}
	suffix = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, suffix)
	if len(suffix) > 6 {
		suffix = suffix[len(suffix)-6:]
	}
	base := clientIDFrom(name)
	if limit := 64 - 1 - len(suffix); len(base) > limit {
		base = strings.TrimRight(base[:limit], "-")
	}
	if suffix == "" {
		return base
	}
	return base + "-" + suffix
}

func (p *singleSignOn) Release(ctx context.Context, rd store.Reader, owner store.ID) ([]changeset.Change, error) {
	return capabilities.ReleaseOwned(ctx, rd, owner, OIDCClient.Name())
}

// HealthChecks implements modules.HealthProvider: NUT, every VPN's
// interface and Headscale, while something uses them.
func (m *Module) HealthChecks() []modules.HealthCheck {
	return []modules.HealthCheck{
		{Name: "nut", Check: func(ctx context.Context, svc *modules.Services) error {
			upses, err := listAll(ctx, svc.Store, UPS, nil)
			if err != nil || len(upses) == 0 {
				return err
			}
			var down []string
			for _, u := range upses {
				if u.Status.Phase == store.PhaseReady && !u.Status.Reachable && !u.Status.CheckedAt.IsZero() {
					down = append(down, u.Spec.Name)
				}
			}
			if len(down) > 0 {
				return fmt.Errorf("NUT can't read %s", strings.Join(down, ", "))
			}
			return unitRuns(ctx, svc, nutMonitorUnit)
		}},
		{Name: "vpn", Check: func(ctx context.Context, svc *modules.Services) error {
			vpns, err := listAll(ctx, svc.Store, VPN, nil)
			if err != nil {
				return err
			}
			var down []string
			for _, v := range vpns {
				if v.Status.Phase != store.PhaseReady {
					continue
				}
				st, err := ReadWireGuard.Call(ctx, svc.Agent, InterfaceInput{Interface: v.Spec.Interface}, agent.CallOptions{})
				if err != nil || !st.Up {
					down = append(down, v.Spec.Interface)
				}
			}
			if len(down) > 0 {
				return fmt.Errorf("%s isn't up", strings.Join(down, ", "))
			}
			return nil
		}},
		{Name: "headscale", Check: func(ctx context.Context, svc *modules.Services) error {
			mesh, err := theMesh(ctx, svc.Store)
			if err != nil || mesh == nil || mesh.Status.Phase != store.PhaseReady {
				return err
			}
			return unitRuns(ctx, svc, headscaleUnit)
		}},
		{Name: "sensors", Check: func(ctx context.Context, svc *modules.Services) error {
			all, err := listAll(ctx, svc.Store, Sensors, nil)
			if err != nil || len(all) == 0 || all[0].Status.Phase != store.PhaseReady {
				return err
			}
			_, err = ReadSensors.Call(ctx, svc.Agent, NoInput{}, agent.CallOptions{})
			return err
		}},
	}
}

func unitRuns(ctx context.Context, svc *modules.Services, unit string) error {
	st, err := agent.UnitStatus.Call(ctx, svc.Agent, agent.UnitStatusInput{Name: unit}, agent.CallOptions{})
	if err != nil {
		return err
	}
	if !st.Active() {
		return fmt.Errorf("%s is %s", unit, st.ActiveState)
	}
	return nil
}
