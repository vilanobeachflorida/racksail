package home

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

var tags = []string{"Home extras"}

// registered is the module the binary runs, which answers the OpenID
// Connect provider's routes.
var registered = New()

func init() {
	api.RegisterExtension(api.Extension{
		Name: "home-oidc",
		Routes: map[string]func(svc *modules.Services) http.Handler{
			oidcPath + "/": func(svc *modules.Services) http.Handler {
				registered.use(svc)
				return http.HandlerFunc(registered.ServeOIDC)
			},
		},
		// Apps that run in the browser post to these from their own sites,
		// signed in by their PKCE verifier, their token or a code, never
		// the panel's session. An app may also start a sign-in by posting
		// its request, which OpenID Connect lets it, and which only hands
		// the browser on to the provider's own sign-in step.
		CrossSite: []string{
			"POST " + oidcAuthorize,
			"POST " + oidcPath + "/oauth/token",
			"POST " + oidcPath + "/revoke",
			"POST " + oidcPath + "/userinfo",
			"POST " + oidcPath + "/end_session",
		},
	})
}

type idInput struct {
	ID store.ID `path:"id" doc:"The resource's ID"`
}

type upsReadingOutput struct {
	Body UPSReading
}

// PeerBody is what adding a peer takes.
type PeerBody struct {
	Name    string   `json:"name" minLength:"1" maxLength:"64" doc:"What the peer is, such as Ann's phone" example:"Ann's phone"`
	Address string   `json:"address,omitempty" doc:"The peer's address inside the tunnel; the next free one when left out"`
	Tunnel  string   `json:"tunnel,omitempty" enum:"full,split" doc:"What the peer sends through the tunnel; the VPN's choice when left out"`
	Routes  []string `json:"routes,omitempty" maxItems:"64" doc:"The networks a split tunnel reaches; the VPN's when left out"`
	DNS     []string `json:"dns,omitempty" maxItems:"8" doc:"The resolvers the peer uses while connected; the VPN's when left out"`
}

// The operations whose answer shows a secret once take no
// Idempotency-Key, so a retry never shows it again.
type addPeerInput struct {
	DryRun bool     `query:"dryRun" doc:"Plan the change and return its change set without applying it or making keys"`
	ID     store.ID `path:"id" doc:"The VPN's ID"`
	Body   PeerBody
}

type rekeyInput struct {
	DryRun bool     `query:"dryRun" doc:"Plan the change and return its change set without applying it or making keys"`
	ID     store.ID `path:"id" doc:"The peer's ID"`
}

// PeerKeys answers adding a peer or giving it new keys: the change set,
// and once it is applied, the peer's configuration, which holds its
// private key and is shown this once.
type PeerKeys struct {
	ChangeSet *changeset.ChangeSet `json:"changeSet" doc:"The change set that adds the peer or gives it its new public key"`
	Peer      store.ID             `json:"peer,omitempty" doc:"The peer's ID"`
	Config    string               `json:"config,omitempty" doc:"The peer's configuration with its private key, which isn't kept anywhere and isn't shown again; empty for a dry run"`
	QR        string               `json:"qr,omitempty" doc:"The configuration as a QR code the WireGuard apps scan, a PNG image as a data: URL"`
	FileName  string               `json:"fileName,omitempty" doc:"A name for the configuration's file, such as anns-phone.conf"`
}

type peerKeysOutput struct {
	Status int
	Body   PeerKeys
}

type peerConfigOutput struct {
	Body struct {
		Config   string `json:"config" doc:"The peer's configuration with a line for its private key, which only the peer has"`
		FileName string `json:"fileName" doc:"A name for the configuration's file"`
	}
}

type meshKeyInput struct {
	DryRun bool     `query:"dryRun" doc:"Check the request without making a key"`
	ID     store.ID `path:"id" doc:"The mesh user's ID"`
	Body   struct {
		Reusable  bool     `json:"reusable,omitempty" doc:"Whether the key signs in several devices, rather than one"`
		Ephemeral bool     `json:"ephemeral,omitempty" doc:"Whether devices it signs in leave the network once they go offline"`
		Hours     int      `json:"hours,omitempty" minimum:"0" maximum:"8760" doc:"How many hours the key works for; 24 when left out"`
		Tags      []string `json:"tags,omitempty" maxItems:"16" doc:"Tags devices signed in with it get, such as tag:server"`
	}
}

type meshKeyOutput struct {
	Body struct {
		Key     *NewMeshKey `json:"key,omitempty" doc:"The key, shown once; empty for a dry run"`
		Command string      `json:"command,omitempty" doc:"The command that joins a device with the key"`
	}
}

type meshKeysOutput struct {
	Body MeshKeys
}

type expireKeyInput struct {
	api.KeyedParams
	ID  store.ID `path:"id" doc:"The mesh user's ID"`
	Key uint64   `path:"key" doc:"The key's ID in Headscale"`
}

type doneOutput struct {
	Body struct {
		Done bool `json:"done" doc:"Whether it was done; false for a dry run"`
	}
}

type nodesOutput struct {
	Body MeshNodes
}

type nodeInput struct {
	api.KeyedParams
	Node uint64 `path:"node" doc:"The device's ID in Headscale"`
}

type routesInput struct {
	api.KeyedParams
	Node uint64 `path:"node" doc:"The device's ID in Headscale"`
	Body struct {
		Routes []string `json:"routes" maxItems:"64" doc:"The networks the device may route for the others; none takes them all back"`
	}
}

// SensorsView is what the sensors say now, with the alerts of their
// settings.
type SensorsView struct {
	SetUp     bool                   `json:"setUp" doc:"Whether the sensors are set up, which installs lm-sensors"`
	Installed bool                   `json:"installed" doc:"Whether lm-sensors is installed"`
	Readings  []system.SensorReading `json:"readings" doc:"Every sensor's reading"`
	Alerting  []SensorState          `json:"alerting" doc:"The sensors past a limit"`
}

type sensorsOutput struct {
	Body SensorsView
}

// PublicAddresses are the addresses the internet sees this server at.
type PublicAddresses struct {
	IPv4 PublicAddress `json:"ipv4" doc:"The IPv4 address"`
	IPv6 PublicAddress `json:"ipv6" doc:"The IPv6 address"`
}

type addressesOutput struct {
	Body PublicAddresses
}

// DNSProvider is an outside DNS service a dynamic DNS name can be kept at.
type DNSProvider struct {
	Name        string `json:"name" doc:"The provider's name, which a name's provider field takes" example:"cloudflare"`
	Title       string `json:"title" doc:"What it is called"`
	Description string `json:"description,omitempty" doc:"What it is"`
	Owner       string `json:"owner" doc:"The add-on or module that brings it"`
}

type providersOutput struct {
	Body struct {
		Providers []DNSProvider `json:"providers" doc:"The outside DNS services add-ons bring"`
	}
}

type accessInput struct {
	Resource store.ID `query:"resource" required:"true" doc:"The app behind sign-in or the OpenID Connect app"`
}

// Person is someone who may or may not use an app.
type Person struct {
	User     store.ID `json:"user" doc:"The user's ID"`
	Username string   `json:"username" doc:"Their username"`
	Name     string   `json:"name,omitempty" doc:"Their name"`
	Email    string   `json:"email,omitempty" doc:"Their email address"`
	// Access is admin for those whose role lets them use every app,
	// granted for those given the app, none otherwise.
	Access   string `json:"access" enum:"admin,granted,none" doc:"Whether they may use the app: through their role on the whole server (admin), because it was given to them (granted), or not (none)"`
	Disabled bool   `json:"disabled,omitempty" doc:"Whether the user is turned off"`
}

type accessOutput struct {
	Body struct {
		Permission string   `json:"permission" doc:"The permission a grant on the app gives"`
		People     []Person `json:"people" doc:"The server's people and whether each may use the app"`
	}
}

// OIDCInfo is how apps are set up to sign in with Racksail.
type OIDCInfo struct {
	Issuer        string   `json:"issuer" doc:"The issuer, which most apps find the rest from"`
	Discovery     string   `json:"discovery" doc:"The discovery document"`
	Authorization string   `json:"authorization" doc:"The authorization endpoint"`
	Token         string   `json:"token" doc:"The token endpoint"`
	Userinfo      string   `json:"userinfo" doc:"The userinfo endpoint"`
	Keys          string   `json:"keys" doc:"The JSON Web Key Set apps check tokens with"`
	EndSession    string   `json:"endSession" doc:"Where apps send people to sign out"`
	Scopes        []string `json:"scopes" doc:"The scopes apps may ask for"`
}

type oidcInfoOutput struct {
	Body OIDCInfo
}

// RegisterAPI implements modules.APIProvider.
func (m *Module) RegisterAPI(a huma.API, svc *modules.Services) {
	m.use(svc)
	read := func(kind string) string { return string(auth.KindPermission(kind, "read")) }

	op := huma.Operation{
		OperationID: "getHomeUpsReadings", Method: http.MethodGet, Path: api.Prefix + "/home/ups/{id}/readings", Tags: tags, Security: api.Protected,
		Summary:     "Read a UPS now",
		Description: "Asks Network UPS Tools for a UPS's status now: whether it runs on battery, the battery's charge and runtime, the load and the voltages.",
	}
	api.Describe(&op, api.Info{Kind: UPS.Name(), Operation: "readings", Permission: read(UPS.Name()), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *idInput) (*upsReadingOutput, error) {
		u, err := UPS.Get(ctx, svc.Store, in.ID)
		if err != nil {
			return nil, err
		}
		if err := api.AuthorizeRead(ctx, svc.Authorizer, u.Meta); err != nil {
			return nil, err
		}
		target := localTarget(u.Spec.Name)
		if u.Spec.Connection == "network" {
			remote := u.Spec.RemoteName
			if remote == "" {
				remote = u.Spec.Name
			}
			target = remoteTarget(RemoteUPS{RemoteName: remote, Host: u.Spec.Host, Port: u.Spec.HostPort})
		}
		reading, err := ReadUPS.Call(ctx, svc.Agent, UPSTargetInput{Target: target}, agent.CallOptions{Owner: u.ID})
		if err != nil {
			return nil, err
		}
		return &upsReadingOutput{Body: reading}, nil
	})

	op = huma.Operation{
		OperationID: "addHomeVpnPeer", Method: http.MethodPost, Path: api.Prefix + "/home/vpns/{id}/peers", Tags: tags, Security: api.Protected,
		Summary: "Add a peer to a VPN with new keys",
		Description: "Makes a key pair and a preshared key for a new peer, such as a phone, and adds it to the VPN with the next free address, as a change you can preview and undo. " +
			"Once the change set is applied, the answer holds the peer's configuration with its private key, as text and as a QR code the WireGuard apps scan. " +
			"The private key is kept nowhere, so the configuration is shown this once; give the peer new keys if it is lost.",
		Responses: api.ChangeResponses(a, reflect.TypeFor[PeerKeys](), "The change set without applying it or making keys, for a dry run",
			"The change set, applied to the settings, with the peer's configuration shown once"),
	}
	api.Describe(&op, api.Info{Kind: VPNPeer.Name(), Operation: "add", Permission: string(auth.KindPermission(VPNPeer.Name(), "create")), Risk: store.RiskLow, DryRun: true, Reversible: true})
	huma.Register(a, op, func(ctx context.Context, in *addPeerInput) (*peerKeysOutput, error) {
		vpn, err := VPN.Get(ctx, svc.Store, in.ID)
		if err != nil {
			return nil, err
		}
		if err := api.AuthorizeRead(ctx, svc.Authorizer, vpn.Meta); err != nil {
			return nil, err
		}
		if _, err := ParseWireGuardKey(vpn.Status.PublicKey); err != nil {
			return nil, ErrVPNNotReady.New("vpn", vpn.Spec.Interface)
		}
		keys, err := newPeerKeys()
		if err != nil {
			return nil, err
		}
		spec := VPNPeerSpec{VPN: vpn.ID, Name: in.Body.Name, PublicKey: keys.public.String(), Address: in.Body.Address,
			Tunnel: in.Body.Tunnel, Routes: in.Body.Routes, DNS: in.Body.DNS}
		raw, err := json.Marshal(spec)
		if err != nil {
			return nil, err
		}
		id := store.NewID(VPNPeer.Info().Prefix)
		cs, err := api.Submit(ctx, svc.Pipeline, api.ChangeParams{DryRun: in.DryRun}, changeset.Request{
			Title: "Add " + in.Body.Name + " to " + vpn.Spec.Interface,
			Changes: []changeset.Change{{
				Op: changeset.OpCreate, Kind: VPNPeer.Name(), ID: id, Scope: vpn.Scope, Spec: raw,
				Secrets: map[string]string{"presharedKey": keys.preshared.String()},
			}},
		})
		if err != nil {
			return nil, err
		}
		return m.peerKeysAnswer(ctx, svc, cs, id, keys)
	})

	op = huma.Operation{
		OperationID: "rekeyHomeVpnPeer", Method: http.MethodPost, Path: api.Prefix + "/home/vpn-peers/{id}/rekey", Tags: tags, Security: api.Protected,
		Summary: "Give a VPN peer new keys",
		Description: "Makes a new key pair and preshared key for a peer, as when its phone was lost or its configuration wasn't kept, as a change you can preview and undo. " +
			"Its old keys stop working once the change set is applied, and the answer holds its new configuration and QR code, shown this once.",
		Responses: api.ChangeResponses(a, reflect.TypeFor[PeerKeys](), "The change set without applying it or making keys, for a dry run",
			"The change set, applied to the settings, with the peer's new configuration shown once"),
	}
	api.Describe(&op, api.Info{Kind: VPNPeer.Name(), Operation: "rekey", Permission: string(PermPeerKeys), Risk: store.RiskMedium, DryRun: true, Reversible: true})
	huma.Register(a, op, func(ctx context.Context, in *rekeyInput) (*peerKeysOutput, error) {
		peer, err := VPNPeer.Get(ctx, svc.Store, in.ID)
		if err != nil {
			return nil, err
		}
		if err := api.Authorize(ctx, svc.Authorizer, PermPeerKeys, auth.Target{Scope: peer.Scope, Object: peer.ID}); err != nil {
			return nil, err
		}
		keys, err := newPeerKeys()
		if err != nil {
			return nil, err
		}
		spec := peer.Spec
		spec.PublicKey, spec.PresharedKey = keys.public.String(), ""
		raw, err := json.Marshal(spec)
		if err != nil {
			return nil, err
		}
		cs, err := api.Submit(ctx, svc.Pipeline, api.ChangeParams{DryRun: in.DryRun}, changeset.Request{
			Title: "Give " + peer.Spec.Name + " new keys",
			Changes: []changeset.Change{{
				Op: changeset.OpUpdate, Kind: VPNPeer.Name(), ID: peer.ID, Revision: peer.Revision, Spec: raw, Labels: maps.Clone(peer.Labels),
				Secrets: map[string]string{"presharedKey": keys.preshared.String()},
			}},
		})
		if err != nil {
			return nil, err
		}
		return m.peerKeysAnswer(ctx, svc, cs, peer.ID, keys)
	})

	op = huma.Operation{
		OperationID: "getHomeVpnPeerConfig", Method: http.MethodGet, Path: api.Prefix + "/home/vpn-peers/{id}/config", Tags: tags, Security: api.Protected,
		Summary: "Show a VPN peer's configuration without its private key",
		Description: "Answers with a peer's configuration with a line where its private key goes, which only the peer has: for a device that made its own keys, " +
			"or to see how a peer is set up.",
	}
	api.Describe(&op, api.Info{Kind: VPNPeer.Name(), Operation: "config", Permission: read(VPNPeer.Name()), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *idInput) (*peerConfigOutput, error) {
		peer, err := VPNPeer.Get(ctx, svc.Store, in.ID)
		if err != nil {
			return nil, err
		}
		if err := api.AuthorizeRead(ctx, svc.Authorizer, peer.Meta); err != nil {
			return nil, err
		}
		c, err := m.peerClientConfig(ctx, svc.Store, peer, WireGuardKey{}, WireGuardKey{})
		if err != nil {
			return nil, err
		}
		text, err := c.Render()
		if err != nil {
			return nil, err
		}
		out := &peerConfigOutput{}
		out.Body.Config, out.Body.FileName = string(text), peerFileName(peer.Spec.Name)
		return out, nil
	})

	op = huma.Operation{
		OperationID: "listHomeMeshNodes", Method: http.MethodGet, Path: api.Prefix + "/home/mesh/nodes", Tags: tags, Security: api.Protected,
		Summary:     "List the mesh network's devices",
		Description: "Asks Headscale for the devices that joined the mesh network: their names, users, addresses, whether they are online and the networks they offer to route.",
	}
	api.Describe(&op, api.Info{Kind: Mesh.Name(), Operation: "nodes", Permission: read(Mesh.Name()), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *struct{}) (*nodesOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, auth.KindPermission(Mesh.Name(), "read"), auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		mesh, err := theMesh(ctx, svc.Store)
		if err != nil {
			return nil, err
		}
		if mesh == nil {
			return &nodesOutput{Body: MeshNodes{Nodes: []MeshNode{}, Users: []string{}}}, nil
		}
		nodes, err := ListMeshNodes.Call(ctx, svc.Agent, NoInput{}, agent.CallOptions{Owner: mesh.ID})
		if err != nil {
			return nil, err
		}
		return &nodesOutput{Body: nodes}, nil
	})

	op = huma.Operation{
		OperationID: "removeHomeMeshNode", Method: http.MethodDelete, Path: api.Prefix + "/home/mesh/nodes/{node}", Tags: tags, Security: api.Protected,
		Summary: "Remove a device from the mesh network",
		Description: "Removes a device from Headscale, so it leaves the mesh network until it joins again with a new key. " +
			"Devices are Headscale's own, so this is recorded in the audit log rather than as a change set.",
	}
	api.Describe(&op, api.Info{Kind: Mesh.Name(), Operation: "remove_node", Permission: string(PermMeshKeys), Risk: store.RiskMedium})
	huma.Register(a, op, func(ctx context.Context, in *nodeInput) (*doneOutput, error) {
		return api.Keyed(ctx, "removeHomeMeshNode", in.KeyedParams, func() (*doneOutput, error) {
			return m.meshNodeChange(ctx, svc, in.Node, in.DryRun, nil)
		})
	})

	op = huma.Operation{
		OperationID: "approveHomeMeshRoutes", Method: http.MethodPut, Path: api.Prefix + "/home/mesh/nodes/{node}/routes", Tags: tags, Security: api.Protected,
		Summary: "Approve the networks a device routes",
		Description: "Lets a device of the mesh network route networks for the others, such as the home network a device at home offers with tailscale up --advertise-routes. " +
			"The routes given replace those approved before; none takes them all back.",
	}
	api.Describe(&op, api.Info{Kind: Mesh.Name(), Operation: "approve_routes", Permission: string(PermMeshKeys), Risk: store.RiskMedium})
	huma.Register(a, op, func(ctx context.Context, in *routesInput) (*doneOutput, error) {
		return api.Keyed(ctx, "approveHomeMeshRoutes", in.KeyedParams, func() (*doneOutput, error) {
			routes := in.Body.Routes
			if routes == nil {
				routes = []string{}
			}
			return m.meshNodeChange(ctx, svc, in.Node, in.DryRun, routes)
		})
	})

	op = huma.Operation{
		OperationID: "listHomeMeshUserKeys", Method: http.MethodGet, Path: api.Prefix + "/home/mesh-users/{id}/keys", Tags: tags, Security: api.Protected,
		Summary:     "List a mesh user's pre-auth keys",
		Description: "Lists the pre-auth keys of a mesh user by their first characters, whether a device used them and when they expire; never the keys themselves.",
	}
	api.Describe(&op, api.Info{Kind: MeshUser.Name(), Operation: "keys", Permission: read(MeshUser.Name()), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *idInput) (*meshKeysOutput, error) {
		user, err := MeshUser.Get(ctx, svc.Store, in.ID)
		if err != nil {
			return nil, err
		}
		if err := api.AuthorizeRead(ctx, svc.Authorizer, user.Meta); err != nil {
			return nil, err
		}
		keys, err := ListMeshKeys.Call(ctx, svc.Agent, HeadscaleNameInput{Name: user.Spec.Name}, agent.CallOptions{Owner: user.ID})
		if err != nil {
			return nil, err
		}
		return &meshKeysOutput{Body: keys}, nil
	})

	op = huma.Operation{
		OperationID: "createHomeMeshUserKey", Method: http.MethodPost, Path: api.Prefix + "/home/mesh-users/{id}/keys", Tags: tags, Security: api.Protected,
		Summary: "Make a pre-auth key for a mesh user",
		Description: "Asks Headscale for a pre-auth key of a mesh user, which a device joins the mesh network with: tailscale up --login-server with the network's URL and --auth-key with the key. " +
			"The key is shown once. A dry run checks the request and makes nothing. Keys are Headscale's own, so this is recorded in the audit log rather than as a change set.",
	}
	api.Describe(&op, api.Info{Kind: MeshUser.Name(), Operation: "create_key", Permission: string(PermMeshKeys), Risk: store.RiskMedium})
	huma.Register(a, op, func(ctx context.Context, in *meshKeyInput) (*meshKeyOutput, error) {
		return m.createMeshKey(ctx, svc, in)
	})

	op = huma.Operation{
		OperationID: "expireHomeMeshUserKey", Method: http.MethodPost, Path: api.Prefix + "/home/mesh-users/{id}/keys/{key}/expire", Tags: tags, Security: api.Protected,
		Summary:     "Expire a mesh user's pre-auth key",
		Description: "Makes one of a mesh user's pre-auth keys stop working now. Devices that joined with it stay on the network.",
	}
	api.Describe(&op, api.Info{Kind: MeshUser.Name(), Operation: "expire_key", Permission: string(PermMeshKeys), Risk: store.RiskLow})
	huma.Register(a, op, func(ctx context.Context, in *expireKeyInput) (*doneOutput, error) {
		return api.Keyed(ctx, "expireHomeMeshUserKey", in.KeyedParams, func() (*doneOutput, error) {
			return m.expireMeshKey(ctx, svc, in.ID, in.Key, in.DryRun)
		})
	})

	op = huma.Operation{
		OperationID: "readHomeSensors", Method: http.MethodGet, Path: api.Prefix + "/home/sensor-readings", Tags: tags, Security: api.Protected,
		Summary: "Read the hardware sensors now",
		Description: "Reads the server's temperature, fan, voltage, current, power and energy sensors now with lm-sensors, with the limits the chips report " +
			"and the sensors past a limit. Before the sensors are set up, which installs lm-sensors, it says so.",
	}
	api.Describe(&op, api.Info{Kind: Sensors.Name(), Operation: "readings", Permission: read(Sensors.Name()), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *struct{}) (*sensorsOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, auth.KindPermission(Sensors.Name(), "read"), auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		readings, err := ReadSensors.Call(ctx, svc.Agent, NoInput{}, agent.CallOptions{})
		if err != nil {
			return nil, err
		}
		view := SensorsView{Installed: readings.Installed, Readings: readings.Readings, Alerting: []SensorState{}}
		if all, err := listAll(ctx, svc.Store, Sensors, nil); err != nil {
			return nil, err
		} else if len(all) > 0 {
			view.SetUp = true
			view.Alerting = sensorAlerts(all[0].Spec, readings.Readings, all[0].Status.Alerting, time.Now().UTC())
		}
		return &sensorsOutput{Body: view}, nil
	})

	op = huma.Operation{
		OperationID: "getHomePublicAddress", Method: http.MethodGet, Path: api.Prefix + "/home/public-address", Tags: tags, Security: api.Protected,
		Summary: "Find the address the internet sees this server at",
		Description: "Asks an address echo service which IPv4 and IPv6 addresses the internet sees this server at, as dynamic DNS does, " +
			"and says when the connection is behind the carrier's own NAT.",
	}
	api.Describe(&op, api.Info{Kind: DynamicDNS.Name(), Operation: "public_address", Permission: read(DynamicDNS.Name()), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *struct{}) (*addressesOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, auth.KindPermission(DynamicDNS.Name(), "read"), auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		out := &addressesOutput{}
		var err error
		if out.Body.IPv4, err = LookupAddress.Call(ctx, svc.Agent, AddressInput{Family: 4}, agent.CallOptions{}); err != nil {
			return nil, err
		}
		if out.Body.IPv6, err = LookupAddress.Call(ctx, svc.Agent, AddressInput{Family: 6}, agent.CallOptions{}); err != nil {
			return nil, err
		}
		return out, nil
	})

	op = huma.Operation{
		OperationID: "listHomeDnsProviders", Method: http.MethodGet, Path: api.Prefix + "/home/dns-providers", Tags: tags, Security: api.Protected,
		Summary:     "List the outside DNS providers",
		Description: "Lists the outside DNS services that installed add-ons bring, which a dynamic DNS name can be kept at besides the zones this server serves.",
	}
	api.Describe(&op, api.Info{Kind: DynamicDNS.Name(), Operation: "providers", Permission: read(DynamicDNS.Name()), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *struct{}) (*providersOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, auth.KindPermission(DynamicDNS.Name(), "read"), auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		out := &providersOutput{}
		out.Body.Providers = []DNSProvider{}
		if svc.Hooks != nil && svc.Hooks.Registry != nil {
			for _, reg := range svc.Hooks.Registry.Providers(hooks.ProvideDNS) {
				out.Body.Providers = append(out.Body.Providers, DNSProvider{
					Name: reg.Provider.Name, Title: reg.Provider.Title, Description: reg.Provider.Description, Owner: reg.Owner,
				})
			}
		}
		return out, nil
	})

	op = huma.Operation{
		OperationID: "getHomeAccess", Method: http.MethodGet, Path: api.Prefix + "/home/access", Tags: tags, Security: api.Protected,
		Summary: "List who may use an app",
		Description: "Lists the server's people and whether each may use an app behind sign-in or an OpenID Connect app: through a role on the whole server, " +
			"because the app was given to them as a grant on it, or not. Giving or taking an app away is a change of the person's user.",
	}
	api.Describe(&op, api.Info{Kind: SSOApp.Name(), Operation: "access", Permission: "core.user.read", Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *accessInput) (*accessOutput, error) {
		return m.access(ctx, svc, in.Resource)
	})

	op = huma.Operation{
		OperationID: "getHomeOidcProvider", Method: http.MethodGet, Path: api.Prefix + "/home/oidc-provider", Tags: tags, Security: api.Protected,
		Summary:     "Show how apps sign in with Racksail",
		Description: "Answers with the OpenID Connect provider's issuer and endpoints, which apps are set up with, and the scopes they may ask for.",
	}
	api.Describe(&op, api.Info{Kind: OIDCClient.Name(), Operation: "provider", Permission: read(OIDCClient.Name()), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *struct{}) (*oidcInfoOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, auth.KindPermission(OIDCClient.Name(), "read"), auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		iss := m.issuer()
		return &oidcInfoOutput{Body: OIDCInfo{
			Issuer: iss, Discovery: iss + "/.well-known/openid-configuration", Authorization: iss + "/authorize", Token: iss + "/oauth/token",
			Userinfo: iss + "/userinfo", Keys: iss + "/keys", EndSession: iss + "/end_session",
			Scopes: []string{"openid", "profile", "email", scopeGroups},
		}}, nil
	})
}

// peerKeys are a peer's new keys.
type peerKeys struct {
	private, public, preshared WireGuardKey
}

func newPeerKeys() (peerKeys, error) {
	var k peerKeys
	var err error
	if k.private, err = NewWireGuardPrivateKey(); err != nil {
		return k, err
	}
	if k.public, err = k.private.PublicKey(); err != nil {
		return k, err
	}
	k.preshared, err = NewWireGuardPresharedKey()
	return k, err
}

// peerKeysAnswer answers adding a peer or giving it new keys: with the
// change set alone for a dry run, and with the configuration once applied.
func (m *Module) peerKeysAnswer(ctx context.Context, svc *modules.Services, cs *api.ChangeSetOutput, id store.ID, keys peerKeys) (*peerKeysOutput, error) {
	out := &peerKeysOutput{Status: cs.Status, Body: PeerKeys{ChangeSet: cs.Body, Peer: id}}
	if cs.Body.DryRun || cs.Body.State == changeset.StateFailed {
		return out, nil
	}
	var spec VPNPeerSpec
	for _, ch := range cs.Body.Changes {
		if ch.ID == id && ch.Kind == VPNPeer.Name() {
			if err := json.Unmarshal(ch.After, &spec); err != nil {
				return nil, err
			}
		}
	}
	peer := &store.Object[VPNPeerSpec, VPNPeerStatus]{Meta: store.Meta{ID: id, Kind: VPNPeer.Name()}, Spec: spec}
	c, err := m.peerClientConfig(ctx, svc.Store, peer, keys.private, keys.preshared)
	if err != nil {
		return nil, err
	}
	text, err := c.Render()
	if err != nil {
		return nil, err
	}
	qr, err := PeerQR(text)
	if err != nil {
		return nil, err
	}
	out.Body.Config, out.Body.QR, out.Body.FileName = string(text), qr, peerFileName(spec.Name)
	vpn, _ := VPN.Get(ctx, svc.Store, spec.VPN)
	iface := ""
	if vpn != nil {
		iface = vpn.Spec.Interface
	}
	actor, _ := auth.ActorFrom(ctx)
	publish(ctx, svc, events.Event{
		Type: EventKeysIssued, Subject: id, Kind: VPNPeer.Name(), Scope: store.ServerScope(), Actor: actor, ChangeSet: cs.Body.ID,
		Message: spec.Name + " got new keys, and its configuration was shown once.",
	}, PeerData{Peer: spec.Name, VPN: iface})
	return out, nil
}

// record keeps what was done outside the change pipeline in the audit log.
func record(ctx context.Context, svc *modules.Services, action, kind string, subject store.ID, outcome events.Outcome, summary string, err error) {
	if svc == nil || svc.Audit == nil {
		return
	}
	actor, ok := auth.ActorFrom(ctx)
	if !ok {
		return
	}
	r := events.AuditRecord{
		Time: time.Now().UTC(), Actor: *actor, Action: action, Kind: kind, Subject: subject, Scope: store.ServerScope(),
		Outcome: outcome, Summary: summary, RequestID: events.RequestID(ctx),
	}
	if err != nil {
		r.Reason = i18n.From(err).Message
	}
	if aerr := svc.Audit.Record(ctx, r); aerr != nil && svc.Log != nil {
		svc.Log.Error("recording in the audit log", "action", action, "error", aerr)
	}
}

// createMeshKey makes a pre-auth key for a mesh user.
func (m *Module) createMeshKey(ctx context.Context, svc *modules.Services, in *meshKeyInput) (*meshKeyOutput, error) {
	user, err := MeshUser.Get(ctx, svc.Store, in.ID)
	if err != nil {
		return nil, err
	}
	if err := api.Authorize(ctx, svc.Authorizer, PermMeshKeys, auth.Target{Scope: user.Scope, Object: user.ID}); err != nil {
		return nil, err
	}
	hours := in.Body.Hours
	if hours == 0 {
		hours = 24
	}
	req := MeshKeyInput{User: user.Spec.Name, Reusable: in.Body.Reusable, Ephemeral: in.Body.Ephemeral, Hours: hours, Tags: in.Body.Tags}
	if err := req.Validate(); err != nil {
		return nil, i18n.Invalid(i18n.Field("body", i18n.ErrBadValue, "reason", err.Error()))
	}
	mesh, err := theMesh(ctx, svc.Store)
	if err != nil {
		return nil, err
	}
	if mesh == nil {
		return nil, ErrNoMesh.New()
	}
	if user.Status.HeadscaleID == 0 {
		return nil, ErrMeshUserNotReady.New("user", user.Spec.Name)
	}
	out := &meshKeyOutput{}
	if in.DryRun {
		return out, nil
	}
	key, err := CreateMeshKey.Call(ctx, svc.Agent, req, agent.CallOptions{Owner: user.ID})
	if err != nil {
		record(ctx, svc, string(PermMeshKeys), MeshUser.Name(), user.ID, events.OutcomeFailed, "Make a pre-auth key for "+user.Spec.Name, err)
		return nil, err
	}
	out.Body.Key = &key
	out.Body.Command = "tailscale up --login-server " + headscaleConfigOf(mesh.Spec).ServerURL() + " --auth-key " + key.Key
	record(ctx, svc, string(PermMeshKeys), MeshUser.Name(), user.ID, events.OutcomeSuccess,
		"Made pre-auth key "+key.Prefix+" for "+user.Spec.Name+", for "+strconv.Itoa(hours)+" hours", nil)
	actor, _ := auth.ActorFrom(ctx)
	publish(ctx, svc, events.Event{
		Type: EventMeshKey, Subject: user.ID, Kind: MeshUser.Name(), Scope: user.Scope, Actor: actor,
		Message: "A pre-auth key was made for " + user.Spec.Name + ".",
	}, MeshKeyData{User: user.Spec.Name, ID: key.ID, Reusable: key.Reusable, Ephemeral: key.Ephemeral, Hours: hours})
	return out, nil
}

// expireMeshKey makes one of a mesh user's keys stop working.
func (m *Module) expireMeshKey(ctx context.Context, svc *modules.Services, id store.ID, key uint64, dryRun bool) (*doneOutput, error) {
	user, err := MeshUser.Get(ctx, svc.Store, id)
	if err != nil {
		return nil, err
	}
	if err := api.Authorize(ctx, svc.Authorizer, PermMeshKeys, auth.Target{Scope: user.Scope, Object: user.ID}); err != nil {
		return nil, err
	}
	keys, err := ListMeshKeys.Call(ctx, svc.Agent, HeadscaleNameInput{Name: user.Spec.Name}, agent.CallOptions{Owner: user.ID})
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(keys.Keys, func(k MeshKey) bool { return k.ID == key }) {
		return nil, ErrNoKey.New("user", user.Spec.Name, "key", strconv.FormatUint(key, 10))
	}
	out := &doneOutput{}
	if dryRun {
		return out, nil
	}
	if _, err := ExpireMeshKey.Call(ctx, svc.Agent, MeshKeyIDInput{User: user.Spec.Name, ID: key}, agent.CallOptions{Owner: user.ID}); err != nil {
		record(ctx, svc, string(PermMeshKeys), MeshUser.Name(), user.ID, events.OutcomeFailed, "Expire a pre-auth key of "+user.Spec.Name, err)
		return nil, err
	}
	record(ctx, svc, string(PermMeshKeys), MeshUser.Name(), user.ID, events.OutcomeSuccess, "Expired pre-auth key "+strconv.FormatUint(key, 10)+" of "+user.Spec.Name, nil)
	actor, _ := auth.ActorFrom(ctx)
	publish(ctx, svc, events.Event{
		Type: EventMeshKeyExpired, Subject: user.ID, Kind: MeshUser.Name(), Scope: user.Scope, Actor: actor,
		Message: "A pre-auth key of " + user.Spec.Name + " was expired.",
	}, MeshKeyData{User: user.Spec.Name, ID: key})
	out.Body.Done = true
	return out, nil
}

// meshNodeChange removes a device of the mesh network, or with routes not
// nil approves the networks it routes.
func (m *Module) meshNodeChange(ctx context.Context, svc *modules.Services, node uint64, dryRun bool, routes []string) (*doneOutput, error) {
	if err := api.Authorize(ctx, svc.Authorizer, PermMeshKeys, auth.Target{Scope: store.ServerScope()}); err != nil {
		return nil, err
	}
	mesh, err := theMesh(ctx, svc.Store)
	if err != nil {
		return nil, err
	}
	if mesh == nil {
		return nil, ErrNoMesh.New()
	}
	in := MeshNodeInput{ID: node, Routes: routes}
	if err := in.Validate(); err != nil {
		return nil, i18n.Invalid(i18n.Field("body.routes", i18n.ErrBadValue, "reason", err.Error()))
	}
	nodes, err := ListMeshNodes.Call(ctx, svc.Agent, NoInput{}, agent.CallOptions{Owner: mesh.ID})
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(nodes.Nodes, func(n MeshNode) bool { return n.ID == node })
	if i < 0 {
		return nil, ErrNoNode.New("node", strconv.FormatUint(node, 10))
	}
	name := nodes.Nodes[i].Name
	out := &doneOutput{}
	if dryRun {
		return out, nil
	}
	actor, _ := auth.ActorFrom(ctx)
	if routes == nil {
		if _, err := RemoveMeshNode.Call(ctx, svc.Agent, in, agent.CallOptions{Owner: mesh.ID}); err != nil {
			record(ctx, svc, string(PermMeshKeys), Mesh.Name(), mesh.ID, events.OutcomeFailed, "Remove "+name+" from the mesh network", err)
			return nil, err
		}
		record(ctx, svc, string(PermMeshKeys), Mesh.Name(), mesh.ID, events.OutcomeSuccess, "Removed "+name+" from the mesh network", nil)
		publish(ctx, svc, events.Event{Type: EventMeshNodeGone, Subject: mesh.ID, Kind: Mesh.Name(), Scope: mesh.Scope, Actor: actor,
			Message: name + " was removed from the mesh network."}, MeshNodeData{Node: name, ID: node})
	} else {
		if _, err := ApproveMeshRoutes.Call(ctx, svc.Agent, in, agent.CallOptions{Owner: mesh.ID}); err != nil {
			record(ctx, svc, string(PermMeshKeys), Mesh.Name(), mesh.ID, events.OutcomeFailed, "Approve the routes of "+name, err)
			return nil, err
		}
		summary := "Approved " + strings.Join(routes, ", ") + " for " + name
		if len(routes) == 0 {
			summary = "Took back the routes of " + name
		}
		record(ctx, svc, string(PermMeshKeys), Mesh.Name(), mesh.ID, events.OutcomeSuccess, summary, nil)
		publish(ctx, svc, events.Event{Type: EventMeshRoutes, Subject: mesh.ID, Kind: Mesh.Name(), Scope: mesh.Scope, Actor: actor,
			Message: summary + "."}, MeshNodeData{Node: name, ID: node, Routes: routes})
	}
	out.Body.Done = true
	return out, nil
}

// coreUser is what the module reads of the panel's users.
type coreUser struct {
	Username string       `json:"username"`
	Name     string       `json:"name"`
	Email    string       `json:"email"`
	Grants   []auth.Grant `json:"grants"`
	Disabled bool         `json:"disabled"`
}

// access lists who may use an app behind sign-in or an OpenID Connect app.
func (m *Module) access(ctx context.Context, svc *modules.Services, id store.ID) (*accessOutput, error) {
	r, err := svc.Store.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	var perm auth.Permission
	switch r.Kind {
	case SSOApp.Name():
		perm = PermUseApp
	case OIDCClient.Name():
		perm = PermSignIn
	default:
		return nil, store.ErrNotFound.New("what", string(id))
	}
	if err := api.AuthorizeRead(ctx, svc.Authorizer, r.Meta); err != nil {
		return nil, err
	}
	if err := api.Authorize(ctx, svc.Authorizer, "core.user.read", auth.Target{Scope: store.ServerScope()}); err != nil {
		return nil, err
	}
	out := &accessOutput{}
	out.Body.Permission, out.Body.People = string(perm), []Person{}
	q := store.Query{Kind: "core.user", Limit: store.MaxLimit}
	for {
		page, err := svc.Store.List(ctx, q)
		if err != nil {
			return nil, err
		}
		for _, u := range page.Items {
			if u.Deleted() {
				continue
			}
			var spec coreUser
			if err := json.Unmarshal(u.Spec, &spec); err != nil {
				continue
			}
			p := Person{User: u.ID, Username: spec.Username, Name: spec.Name, Email: spec.Email, Access: "none", Disabled: spec.Disabled}
			actor := &auth.Actor{Type: auth.ActorUser, ID: u.ID, Name: spec.Username, Grants: spec.Grants}
			if svc.Authorizer.Authorize(ctx, actor, perm, auth.Target{Scope: r.Scope, Object: r.ID}) == nil {
				p.Access = "admin"
				if slices.ContainsFunc(spec.Grants, func(g auth.Grant) bool { return g.Object == r.ID }) {
					p.Access = "granted"
				}
			}
			out.Body.People = append(out.Body.People, p)
		}
		if page.Next == "" {
			break
		}
		q.Cursor = page.Next
	}
	slices.SortFunc(out.Body.People, func(a, b Person) int { return strings.Compare(a.Username, b.Username) })
	return out, nil
}
