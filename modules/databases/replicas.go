package databases

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A database server of a cluster keeps a replica on another server of it
// when a standby pair has it keep one there (ServerSpec.Replica): MariaDB
// servers by GTID replication and PostgreSQL ones by streaming
// replication. The server keeps binary logs, or WAL in a replication slot,
// for the replica, and a user the replica signs in as from that server
// alone, over TLS, which its reconcile makes. The replica runs under the
// server's own name, read-only, as a system user of its own, so once a
// failover promotes it the server runs on from it where the pair places
// it next. The replica itself is the standby pair's to seed, check and
// promote, through the module's provisioning (capabilities.DatabaseReplicas).

// replicationUser is who replicas sign in to their server as.
const replicationUser = "racksail_replica"

// catchUpSeconds is how long a replica may take to catch up with its
// server, which stopped taking writes, before it takes over.
const catchUpSeconds = 120

// Replication is what a server's configuration says of its replication.
type Replication struct {
	// ID tells the servers of a replication apart, by the server of the
	// cluster each runs on: MariaDB's server_id.
	ID uint32 `json:"id" doc:"What tells the server apart from its replica or its source: MariaDB's server_id"`
	// Replicas are the addresses the server's replicas connect from.
	Replicas []string `json:"replicas,omitempty" doc:"The addresses the server's replicas connect from"`
	// Source is the server a replica follows.
	Source *ReplicaSource `json:"source,omitempty" doc:"The server the replica follows"`
}

// ReplicaSource is where a replica follows its server.
type ReplicaSource struct {
	Host     string `json:"host" doc:"The address of the server the replica follows"`
	Port     int    `json:"port" doc:"The port it listens on"`
	Password string `json:"password" doc:"The password the replica signs in with"`
	// Slot is the replication slot a PostgreSQL server keeps its
	// replica's WAL in.
	Slot string `json:"slot,omitempty" doc:"The replication slot a PostgreSQL server keeps the replica's WAL in"`
}

var (
	slotPattern = lazyregexp.New(`^[a-z0-9_]{1,63}$`)
	gtidPattern = lazyregexp.New(`^(?:[0-9]{1,10}-[0-9]{1,10}-[0-9]{1,20}(?:,[0-9]{1,10}-[0-9]{1,10}-[0-9]{1,20})*)?$`)
	lsnPattern  = lazyregexp.New(`^[0-9A-F]{1,8}/[0-9A-F]{1,8}$`)
)

// check checks a replication of a server's configuration.
func (r *Replication) check(s ServerRef) error {
	if !s.engine().replicates() {
		return fmt.Errorf("%s servers don't keep replicas", s.engine().Title)
	}
	if r.ID == 0 {
		return errors.New("a replication needs the server's ID")
	}
	for _, a := range r.Replicas {
		if _, err := netip.ParseAddr(a); err != nil {
			return fmt.Errorf("replica address %q", a)
		}
	}
	if src := r.Source; src != nil {
		if err := src.check(); err != nil {
			return err
		}
	}
	return nil
}

func (src ReplicaSource) check() error {
	if _, err := netip.ParseAddr(src.Host); err != nil {
		return fmt.Errorf("source address %q", src.Host)
	}
	if src.Port <= 0 || src.Port > 65535 {
		return fmt.Errorf("source port %d", src.Port)
	}
	if err := checkReplicaPassword(src.Password); err != nil {
		return err
	}
	if src.Slot != "" && !slotPattern.MatchString(src.Slot) {
		return fmt.Errorf("replication slot %q", src.Slot)
	}
	return nil
}

// addr is where the source listens, as replicas report it.
func (src ReplicaSource) addr() string {
	return netip.AddrPortFrom(netip.MustParseAddr(src.Host), uint16(src.Port)).String()
}

// replicaNetworks are the hosts replicas connect from, as networks.
func (r *Replication) replicaNetworks() []netip.Prefix {
	var out []netip.Prefix
	for _, a := range r.Replicas {
		if addr, err := netip.ParseAddr(a); err == nil {
			addr = addr.Unmap()
			out = append(out, netip.PrefixFrom(addr, addr.BitLen()))
		}
	}
	slices.SortFunc(out, func(a, b netip.Prefix) int { return a.Addr().Compare(b.Addr()) })
	return slices.Compact(out)
}

// replicationID is the server_id of the database servers running on a
// server of the cluster: distinct for each, and never zero, which MariaDB
// takes for no replication.
func replicationID(server store.ID) uint32 {
	return crc32.ChecksumIEEE([]byte("racksail-replication:"+string(server)))%(1<<31-1) + 1
}

// slotName is the replication slot a PostgreSQL server keeps its
// replica's WAL in.
func slotName(s ServerRef) string { return "racksail_" + strings.ReplaceAll(s.Name, "-", "_") }

// replicaConf is where a PostgreSQL replica reads which server it follows.
func (s ServerRef) replicaConf() string { return s.ConfigDir() + "/replica.conf" }

// replicaMark records that a replica was seeded from its server, and from
// where; it goes once the replica is promoted.
func replicaMark(s ServerRef) string { return s.Root() + "/replica" }

// mysqlReplication adds what a MariaDB server keeps a replica with, or
// follows its server with: binary logs, which a replica keeps too, so it
// can be followed in turn once it takes over, and read_only on a replica.
func mysqlReplication(c ServerConfig, settings map[string]string) {
	r := c.Replication
	if r == nil {
		return
	}
	s := c.Server
	settings["server_id"] = strconv.FormatUint(uint64(r.ID), 10)
	settings["log_bin"] = s.LogDir() + "/binlog"
	settings["relay_log"] = s.LogDir() + "/relay"
	settings["binlog_format"] = "ROW"
	settings["log_slave_updates"] = "ON"
	// With a binary log, only a superuser may make triggers and functions
	// unless this is on, since they could do something else on a replica.
	// Here the log has the rows they changed, so none runs there again.
	settings["log_bin_trust_function_creators"] = "ON"
	// A replica that falls behind for less than a week catches up from
	// the binary logs; one that falls further is seeded anew.
	settings["binlog_expire_logs_seconds"] = "604800"
	if r.Source != nil {
		settings["read_only"] = "ON"
	}
}

// postgresReplication adds what a PostgreSQL server keeps a replica with,
// or follows its server with: WAL for the replica, whose slot keeps at most
// what fits in a few gigabytes, so a replica gone for long doesn't fill the
// disk, and on a replica where it reads the server it follows.
func postgresReplication(c ServerConfig, settings map[string]string) {
	r := c.Replication
	if r == nil {
		return
	}
	settings["wal_level"] = "replica"
	settings["max_wal_senders"] = "10"
	settings["max_replication_slots"] = "10"
	settings["max_slot_wal_keep_size"] = "4GB"
	settings["hot_standby"] = "on"
	if r.Source != nil {
		settings["include_if_exists"] = c.Server.replicaConf()
	}
}

// renderReplicaConf renders where a PostgreSQL replica follows its server.
func renderReplicaConf(c ServerConfig) []byte {
	src := c.Replication.Source
	var b bytes.Buffer
	b.WriteString(system.GeneratedHeader + "\n")
	fmt.Fprintf(&b, "primary_conninfo = 'host=%s port=%d user=%s password=%s sslmode=require application_name=%s'\n",
		src.Host, src.Port, replicationUser, src.Password, c.Server.Name)
	if src.Slot != "" {
		fmt.Fprintf(&b, "primary_slot_name = '%s'\n", src.Slot)
	}
	return b.Bytes()
}

// replicaHost is the server of the cluster a database server keeps its
// replica on, the panel's own for "", and whether it keeps one: the one
// its spec places it on, unless it runs there itself, as once a failover
// placed it there.
func replicaHost(srv *store.Object[ServerSpec, ServerStatus]) (store.ID, bool) {
	r := srv.Spec.Replica
	if r == nil || r.On == srv.Server || !mustEngine(srv.Spec.Engine).replicates() || srv.Spec.Port == 0 {
		return "", false
	}
	return r.On, true
}

// replicaRef is how a server's replica runs: under the server's own name,
// as a system user of its own.
func replicaRef(ref ServerRef) ServerRef {
	ref.Replica = ref.Account != ""
	return ref
}

// replicationRef is where the module keeps the password a server's
// replicas sign in with, which stays the server's for good: PostgreSQL's
// replicas carry the role it belongs to wherever they take over.
func replicationRef(server store.ID) secrets.Ref { return secrets.NewRef(server, "replication") }

// replicationPassword returns the password a server's replicas sign in
// with, making it the first time.
func (m *Module) replicationPassword(ctx context.Context, server store.ID) (string, error) {
	svc := m.services()
	if svc == nil || svc.Secrets == nil {
		return "", errors.New("the databases module can't keep passwords before it starts")
	}
	ref := replicationRef(server)
	pw, err := svc.Secrets.Get(ctx, ref)
	if err == nil {
		return string(pw), nil
	}
	if !secrets.ErrNotFound.Is(err) {
		return "", err
	}
	made, err := newPassword()
	if err != nil {
		return "", err
	}
	return made, svc.Secrets.Put(ctx, ref, []byte(made))
}

// replication is how a server keeps its replica, for its configuration and
// its reconcile: nil while it keeps none, or while the cluster doesn't know
// where the server it keeps one on is, which a pair of a server that left
// the cluster names.
func (v clusterView) replication(srv *store.Object[ServerSpec, ServerStatus]) *Replication {
	on, ok := replicaHost(srv)
	if !ok {
		return nil
	}
	addr, ok := v.addrs[on]
	if !ok {
		return nil
	}
	return &Replication{ID: replicationID(srv.Server), Replicas: []string{addr.String()}}
}

// replicationSteps are what a server that keeps a replica does besides
// running: let the replica sign in, and keep its WAL on PostgreSQL. In a
// cluster, a server that keeps none lets none in, so a slot left from a
// replica it kept keeps no WAL.
func (m *Module) replicationSteps(ctx context.Context, sec secrets.Reader, srv *store.Object[ServerSpec, ServerStatus], ref ServerRef, r *Replication, joined bool) ([]agent.Step, error) {
	if !ref.engine().replicates() || ref.Port == 0 {
		return nil, nil
	}
	in := ReplicationInput{Server: ref, Slot: slotIf(ref)}
	if r == nil {
		if !joined {
			return nil, nil
		}
		return []agent.Step{EnsureReplication.Titled("Let no replica of "+ref.Name+" follow it", in)}, nil
	}
	if sec == nil {
		return nil, fmt.Errorf("the password the replica of %s signs in with can't be read here", ref.Name)
	}
	pw, err := sec.Get(ctx, replicationRef(srv.ID))
	if err != nil {
		return nil, fmt.Errorf("the password the replica of %s signs in with: %w", ref.Name, err)
	}
	in.Hosts, in.Password = r.Replicas, string(pw)
	return []agent.Step{EnsureReplication.Titled("Let the replica of "+ref.Name+" follow it", in)}, nil
}

// slotIf is a server's replication slot, for PostgreSQL alone.
func slotIf(ref ServerRef) string {
	if ref.Engine == enginePostgreSQL {
		return slotName(ref)
	}
	return ""
}

// dropReplicas removes the replica a server kept on a server of the
// cluster it keeps none on any more, or every replica it kept once it is
// deleted, and returns where it keeps one now. A replica on a server that
// doesn't answer stays until a later reconcile removes it, as the server's
// own reconcile doesn't fail over it; one on a server that left the
// cluster went with it.
func (m *Module) dropReplicas(ctx context.Context, obj *store.Object[ServerSpec, ServerStatus], ex reconcile.Executor) *ReplicaPlace {
	var now *ReplicaPlace
	var gone []store.ID
	if p := obj.Status.Replica; p != nil {
		gone = append(gone, p.On)
	}
	if on, ok := replicaHost(obj); ok && obj.Deleted() {
		gone = append(gone, on)
	} else if ok {
		now = &ReplicaPlace{On: on}
	}
	gone = slices.DeleteFunc(gone, func(on store.ID) bool { return (now != nil && on == now.On) || on == obj.Server })
	if len(gone) == 0 {
		return now
	}
	slices.Sort(gone)
	svc := m.services()
	se, ok := ex.(reconcile.ServerExecutor)
	if !ok || svc == nil || svc.Store == nil {
		return obj.Status.Replica
	}
	ref, err := refFor(ctx, svc.Store, obj, true)
	if err != nil {
		return obj.Status.Replica
	}
	v := m.cluster(ctx, svc.Store)
	for _, on := range slices.Compact(gone) {
		if _, ok := v.addrs[on]; !ok {
			continue
		}
		there, err := se.OnServer(ctx, on)
		if err == nil {
			_, err = there.Run(ctx, removeServer(replicaRef(ref)).Steps)
		}
		if err != nil {
			if svc.Log != nil {
				svc.Log.Warn("removing a database server's replica", "server", obj.Spec.Name, "on", on, "error", err)
			}
			return obj.Status.Replica
		}
	}
	return now
}

var _ capabilities.DatabaseReplicas = (*provisioning)(nil)

// ReplicaChanges implements capabilities.DatabaseReplicas. A server that
// can't keep a replica, as one that switched to MySQL, keeps none, and its
// reconcile removes the one it kept.
func (p *provisioning) ReplicaChanges(ctx context.Context, rd store.Reader, servers []store.ID, on store.ID) ([]changeset.Change, []store.ID, error) {
	return p.replicaChanges(ctx, rd, func(srv *store.Object[ServerSpec, ServerStatus]) (*ReplicaPlace, bool) {
		if slices.Contains(servers, srv.ID) {
			if srv.Server == on {
				return nil, true
			}
			return &ReplicaPlace{On: on}, true
		}
		return nil, keepsOn(srv, on)
	})
}

// NoReplicaChanges implements capabilities.DatabaseReplicas.
func (p *provisioning) NoReplicaChanges(ctx context.Context, rd store.Reader, on store.ID) ([]changeset.Change, error) {
	changes, _, err := p.replicaChanges(ctx, rd, func(srv *store.Object[ServerSpec, ServerStatus]) (*ReplicaPlace, bool) {
		return nil, keepsOn(srv, on)
	})
	return changes, err
}

// keepsOn reports whether a server's spec places its replica on a server of
// the cluster.
func keepsOn(srv *store.Object[ServerSpec, ServerStatus], on store.ID) bool {
	return srv.Spec.Replica != nil && srv.Spec.Replica.On == on
}

// checkReplica refuses a change that places a server's replica, or moves
// it, unless it is a standby pair's: one the panel's own code asked for as
// it is, as a pair does through ReplicaChanges, rather than one from
// outside it or one a hook wrote in, that places the replica on a server
// a standby pair joins with the one the server runs on. A server keeping a
// replica listens on the network and lets the replica's server in, which
// nobody else may open, and what the panel's own code builds from what
// others wrote, such as a recipe, may carry a place no pair chose. A
// change that sends the replica back as it is passes, as does one placing
// it on the server it runs on, which keeps none, and carryReplica keeps it
// through one that leaves it out and through an undo.
func (m *Module) checkReplica(ctx context.Context, c *hooks.Context) error {
	ch := c.Change
	if ch == nil {
		return nil
	}
	after, err := placeIn(ch.After, ch.Server)
	if err != nil || after == nil {
		return err
	}
	var before *ReplicaPlace
	if ch.Op != changeset.OpCreate {
		if before, err = placeIn(ch.Before, ch.Server); err != nil {
			return err
		}
	}
	if samePlace(before, after) || undoing(c.ChangeSet, ch) {
		return nil
	}
	if !hooks.FromPanel(ctx, ch) {
		return ErrReplicaManaged.New()
	}
	if c.Requested != nil {
		asked, err := placeIn(c.Requested.After, ch.Server)
		if err != nil {
			return err
		}
		if !samePlace(asked, after) {
			return ErrReplicaManaged.New()
		}
	}
	paired, err := m.paired(ctx, ch.Server, after.On)
	if err != nil {
		return err
	}
	if !paired {
		return ErrReplicaManaged.New()
	}
	return nil
}

// paired reports whether a standby pair joins two servers of the cluster,
// as the change set being planned leaves the pairs.
func (m *Module) paired(ctx context.Context, a, b store.ID) (bool, error) {
	svc := m.services()
	if svc == nil || svc.Capabilities == nil {
		return false, nil
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		rd = svc.Store
	}
	return capabilities.StandbyPaired(ctx, svc.Capabilities, rd, a, b)
}

// undoing reports whether a change is one an undo asked for, which puts
// back what the change set it undoes changed.
func undoing(cs *changeset.ChangeSet, ch *changeset.ResourceChange) bool {
	return cs != nil && cs.UndoOf != "" && ch.Source == changeset.RequestSource
}

// carryReplica keeps where a server keeps its replica through changes that
// aren't a standby pair's to make it: one from outside the panel's own code
// that leaves it out, as a client that sends back only what it may set
// does, and an undo, which puts back what the change set it undoes changed
// but not where a pair placed the replica since, nor where one placed it
// then, which may have gone with its pair. A server an undo brings back
// keeps none until its pair places one again. A place on the server the
// server runs on is none, so a change sending one leaves the replica out,
// as a form does that sends every field it shows.
func carryReplica(ctx context.Context, c *hooks.Context) error {
	for _, i := range c.Changes {
		ch := &c.ChangeSet.Changes[i]
		if ch.Op != changeset.OpCreate && ch.Op != changeset.OpUpdate {
			continue
		}
		var before *ReplicaPlace
		if ch.Op == changeset.OpUpdate {
			var err error
			if before, err = placeIn(ch.Before, ch.Server); err != nil {
				return err
			}
		}
		sent, err := replicaIn(ch.After)
		if err != nil {
			return err
		}
		after, err := placeIn(ch.After, ch.Server)
		if err != nil {
			return err
		}
		keep := after
		switch {
		case undoing(c.ChangeSet, ch):
			keep = before
		case ch.Op == changeset.OpUpdate && !hooks.FromPanel(ctx, ch) && after == nil:
			keep = before
		}
		if samePlace(keep, sent) {
			continue
		}
		var spec map[string]json.RawMessage
		if err := json.Unmarshal(ch.After, &spec); err != nil {
			return err
		}
		if keep == nil {
			delete(spec, "replica")
		} else if spec["replica"], err = json.Marshal(keep); err != nil {
			return err
		}
		if ch.After, err = json.Marshal(spec); err != nil {
			return err
		}
	}
	return nil
}

// replicaIn reads where a server's spec, as a change carries it, places
// its replica.
func replicaIn(raw json.RawMessage) (*ReplicaPlace, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var spec struct {
		Replica *ReplicaPlace `json:"replica"`
	}
	if err := json.Unmarshal(raw, &spec); err != nil {
		return nil, err
	}
	return spec.Replica, nil
}

// placeIn reads where a change places the replica of a server running on
// server. A place on that server itself is none, as replicaHost has it.
func placeIn(raw json.RawMessage, server store.ID) (*ReplicaPlace, error) {
	r, err := replicaIn(raw)
	if err != nil || r == nil || r.On != server {
		return r, err
	}
	return nil, nil
}

// samePlace reports whether two places of a replica are the same, none
// being one of them.
func samePlace(a, b *ReplicaPlace) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}

// replicaChanges has each server place its replica where place says, for
// those place picks.
func (p *provisioning) replicaChanges(ctx context.Context, rd store.Reader, place func(*store.Object[ServerSpec, ServerStatus]) (*ReplicaPlace, bool)) ([]changeset.Change, []store.ID, error) {
	var changes []changeset.Change
	var kept []store.ID
	var walkErr error
	err := eachServer(ctx, rd, func(srv *store.Object[ServerSpec, ServerStatus]) {
		if walkErr != nil {
			return
		}
		want, picked := place(srv)
		if !picked {
			return
		}
		if !mustEngine(srv.Spec.Engine).replicates() || srv.Spec.Port == 0 {
			want = nil
		} else if want != nil {
			// The password comes first, so the reconcile the change asks
			// for reads it.
			if _, err := p.m.replicationPassword(ctx, srv.ID); err != nil {
				walkErr = err
				return
			}
			kept = append(kept, srv.ID)
		}
		if (srv.Spec.Replica == nil) == (want == nil) && (want == nil || *srv.Spec.Replica == *want) {
			return
		}
		spec := srv.Spec
		spec.Replica = want
		raw, err := json.Marshal(spec)
		if err != nil {
			walkErr = err
			return
		}
		changes = append(changes, changeset.Change{Op: changeset.OpUpdate, Kind: Server.Name(), ID: srv.ID, Spec: raw, Revision: srv.Revision})
	})
	if err == nil {
		err = walkErr
	}
	return changes, kept, err
}

// replicaContext is what working on a server's replica needs: the server,
// how it and its replica run, and the agents of where each does.
type replicaContext struct {
	srv     *store.Object[ServerSpec, ServerStatus]
	ref     ServerRef
	replica ServerRef
	// on is the server of the cluster the replica runs on, the panel's
	// own for "".
	on  store.ID
	dst agent.Client
	out capabilities.DatabaseReplica
}

// replicaOf reads a server and reaches the server of the cluster its
// replica runs on.
func (p *provisioning) replicaOf(ctx context.Context, rd store.Reader, id store.ID) (*replicaContext, error) {
	srv, err := Server.Get(ctx, rd, id)
	if err != nil {
		return nil, err
	}
	on, ok := replicaHost(srv)
	rc := &replicaContext{srv: srv, on: on}
	rc.out = capabilities.DatabaseReplica{Server: srv.ID, Name: srv.Spec.Name, Engine: srv.Spec.Engine, On: rc.on, State: capabilities.ReplicaMissing, CheckedAt: time.Now().UTC()}
	if !ok {
		return rc, ErrNoReplicaWanted.Wrap(capabilities.ErrNoReplica, "server", srv.Spec.Name)
	}
	if rc.ref, err = refFor(ctx, rd, srv, true); err != nil {
		return rc, err
	}
	rc.replica = replicaRef(rc.ref)
	if rc.dst, err = p.m.agentOn(ctx, rc.on); err != nil {
		return rc, err
	}
	return rc, nil
}

// read asks the replica how it stands.
func (rc *replicaContext) read(ctx context.Context) (ReplicaOutput, error) {
	st, err := ReadReplica.Call(ctx, rc.dst, ServerInput{Server: rc.replica}, agent.CallOptions{Owner: rc.srv.ID})
	if err != nil {
		return ReplicaOutput{}, err
	}
	rc.out.State, rc.out.LagSeconds, rc.out.Error = st.State, st.LagSeconds, st.Error
	return st, nil
}

// source is where a server's replica follows it from: the server's
// cluster address and port, with the password the replica signs in with.
func (p *provisioning) source(ctx context.Context, rd store.Reader, rc *replicaContext) (ReplicaSource, error) {
	addr, ok := p.m.cluster(ctx, rd).addrs[rc.srv.Server]
	if !ok {
		return ReplicaSource{}, ErrNoClusterAddress.New("server", rc.srv.Spec.Name)
	}
	pw, err := p.m.replicationPassword(ctx, rc.srv.ID)
	if err != nil {
		return ReplicaSource{}, err
	}
	src := ReplicaSource{Host: addr.String(), Port: rc.srv.Spec.Port, Password: pw}
	if rc.ref.Engine == enginePostgreSQL {
		src.Slot = slotName(rc.ref)
	}
	return src, src.check()
}

// ReplicaState implements capabilities.DatabaseReplicas. A replica that
// follows its server at an address the server doesn't listen on any more
// stands as broken, since a sync seeds it anew, so a standby pair's copy
// dumps its databases before the seed empties it.
func (p *provisioning) ReplicaState(ctx context.Context, rd store.Reader, id store.ID) (capabilities.DatabaseReplica, error) {
	rc, err := p.replicaOf(ctx, rd, id)
	if err != nil {
		return rc.outOrZero(), err
	}
	st, err := rc.read(ctx)
	if err != nil {
		return rc.out, err
	}
	if st.State == capabilities.ReplicaFollowing || st.State == capabilities.ReplicaConnecting {
		if src, err := p.source(ctx, rd, rc); err == nil && st.Source != src.addr() {
			rc.out.State, rc.out.LagSeconds = capabilities.ReplicaBroken, 0
			rc.out.Error = "it follows its server at " + st.Source + ", where the server doesn't listen any more"
		}
	}
	return rc.out, nil
}

func (rc *replicaContext) outOrZero() capabilities.DatabaseReplica {
	if rc == nil {
		return capabilities.DatabaseReplica{}
	}
	return rc.out
}

// SyncReplica implements capabilities.DatabaseReplicas. A replica that
// follows, or only lost its server for now, is left alone; any other is
// seeded anew.
func (p *provisioning) SyncReplica(ctx context.Context, rd store.Reader, id store.ID) (capabilities.DatabaseReplica, error) {
	rc, err := p.replicaOf(ctx, rd, id)
	if err != nil {
		return rc.outOrZero(), err
	}
	src, err := p.source(ctx, rd, rc)
	if err != nil {
		return rc.out, err
	}
	if st, err := rc.read(ctx); err == nil && st.Source == src.addr() &&
		(st.State == capabilities.ReplicaFollowing || st.State == capabilities.ReplicaConnecting) {
		return rc.out, nil
	}
	steps, err := p.m.replicaSteps(ctx, rd, rc, src)
	if err != nil {
		return rc.out, err
	}
	// The replica runs outside the server's reconcile, so turning the
	// module off or removing it reaches the server it runs on this way.
	if svc := p.m.services(); svc != nil && svc.Modules != nil {
		if err := svc.Modules.RanOn(ctx, p.m.Manifest().ID, rc.on); err != nil && svc.Log != nil {
			svc.Log.Warn("recording a server a database server's replica runs on", "server", rc.on, "error", err)
		}
	}
	if _, err := agent.Execute(ctx, rc.dst, steps, agent.CallOptions{Owner: rc.srv.ID}, nil); err != nil {
		rc.out.State, rc.out.Error = capabilities.ReplicaBroken, err.Error()
		return rc.out, ErrReplicaSeed.Wrap(err, "server", rc.srv.Spec.Name, "reason", err.Error())
	}
	_, err = rc.read(ctx)
	return rc.out, err
}

// replicaSteps install a server's engine on the server of the cluster its
// replica runs on, set the replica up there under the server's name, with
// the server's own settings, and seed it from the server. What ran there
// under the name stops first: a replica seeded anew, or the server itself
// as it ran there before, which may run as another user.
func (m *Module) replicaSteps(ctx context.Context, rd store.Reader, rc *replicaContext, src ReplicaSource) ([]agent.Step, error) {
	replica, name := rc.replica, rc.srv.Spec.Name
	if arch := m.archOf(ctx, rd, rc.on); arch != "" {
		if err := buildFor(replica, arch); err != nil {
			return nil, err
		}
	}
	steps, err := m.installSteps(ctx, rd, replica)
	if err != nil {
		return nil, err
	}
	owner := system.Owner{User: replica.OSUser(), Group: replica.OSUser()}
	slice, err := sliceUnit()
	if err != nil {
		return nil, err
	}
	cfg, _, err := m.serverConfig(ctx, rd, nil, rc.srv, replica)
	if err != nil {
		return nil, err
	}
	// Nobody connects to the replica but the agent until it takes over.
	cfg.Remote, cfg.Rules = false, nil
	cfg.Replication = &Replication{ID: replicationID(rc.on), Source: &src}
	unit, err := serverUnit(cfg, unitLimits(rc.srv.Spec))
	if err != nil {
		return nil, err
	}
	return append(steps,
		agent.DisableUnits.Titled("Stop what runs as "+name+" there", agent.UnitsInput{Names: []string{replica.Unit()}, IfPresent: true, Now: true}),
		agent.EnsureUser.Titled("Make the user the replica of "+name+" runs as", agent.EnsureUserInput{
			Name: replica.OSUser(), System: true, Home: "/nonexistent", Locked: true, Comment: "Racksail database server " + name,
		}),
		agent.EnsureDir.Titled("Make the directory of the replica of "+name, agent.EnsureDirInput{Path: replica.Root(), Mode: 0o755, Parents: true}),
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: replica.DataDir(), Mode: 0o700, Owner: owner}),
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: replica.LogDir(), Mode: 0o750, Owner: owner}),
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: replica.DumpDir(), Mode: 0o700}),
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: replica.StagingDir(), Mode: 0o700}),
		agent.EnsureUnit.Titled("Install the database servers' slice", agent.EnsureUnitInput{Name: serversSlice, Content: slice}),
		ConfigureServer.Titled("Configure the replica of "+name, ConfigureInput{Config: cfg}),
		agent.EnsureUnit.Titled("Install the unit of the replica of "+name, agent.EnsureUnitInput{Name: replica.Unit(), Content: unit}),
		agent.EnableUnits.Step(agent.UnitsInput{Names: []string{replica.Unit()}}),
		SeedReplica.Titled("Seed the replica of "+name+" from it", SeedInput{Server: replica, Source: src}),
	), nil
}

// archOf is the architecture of a server of the cluster, or "" when the
// cluster doesn't say.
func (m *Module) archOf(ctx context.Context, rd store.Reader, server store.ID) string {
	svc := m.services()
	if svc == nil {
		return ""
	}
	servers, err := capabilities.Servers.Get(svc.Capabilities)
	if err != nil {
		return ""
	}
	list, err := servers.Servers(ctx, rd)
	if err != nil {
		return ""
	}
	for _, s := range list {
		if s.ID == server {
			return s.Arch
		}
	}
	return ""
}

// PromoteReplica implements capabilities.DatabaseReplicas.
func (p *provisioning) PromoteReplica(ctx context.Context, rd store.Reader, id store.ID) (capabilities.DatabaseReplica, error) {
	rc, err := p.replicaOf(ctx, rd, id)
	if err != nil {
		return rc.outOrZero(), err
	}
	st, err := rc.read(ctx)
	if err != nil {
		return rc.out, err
	}
	opts := agent.CallOptions{Owner: rc.srv.ID}
	switch st.State {
	case capabilities.ReplicaMissing:
		return rc.out, ErrReplicaMissing.Wrap(capabilities.ErrNoReplica, "server", rc.srv.Spec.Name)
	case capabilities.ReplicaFollowing, capabilities.ReplicaConnecting:
		// A server that still answers takes no more writes, and its
		// replica catches up with what it wrote before it takes over; one
		// that doesn't answer has nothing more to write.
		src, err := p.m.agentOn(ctx, rc.srv.Server)
		if err != nil {
			break
		}
		lock, err := LockWrites.Call(ctx, src, LockInput{Server: rc.ref, Locked: true}, opts)
		if err != nil {
			break
		}
		if _, err := CatchUp.Call(ctx, rc.dst, CatchUpInput{Server: rc.replica, Position: lock.Position, Seconds: catchUpSeconds}, opts); err != nil {
			if _, uerr := LockWrites.Call(context.WithoutCancel(ctx), src, LockInput{Server: rc.ref}, opts); uerr != nil {
				err = errors.Join(err, uerr)
			}
			return rc.out, ErrReplicaBehind.Wrap(err, "server", rc.srv.Spec.Name, "reason", err.Error())
		}
		// Caught up, it holds all the server wrote, as one that follows.
		rc.out.State, rc.out.LagSeconds, rc.out.Error = capabilities.ReplicaFollowing, 0, ""
	}
	// A replica that took over already is promoted again, which finishes
	// what a promotion that broke off left.
	_, err = Promote.Call(ctx, rc.dst, ServerInput{Server: rc.replica}, opts)
	return rc.out, err
}

// UnlockServer implements capabilities.DatabaseReplicas.
func (p *provisioning) UnlockServer(ctx context.Context, rd store.Reader, id store.ID) error {
	srv, err := Server.Get(ctx, rd, id)
	if err != nil {
		return err
	}
	if !mustEngine(srv.Spec.Engine).replicates() {
		return nil
	}
	ref, err := refFor(ctx, rd, srv, true)
	if err != nil {
		return err
	}
	src, err := p.m.agentOn(ctx, srv.Server)
	if err != nil {
		return err
	}
	_, err = LockWrites.Call(ctx, src, LockInput{Server: ref}, agent.CallOptions{Owner: srv.ID})
	return err
}
