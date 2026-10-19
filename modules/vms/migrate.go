package vms

import (
	"context"
	"net/netip"
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// incusPort is where Incus answers other servers while a machine moves.
const incusPort = 8443

// cluster is the cluster module's servers, or why there are none.
func (m *Module) cluster() (capabilities.ClusterServers, error) {
	servers, err := capabilities.Servers.Get(capsOf(m.services()))
	if err != nil {
		return nil, ErrClusterNeeded.New("reason", reasonOf(err))
	}
	return servers, nil
}

// checkMigration finds the server a machine moves to and refuses a move
// that can't work: to a server that isn't there or doesn't answer, can't
// run virtual machines or has another architecture, a live move of a
// machine that can't move while it runs, or a machine with what stays on
// its server, its devices, media, extra disks or storage pool.
func (m *Module) checkMigration(ctx context.Context, rd store.Reader, obj *store.Object[MachineSpec, MachineStatus], in MigrateInput) (capabilities.ClusterServer, error) {
	servers, err := m.cluster()
	if err != nil {
		return capabilities.ClusterServer{}, err
	}
	list, err := servers.Servers(ctx, rd)
	if err != nil {
		return capabilities.ClusterServer{}, err
	}
	find := func(id store.ID) (capabilities.ClusterServer, bool) {
		i := slices.IndexFunc(list, func(s capabilities.ClusterServer) bool { return s.ID == id })
		if i < 0 {
			return capabilities.ClusterServer{}, false
		}
		return list[i], true
	}
	s := obj.Spec
	refuse := func(server, reason string) (capabilities.ClusterServer, error) {
		return capabilities.ClusterServer{}, ErrMigrate.New("machine", s.Name, "server", server, "reason", reason)
	}
	target, ok := find(in.Server)
	if !ok {
		return refuse(string(in.Server), "it isn't a server of the cluster")
	}
	source, ok := find(obj.Server)
	switch {
	case !ok:
		return refuse(target.Name, "the server it runs on isn't in the cluster")
	case target.ID == obj.Server:
		return refuse(target.Name, "it runs there already")
	case !target.Online:
		return refuse(target.Name, "the server doesn't answer")
	case s.Type == TypeVM && !target.KVM:
		return refuse(target.Name, "the server can't run virtual machines")
	case source.Arch != "" && target.Arch != "" && source.Arch != target.Arch:
		return refuse(target.Name, "the servers' processors are "+source.Arch+" and "+target.Arch)
	case !source.Address.IsValid():
		return refuse(target.Name, "the server it runs on has no address the others reach it at")
	case len(s.PCI) > 0 || len(s.USB) > 0:
		return refuse(target.Name, "devices of its server are passed through to it")
	case len(s.Media) > 0:
		return refuse(target.Name, "ISO images of its server's library are in its CD drives; take them out first")
	case len(s.Disks) > 1:
		return refuse(target.Name, "it has disks besides its root disk, which stay on its server")
	case s.StoragePool != "":
		return refuse(target.Name, "its disks are on a storage pool of its server")
	}
	if in.Live {
		switch {
		case s.Type != TypeVM || !s.LiveMigration:
			return refuse(target.Name, "live migration is off for it")
		case obj.Status.State != "running":
			return refuse(target.Name, "it isn't running")
		case source.CPU != "" && target.CPU != "" && source.CPU != target.CPU:
			return refuse(target.Name, "a machine moves while it runs only between servers with the same processor")
		}
	}
	return target, nil
}

// migrate moves a machine to another server: the receiving server gets
// Incus and the machine's storage pool, a stopped machine is sent as it
// is or a running one live, and once the other server has it, the machine
// is gone from here and runs there.
func (m *Module) migrate(ctx context.Context, rd store.Reader, obj *store.Object[MachineSpec, MachineStatus], in MigrateInput) (MigrateOutput, error) {
	target, err := m.checkMigration(ctx, rd, obj, in)
	if err != nil {
		return MigrateOutput{}, err
	}
	servers, err := m.cluster()
	if err != nil {
		return MigrateOutput{}, err
	}
	list, err := servers.Servers(ctx, rd)
	if err != nil {
		return MigrateOutput{}, err
	}
	i := slices.IndexFunc(list, func(s capabilities.ClusterServer) bool { return s.ID == obj.Server })
	source := list[i]
	from, err := servers.Agent(ctx, obj.Server)
	if err != nil {
		return MigrateOutput{}, err
	}
	to, err := servers.Agent(ctx, target.ID)
	if err != nil {
		return MigrateOutput{}, err
	}
	s := obj.Spec
	facts, err := agent.GetFacts.Call(ctx, to, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return MigrateOutput{}, err
	}
	p, err := machineReconciler{m: m}.render(ctx, obj, rd, facts)
	if err != nil {
		return MigrateOutput{}, err
	}
	prepare, err := m.installSteps(ctx, rd, facts, s)
	if err != nil {
		return MigrateOutput{}, err
	}
	prepare = append(prepare,
		agent.EnsureDir.Titled("Make the directory machines' disks are kept in", agent.EnsureDirInput{Path: p.source, Mode: 0o711, Parents: true}),
		agent.EnsureVirtPool.Titled("Make the storage pool for machines' disks", agent.PoolInput{Pool: system.VirtPool{Name: p.spec.Pool, Source: p.source}}),
	)
	opts := agent.CallOptions{Owner: obj.ID}
	if _, err := agent.Execute(ctx, to, prepare, opts, nil); err != nil {
		return MigrateOutput{}, err
	}
	id := agent.InstanceName{Name: s.Name, Owner: string(obj.ID)}
	running := obj.Status.State == "running" || obj.Status.State == "paused"
	if !in.Live && running {
		if _, err := agent.SetInstanceState.Call(ctx, from, agent.InstanceStateInput{InstanceName: id, State: string(StateStopped), TimeoutSeconds: 120}, opts); err != nil {
			return MigrateOutput{}, err
		}
	}
	listen := netip.AddrPortFrom(source.Address, incusPort).String()
	src, err := agent.SendInstance.Call(ctx, from, agent.SendInput{InstanceName: id, Send: system.MigrationSend{Listen: listen, Live: in.Live}}, opts)
	if err != nil {
		return MigrateOutput{}, err
	}
	if _, err := agent.ReceiveInstance.Call(ctx, to, agent.ReceiveInput{Spec: p.spec, Source: src}, opts); err != nil {
		_, _ = agent.AbortSend.Call(context.WithoutCancel(ctx), from, id, opts)
		if !in.Live && running {
			_, _ = agent.SetInstanceState.Call(context.WithoutCancel(ctx), from, agent.InstanceStateInput{InstanceName: id, State: string(s.State)}, opts)
		}
		return MigrateOutput{}, ErrMigrate.New("machine", s.Name, "server", target.Name, "reason", reasonOf(err))
	}
	if _, err := agent.CompleteSend.Call(ctx, from, id, opts); err != nil {
		return MigrateOutput{}, err
	}
	if !in.Live && running {
		if _, err := agent.SetInstanceState.Call(ctx, to, agent.InstanceStateInput{InstanceName: id, State: string(s.State)}, opts); err != nil {
			return MigrateOutput{}, err
		}
	}
	if err := servers.Moved(ctx, obj.ID, target.ID); err != nil {
		return MigrateOutput{}, err
	}
	return MigrateOutput{Server: target.ID, Live: in.Live}, nil
}
