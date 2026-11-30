package cluster

import (
	"context"
	"encoding/json"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
)

// machineKind is the virtual machines module's machines. The ISO library
// their CD drives take images from is kept on the panel's own server, and
// so are the bridges their network cards are on, which the Network module
// makes there alone. A machine with either runs there: placement keeps it
// there, and one can't be put on another server, or be given them there.
const machineKind = "vms.machine"

// panelOnly says what keeps a machine of spec on the panel's own server,
// or "" when it can run on any server with the vms role.
func panelOnly(spec json.RawMessage) (name, reason string) {
	var s struct {
		Name     string            `json:"name"`
		Media    []json.RawMessage `json:"media"`
		Networks []json.RawMessage `json:"networks"`
	}
	if json.Unmarshal(spec, &s) != nil {
		return "", ""
	}
	switch {
	case len(s.Media) > 0:
		return s.Name, "the ISO images in its CD drives are in the library on the panel's own server"
	case len(s.Networks) > 0:
		return s.Name, "its network cards are on bridges, which the Network module makes on the panel's own server alone"
	}
	return s.Name, ""
}

// checkMachine refuses a machine on another server of the cluster with ISO
// images in its CD drives or network cards.
func (m *Module) checkMachine(ctx context.Context, c *hooks.Context) error {
	ch := c.Change
	if ch == nil || ch.Server == "" || (ch.Op != changeset.OpCreate && ch.Op != changeset.OpUpdate) {
		return nil
	}
	name, reason := panelOnly(ch.After)
	if reason == "" {
		return nil
	}
	server := string(ch.Server)
	if rd := readerOf(ctx, m.services()); rd != nil {
		server = serverLabel(ctx, rd, ch.Server)
	}
	return ErrMachineElsewhere.New("machine", name, "server", server, "reason", reason)
}
