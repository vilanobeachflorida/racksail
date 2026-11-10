package home

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The configuration the module renders that hooks may patch before it is
// written, each with what a hook can change without breaking what the
// module keeps. Headscale's host stays the mesh network's, which the edge
// serves it at, and so does whether it runs its own relay, whose port the
// firewall opens. NUT's UPSes stay the ones set up, with their drivers,
// ports and hosts, and no password is ever offered. A VPN's networkd files
// carry only what its settings and peers make them, each tied to its
// peers' configurations and to the firewall's opening, so they have no
// point.
const (
	headscalePoint hooks.Point = "system.headscale.config"
	nutPoint       hooks.Point = "system.nut.config"
)

var configPoints = []hooks.ConfigService{
	{
		Point: headscalePoint, Check: checkHeadscaleDoc,
		Description: "Patches Headscale's configuration before config.yaml is written: the domain devices get names under and whether they find each other by name, " +
			"the resolvers they use, the addresses they get and how many days they stay signed in.",
		Invariants: []hooks.Invariant{
			hooks.KeepValue("host", "Headscale's host, which the edge serves it at"),
			hooks.KeepValue("embeddedRelay", "whether Headscale runs its own relay, whose port the firewall opens"),
		},
	},
	{
		Point: nutPoint, Check: checkNUTDoc,
		Description: "Patches how Network UPS Tools watches the UPSes before its files are written: what each UPS says of itself, whether it powers this server " +
			"and how long after a power cut the server shuts down. Passwords are never offered.",
	},
}

// declareConfigPoints declares the module's configuration points once.
func declareConfigPoints(reg *hooks.Registry) {
	for _, c := range configPoints {
		if _, ok := reg.ConfigService(c.Point); !ok {
			_ = reg.DeclareConfig(c)
		}
	}
}

// patchConfig offers a document to the hooks at a point and returns what
// they made of it with what they did, or the document itself while the
// panel has no hooks.
func (m *Module) patchConfig(ctx context.Context, service string, doc map[string]any) (map[string]any, *hooks.PatchResult, error) {
	svc := m.services()
	if svc == nil || svc.Hooks == nil || svc.Hooks.Registry == nil {
		return doc, &hooks.PatchResult{Config: doc}, nil
	}
	res, err := svc.Hooks.PatchConfig(ctx, service, "config", doc)
	if err != nil {
		return nil, nil, err
	}
	return res.Config, res, nil
}

// A patched document's values, which JSON may have turned into other
// types than the ones offered.

func docString(doc map[string]any, key string) (string, error) {
	switch v := doc[key].(type) {
	case string:
		return v, nil
	case nil:
		return "", nil
	}
	return "", fmt.Errorf("%s isn't text", key)
}

func docBool(doc map[string]any, key string) (bool, error) {
	switch v := doc[key].(type) {
	case bool:
		return v, nil
	case nil:
		return false, nil
	}
	return false, fmt.Errorf("%s isn't true or false", key)
}

func docInt(doc map[string]any, key string) (int, error) {
	switch v := doc[key].(type) {
	case int:
		return v, nil
	case int64:
		return int(v), nil
	case float64:
		if v != float64(int(v)) {
			return 0, fmt.Errorf("%s is %v, not a whole number", key, v)
		}
		return int(v), nil
	case json.Number:
		n, err := v.Int64()
		return int(n), err
	case nil:
		return 0, nil
	}
	return 0, fmt.Errorf("%s isn't a number", key)
}

func docStrings(doc map[string]any, key string) ([]string, error) {
	switch v := doc[key].(type) {
	case nil:
		return nil, nil
	case []string:
		return v, nil
	case []any:
		out := make([]string, len(v))
		for i, item := range v {
			s, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("%s holds %v, which isn't text", key, item)
			}
			out[i] = s
		}
		return out, nil
	}
	return nil, fmt.Errorf("%s isn't a list", key)
}

func docList(doc map[string]any, key string) ([]map[string]any, error) {
	switch v := doc[key].(type) {
	case nil:
		return nil, nil
	case []map[string]any:
		return v, nil
	case []any:
		out := make([]map[string]any, len(v))
		for i, item := range v {
			m, ok := item.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("%s holds %v, which isn't an object", key, item)
			}
			out[i] = m
		}
		return out, nil
	}
	return nil, fmt.Errorf("%s isn't a list", key)
}

// unchanged refuses a patch that changed a setting the module keeps.
func unchanged[T comparable](what string, offered, patched T) error {
	if offered != patched {
		return fmt.Errorf("%s is the module's to set, not a hook's", what)
	}
	return nil
}

func headscaleDoc(c HeadscaleConfig) map[string]any {
	nameservers := make([]any, len(c.Nameservers))
	for i, n := range c.Nameservers {
		nameservers[i] = n
	}
	return map[string]any{
		"host": c.Host, "baseDomain": c.BaseDomain, "magicDns": c.MagicDNS, "nameservers": nameservers,
		"prefix4": c.Prefix4, "prefix6": c.Prefix6, "embeddedRelay": c.EmbeddedRelay, "expiryDays": c.ExpiryDays,
	}
}

// readHeadscaleDoc reads every setting of a document.
func readHeadscaleDoc(doc map[string]any) (HeadscaleConfig, error) {
	var c HeadscaleConfig
	var err error
	if c.Host, err = docString(doc, "host"); err != nil {
		return c, err
	}
	if c.BaseDomain, err = docString(doc, "baseDomain"); err != nil {
		return c, err
	}
	if c.MagicDNS, err = docBool(doc, "magicDns"); err != nil {
		return c, err
	}
	if c.Nameservers, err = docStrings(doc, "nameservers"); err != nil {
		return c, err
	}
	if c.Prefix4, err = docString(doc, "prefix4"); err != nil {
		return c, err
	}
	if c.Prefix6, err = docString(doc, "prefix6"); err != nil {
		return c, err
	}
	if c.EmbeddedRelay, err = docBool(doc, "embeddedRelay"); err != nil {
		return c, err
	}
	c.ExpiryDays, err = docInt(doc, "expiryDays")
	return c, err
}

// fromHeadscaleDoc takes back what hooks may change of the configuration
// offered.
func fromHeadscaleDoc(doc map[string]any, offered HeadscaleConfig) (HeadscaleConfig, error) {
	c, err := readHeadscaleDoc(doc)
	if err != nil {
		return offered, err
	}
	if err := unchanged("Headscale's host", offered.Host, c.Host); err != nil {
		return offered, err
	}
	if err := unchanged("Whether Headscale runs its own relay", offered.EmbeddedRelay, c.EmbeddedRelay); err != nil {
		return offered, err
	}
	return c, nil
}

func checkHeadscaleDoc(ctx context.Context, doc map[string]any) error {
	c, err := readHeadscaleDoc(doc)
	if err != nil {
		return err
	}
	_, err = c.Render()
	return err
}

// patchHeadscale has the hooks at system.headscale.config patch Headscale's
// configuration.
func (m *Module) patchHeadscale(ctx context.Context, c HeadscaleConfig) (HeadscaleConfig, []system.Effect, error) {
	doc, res, err := m.patchConfig(ctx, "headscale", headscaleDoc(c))
	if err != nil {
		return c, nil, err
	}
	patched, err := fromHeadscaleDoc(doc, c)
	if err != nil {
		return c, nil, err
	}
	return patched, res.Effects(headscaleConfig), nil
}

func nutDoc(c NUTConfig) map[string]any {
	ups := make([]any, len(c.UPS))
	for i, u := range c.UPS {
		ups[i] = map[string]any{
			"name": u.Name, "driver": u.Driver, "port": u.Port, "description": u.Description,
			"powers": u.Powers, "shutdownAfter": u.ShutdownAfter, "shared": u.SharePassword != "",
		}
	}
	remote := make([]any, len(c.Remote))
	for i, r := range c.Remote {
		remote[i] = map[string]any{
			"name": r.Name, "remoteName": r.RemoteName, "host": r.Host, "port": r.Port,
			"powers": r.Powers, "shutdownAfter": r.ShutdownAfter,
		}
	}
	return map[string]any{"ups": ups, "remote": remote}
}

// textField is a setting of a document read as text.
type textField struct {
	key string
	to  *string
}

// The settings of a UPS in a document.
type nutDocUPS struct {
	name, driver, port, description, remoteName, host string
	hostPort, shutdownAfter                           int
	powers, shared                                    bool
}

func readNUTList(doc map[string]any, key string) ([]nutDocUPS, error) {
	list, err := docList(doc, key)
	if err != nil {
		return nil, err
	}
	out := make([]nutDocUPS, len(list))
	for i, item := range list {
		u := &out[i]
		texts := []textField{{"name", &u.name}, {"description", &u.description}, {"remoteName", &u.remoteName}, {"host", &u.host}}
		// A UPS plugged in here names its port; one on the network, its
		// server's.
		if key == "remote" {
			if u.hostPort, err = docInt(item, "port"); err != nil {
				return nil, err
			}
		} else {
			texts = append(texts, textField{"driver", &u.driver}, textField{"port", &u.port})
		}
		for _, f := range texts {
			if *f.to, err = docString(item, f.key); err != nil {
				return nil, err
			}
		}
		if u.shutdownAfter, err = docInt(item, "shutdownAfter"); err != nil {
			return nil, err
		}
		if u.powers, err = docBool(item, "powers"); err != nil {
			return nil, err
		}
		if u.shared, err = docBool(item, "shared"); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// fromNUTDoc takes back what hooks may change of each UPS: its
// description, whether it powers this server and how long after a power
// cut the server shuts down. Which UPSes there are, and how they are
// reached, stay as offered.
func fromNUTDoc(doc map[string]any, offered NUTConfig) (NUTConfig, error) {
	ups, err := readNUTList(doc, "ups")
	if err != nil {
		return offered, err
	}
	remote, err := readNUTList(doc, "remote")
	if err != nil {
		return offered, err
	}
	if len(ups) != len(offered.UPS) || len(remote) != len(offered.Remote) {
		return offered, fmt.Errorf("which UPSes NUT watches is the module's to set, not a hook's")
	}
	c := offered
	c.UPS = append([]UPSDevice(nil), offered.UPS...)
	c.Remote = append([]RemoteUPS(nil), offered.Remote...)
	for i, u := range ups {
		have := &c.UPS[i]
		for _, err := range []error{
			unchanged("A UPS's name", have.Name, u.name),
			unchanged("A UPS's driver", have.Driver, u.driver),
			unchanged("Where a UPS is plugged in", have.Port, u.port),
			unchanged("Whether a UPS is shared", have.SharePassword != "", u.shared),
		} {
			if err != nil {
				return offered, err
			}
		}
		have.Description, have.Powers, have.ShutdownAfter = u.description, u.powers, u.shutdownAfter
	}
	for i, r := range remote {
		have := &c.Remote[i]
		for _, err := range []error{
			unchanged("A UPS's name", have.Name, r.name),
			unchanged("A UPS's name on its server", have.RemoteName, r.remoteName),
			unchanged("A UPS's server", have.Host, r.host),
			unchanged("A UPS's server's port", have.Port, r.hostPort),
		} {
			if err != nil {
				return offered, err
			}
		}
		have.Powers, have.ShutdownAfter = r.powers, r.shutdownAfter
	}
	return c, nil
}

// checkNUTDoc renders a document with stand-ins for the passwords it never
// carries, and for the racksail binary the agent finds, so a patch NUT
// wouldn't read is thrown away.
func checkNUTDoc(ctx context.Context, doc map[string]any) error {
	ups, err := readNUTList(doc, "ups")
	if err != nil {
		return err
	}
	remote, err := readNUTList(doc, "remote")
	if err != nil {
		return err
	}
	const standIn = "check"
	c := NUTConfig{Password: standIn}
	for _, u := range ups {
		d := UPSDevice{Name: u.name, Driver: u.driver, Port: u.port, Description: u.description, Powers: u.powers, ShutdownAfter: u.shutdownAfter}
		if u.shared {
			d.SharePassword = standIn
		}
		c.UPS = append(c.UPS, d)
	}
	for _, r := range remote {
		c.Remote = append(c.Remote, RemoteUPS{
			Name: r.name, RemoteName: r.remoteName, Host: r.host, Port: r.hostPort, User: standIn, Password: standIn,
			Powers: r.powers, ShutdownAfter: r.shutdownAfter,
		})
	}
	_, err = c.Render(racksailPrograms[0])
	return err
}

// patchNUT has the hooks at system.nut.config patch how NUT watches the
// UPSes.
func (m *Module) patchNUT(ctx context.Context, c NUTConfig) (NUTConfig, []system.Effect, error) {
	doc, res, err := m.patchConfig(ctx, "nut", nutDoc(c))
	if err != nil {
		return c, nil, err
	}
	patched, err := fromNUTDoc(doc, c)
	if err != nil {
		return c, nil, err
	}
	return patched, res.Effects(nutDir), nil
}
