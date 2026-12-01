package databases

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// owner is how the module's hooks are named.
const owner = "module:databases"

// configServices are the configuration points other modules and add-ons
// patch servers' settings at. A patch may only set settings from the
// engine's allowlist, and never turn back on what keeps a server's files
// and clients apart.
func configServices() []hooks.ConfigService {
	check := func(family string) func(ctx context.Context, doc map[string]any) error {
		return func(ctx context.Context, doc map[string]any) error {
			raw, ok := doc["settings"].(map[string]any)
			if !ok {
				return fmt.Errorf("the configuration has no settings")
			}
			settings := map[string]string{}
			for k, v := range raw {
				settings[k] = fmt.Sprint(v)
			}
			return checkSettings(family, settings)
		}
	}
	notOn := func(path string) hooks.Invariant {
		return hooks.Invariant{
			Path: path, Description: "stays off",
			Looser: func(before, after any) bool {
				switch fmt.Sprint(after) {
				case "<nil>", "0", "OFF", "off", "false":
					return false
				}
				return true
			},
		}
	}
	return []hooks.ConfigService{
		{
			Point: "system." + configMySQL + ".server", Description: "Patches to MariaDB, MySQL and Percona server settings.",
			Check: check("mysql"), Invariants: []hooks.Invariant{notOn("settings.local_infile")},
		},
		{
			Point: "system." + configPostgreSQL + ".server", Description: "Patches to PostgreSQL server settings.",
			Check: check("postgresql"),
		},
	}
}

// Hooks implements modules.HookProvider.
func (m *Module) Hooks(svc *modules.Services) []hooks.Registration {
	m.use(svc)
	if svc != nil && svc.Hooks != nil && svc.Hooks.Registry != nil {
		for _, c := range configServices() {
			if _, ok := svc.Hooks.Registry.ConfigService(c.Point); !ok {
				if err := svc.Hooks.Registry.DeclareConfig(c); err != nil && svc.Log != nil {
					svc.Log.Error("declaring a configuration point", "point", c.Point, "error", err)
				}
			}
		}
	}
	plan := func(kind, op string, fn func(ctx context.Context, c *hooks.Context) error) hooks.Registration {
		return hooks.Registration{
			Point: hooks.KindPoint(kind, op, changeset.StagePlan), Kind: hooks.Modify, Owner: owner,
			Failure: hooks.Block, Deadline: 5 * time.Second, OnModify: fn,
		}
	}
	// Only standby pairs place servers' replicas.
	regs := []hooks.Registration{plan(Server.Name(), "update", carryReplica)}
	for _, op := range []string{"create", "update"} {
		regs = append(regs, hooks.Registration{
			Point: hooks.KindPoint(Server.Name(), op, changeset.StageValidate), Kind: hooks.Validate, Owner: owner, Label: "Databases",
			Security: true, Failure: hooks.Block, OnValidate: checkReplica,
		})
	}
	for _, op := range []string{"create", "update", "delete"} {
		regs = append(regs,
			plan(Server.Name(), op, m.serverOpenings),
			plan(User.Name(), op, m.userOpenings),
			plan(Adminer.Name(), op, m.adminerEdge),
		)
	}
	regs = append(regs,
		plan(Database.Name(), "delete", m.dropGrants),
		plan(Server.Name(), "delete", m.deleteContents),
		hooks.Registration{
			Point: hooks.KindPoint(User.Name(), "update", changeset.StageApplied), Kind: hooks.Observe, Owner: owner,
			OnObserve: m.rotated,
		},
	)
	return regs
}

// openings are a server's openings in the firewall: its port, from the
// networks its users may connect from, while it takes remote clients. The
// firewall the network module keeps is the panel's own server's, so a
// server running on another server of a cluster has none there: the
// cluster opens its port in that server's firewall (ClusterPorts).
func openings(ctx context.Context, rd store.Reader, srv *store.Object[ServerSpec, ServerStatus]) ([]capabilities.FirewallOpening, error) {
	if srv.Deleted() || !srv.Spec.RemoteAccess || srv.Spec.Port == 0 || srv.Server != "" {
		return nil, nil
	}
	users, err := listOf(ctx, rd, User, map[string]string{"onServer": string(srv.ID)})
	if err != nil {
		return nil, err
	}
	var hosts []string
	for _, u := range users {
		hosts = append(hosts, u.Spec.RemoteHosts...)
	}
	from, err := remotePrefixes(hosts)
	if err != nil || len(from) == 0 {
		return nil, err
	}
	return []capabilities.FirewallOpening{{
		Name: "clients", Protocol: "tcp", Port: uint16(srv.Spec.Port), From: from,
		Description: engineTitle(srv.Spec.Engine, srv.Spec.Version) + " server " + srv.Spec.Name + " for its remote users",
	}}, nil
}

// keepOpenings makes a server's firewall openings what its users need.
// Without the firewall, a server that needs no openings goes ahead, since
// it never had any; one that needs them can't take remote users.
func (m *Module) keepOpenings(ctx context.Context, c *hooks.Context, server store.ID) error {
	svc := m.services()
	if svc == nil {
		return nil
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	srv, err := Server.Get(ctx, rd, server)
	if store.ErrNotFound.Is(err) {
		return nil
	}
	if err != nil {
		return err
	}
	want, err := openings(ctx, rd, srv)
	if err != nil {
		return err
	}
	fw, err := capabilities.Firewall.Get(svc.Capabilities)
	if err != nil {
		if len(want) == 0 {
			return nil
		}
		return err
	}
	have, err := fw.Openings(ctx, rd, server)
	if err != nil {
		return err
	}
	if sameOpenings(have, want) {
		return nil
	}
	var changes []changeset.Change
	if len(want) == 0 {
		changes, err = fw.Close(ctx, rd, server)
	} else {
		changes, err = fw.Open(ctx, rd, capabilities.OpeningsRequest{Owner: capabilities.OwnerOf(&store.Resource{Meta: srv.Meta}), Openings: want})
	}
	if err != nil {
		return err
	}
	return capabilities.Contribute(c.ChangeSet, changes)
}

func sameOpenings(a, b []capabilities.FirewallOpening) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return (len(a) == 0 && len(b) == 0) || string(x) == string(y)
}

// serverOpenings keeps a server's openings as its settings change.
func (m *Module) serverOpenings(ctx context.Context, c *hooks.Context) error {
	for _, i := range c.Changes {
		if err := m.keepOpenings(ctx, c, c.ChangeSet.Changes[i].ID); err != nil {
			return err
		}
	}
	return nil
}

// userOpenings keeps the openings of a user's server as the user's remote
// hosts change.
func (m *Module) userOpenings(ctx context.Context, c *hooks.Context) error {
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		var before, after UserSpec
		_ = json.Unmarshal(ch.Before, &before)
		_ = json.Unmarshal(ch.After, &after)
		if ch.Op == changeset.OpDelete {
			after = UserSpec{Server: before.Server}
		}
		if slices.Equal(before.RemoteHosts, after.RemoteHosts) {
			continue
		}
		server := after.Server
		if server == "" {
			server = before.Server
		}
		if err := m.keepOpenings(ctx, c, server); err != nil {
			return err
		}
	}
	return nil
}

// adminerEdge publishes Adminer through the edge, and takes it off when
// Adminer goes. Without the edge Adminer runs unpublished, and opening a
// database in it says so.
func (m *Module) adminerEdge(ctx context.Context, c *hooks.Context) error {
	svc := m.services()
	if svc == nil {
		return nil
	}
	edge, err := capabilities.Edge.Get(svc.Capabilities)
	if err != nil {
		return nil
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		var changes []changeset.Change
		if ch.Op == changeset.OpDelete {
			changes, err = edge.Unpublish(ctx, rd, ch.ID)
		} else {
			var spec AdminerSpec
			if err := json.Unmarshal(ch.After, &spec); err != nil {
				return err
			}
			var plan capabilities.PublishPlan
			plan, err = edge.Publish(ctx, rd, capabilities.PublishRequest{
				Owner:        capabilities.Owner{ID: ch.ID, Kind: ch.Kind, Scope: ch.Scope},
				Publications: []capabilities.EdgePublication{adminerPublication(spec)},
			})
			changes = plan.Changes
		}
		if err != nil {
			return err
		}
		if err := capabilities.Contribute(c.ChangeSet, changes); err != nil {
			return err
		}
	}
	return nil
}

// dropGrants takes a deleted database out of its users' grants, in the
// same change set, so no user keeps access to a database that is gone and
// undoing the delete puts both back. Users the person deleting it may not
// change, such as the server's own when an account's owner deletes one of
// the account's databases, keep the grant in their settings, where it does
// nothing while the database is gone: the server forgets the database's
// privileges as it drops it.
func (m *Module) dropGrants(ctx context.Context, c *hooks.Context) error {
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	var changes []changeset.Change
	for _, i := range c.Changes {
		db := c.ChangeSet.Changes[i].ID
		users, err := usersOf(ctx, rd, db)
		if err != nil {
			return err
		}
		for _, u := range users {
			if !mayDo(ctx, u.Meta, "update") {
				continue
			}
			spec := u.Spec
			spec.Grants = slices.DeleteFunc(slices.Clone(spec.Grants), func(g Grant) bool { return g.Database == db })
			raw, err := json.Marshal(spec)
			if err != nil {
				return err
			}
			changes = append(changes, changeset.Change{Op: changeset.OpUpdate, Kind: User.Name(), ID: u.ID, Spec: raw, Labels: maps.Clone(u.Labels)})
		}
	}
	return capabilities.Contribute(c.ChangeSet, changes)
}

// deleteContents deletes a server's databases and users with it, in the
// same change set, so its preview lists every database that goes with the
// server and undoing the delete brings them all back. Those the change set
// deletes already, as removing the module does, aren't added again.
func (m *Module) deleteContents(ctx context.Context, c *hooks.Context) error {
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	deleting := map[store.ID]bool{}
	for _, ch := range c.ChangeSet.Changes {
		if ch.Op == changeset.OpDelete {
			deleting[ch.ID] = true
		}
	}
	var changes []changeset.Change
	for _, i := range c.Changes {
		server := c.ChangeSet.Changes[i].ID
		users, err := listOf(ctx, rd, User, map[string]string{"onServer": string(server)})
		if err != nil {
			return err
		}
		for _, u := range users {
			if !deleting[u.ID] {
				changes = append(changes, changeset.Change{Op: changeset.OpDelete, Kind: User.Name(), ID: u.ID})
			}
		}
		dbs, err := listOf(ctx, rd, Database, map[string]string{"onServer": string(server)})
		if err != nil {
			return err
		}
		for _, db := range dbs {
			if !deleting[db.ID] {
				changes = append(changes, changeset.Change{Op: changeset.OpDelete, Kind: Database.Name(), ID: db.ID})
			}
		}
	}
	return capabilities.Contribute(c.ChangeSet, changes)
}

// rotated publishes that a user's password changed, which apps that keep
// it, such as a site's configuration, follow to pick the new one up.
func (m *Module) rotated(ctx context.Context, c *hooks.Context) {
	svc := m.services()
	if svc == nil || svc.Events == nil {
		return
	}
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		var before, after UserSpec
		if json.Unmarshal(ch.Before, &before) != nil || json.Unmarshal(ch.After, &after) != nil || passwordRef(before) == passwordRef(after) {
			continue
		}
		publish(ctx, svc, events.Event{
			Type: EventPasswordRotated, Severity: events.SeverityInfo, Subject: ch.ID, Kind: ch.Kind, Scope: ch.Scope,
			Actor: c.ChangeSet.Actor, ChangeSet: c.ChangeSet.ID, Message: "The password of the database user " + after.Username + " changed.",
		}, PasswordRotated{Username: after.Username, Owner: ch.Labels[capabilities.OwnerLabel]})
	}
}
