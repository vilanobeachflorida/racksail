package vms

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// monitoringTargets gives monitoring the machines and Incus.
type monitoringTargets struct{ m *Module }

// Targets implements capabilities.MonitoringTargets: Incus, once machines
// need it, and every machine, with the forwards that reach it.
func (t monitoringTargets) Targets(ctx context.Context, rd store.Reader) ([]capabilities.MonitoringTarget, error) {
	machines, err := listMachines(ctx, rd, nil)
	if err != nil {
		return nil, err
	}
	if len(machines) == 0 {
		return nil, nil
	}
	out := []capabilities.MonitoringTarget{{
		Name: "Incus", Scope: store.ServerScope(), Units: []string{"incus.service"},
		Checks: []reconcile.HealthCheck{{Name: "incus", Type: "unit", Target: "incus.service"}},
	}}
	for _, mc := range machines {
		target := capabilities.MonitoringTarget{Name: mc.Spec.Name, Resource: mc.ID, Kind: Machine.Name(), Scope: mc.Scope}
		for _, md := range mc.Spec.Media {
			target.DependsOn = append(target.DependsOn, md.ISO)
		}
		out = append(out, target)
	}
	return out, nil
}

// Collect implements capabilities.MonitoringTargets: what each machine
// uses, from Incus.
func (t monitoringTargets) Collect(ctx context.Context) ([]capabilities.MetricSample, error) {
	svc := t.m.services()
	if svc == nil || svc.Agent == nil {
		return nil, nil
	}
	list, err := agent.ListInstances.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return nil, err
	}
	return metricsOf(list.Instances), nil
}

// metricsOf turns what Incus reports of the machines into metrics.
func metricsOf(list []system.Instance) []capabilities.MetricSample {
	out := []capabilities.MetricSample{{Name: "racksail_vms_machines", Help: "How many machines Incus runs for Racksail.", Value: float64(len(list))}}
	for _, in := range list {
		labels := map[string]string{"machine": in.Name, "type": string(in.Type)}
		id := store.ID(in.Owner)
		running := 0.0
		if in.State == system.StateRunning {
			running = 1
		}
		out = append(out,
			capabilities.MetricSample{Name: "racksail_vms_machine_running", Help: "Whether the machine runs.", Labels: labels, Value: running, Resource: id},
			capabilities.MetricSample{Name: "racksail_vms_machine_cpu_seconds_total", Help: "CPU time the machine used since it started.", Counter: true, Labels: labels, Value: in.Usage.CPUSeconds, Resource: id},
			capabilities.MetricSample{Name: "racksail_vms_machine_memory_bytes", Help: "Memory the machine uses.", Labels: labels, Value: float64(in.Usage.MemoryBytes), Resource: id},
			capabilities.MetricSample{Name: "racksail_vms_machine_disk_bytes", Help: "What the machine's root disk takes.", Labels: labels, Value: float64(in.Usage.DiskBytes), Resource: id},
			capabilities.MetricSample{Name: "racksail_vms_machine_network_receive_bytes_total", Help: "Bytes the machine's network cards received.", Counter: true, Labels: labels, Value: float64(in.Usage.RxBytes), Resource: id},
			capabilities.MetricSample{Name: "racksail_vms_machine_network_transmit_bytes_total", Help: "Bytes the machine's network cards sent.", Counter: true, Labels: labels, Value: float64(in.Usage.TxBytes), Resource: id},
			capabilities.MetricSample{Name: "racksail_vms_machine_snapshots", Help: "How many snapshots the machine has.", Labels: labels, Value: float64(len(in.Snapshots)), Resource: id},
		)
	}
	return out
}

// Backups implements modules.BackupProvider: a machine's data is its
// backup as Incus writes it, without stopping it, and an ISO image's its
// file.
func (m *Module) Backups() []modules.Backup {
	return []modules.Backup{
		{
			Kind:  Machine.Name(),
			Large: true,
			Dump: func(ctx context.Context, r *store.Resource, dir string) ([]agent.Step, error) {
				obj, err := Machine.Decode(r)
				if err != nil {
					return nil, err
				}
				inst := instanceName(obj.Scope, obj.Spec.Name)
				return []agent.Step{agent.ExportInstance.Titled("Back up "+obj.Spec.Name, agent.ExportInput{
					InstanceName: agent.InstanceName{Name: inst, Owner: string(obj.ID)}, Path: path.Join(dir, obj.Spec.Name+".tar.gz"),
					Volumes: volumeFiles(obj.Spec, inst, dir),
				})}, nil
			},
			Restore: func(ctx context.Context, r *store.Resource, dir string) ([]agent.Step, error) {
				obj, err := Machine.Decode(r)
				if err != nil {
					return nil, err
				}
				inst := instanceName(obj.Scope, obj.Spec.Name)
				id := agent.InstanceName{Name: inst, Owner: string(obj.ID)}
				return []agent.Step{
					agent.ImportInstance.Titled("Restore "+obj.Spec.Name+" from its backup", agent.ImportInput{
						InstanceName: id, Pool: poolFor(obj.Spec, obj.Spec.Name), Path: path.Join(dir, obj.Spec.Name+".tar.gz"), Replace: true,
						Volumes: volumeFiles(obj.Spec, inst, dir),
					}),
					agent.SetInstanceState.Titled("Bring "+obj.Spec.Name+" back to how it should be", agent.InstanceStateInput{InstanceName: id, State: string(obj.Spec.State)}),
				}, nil
			},
		},
		{
			Kind:  ISO.Name(),
			Large: true,
			Paths: func(ctx context.Context, r *store.Resource) ([]string, error) {
				return []string{isoPath(r.ID)}, nil
			},
		},
	}
}

// volumeFiles are where the backups of a machine's disks besides its root
// disk go in dir, one file each beside the machine's; inst is its name in
// Incus, which its volumes' names start with.
func volumeFiles(s MachineSpec, inst, dir string) []system.VolumeFile {
	var out []system.VolumeFile
	for _, d := range s.Disks[min(1, len(s.Disks)):] {
		vol := inst + "-" + d.Name
		out = append(out, system.VolumeFile{Volume: vol, Path: path.Join(dir, vol+".tar.gz")})
	}
	return out
}

// accountArchive is the machines' part of accounts' portable archives:
// a virtual machine's disks as raw images, which import elsewhere.
type accountArchive struct{ m *Module }

// Kinds implements capabilities.AccountArchive.
func (a accountArchive) Kinds() []string { return []string{Machine.Name()} }

// Types implements capabilities.AccountArchive.
func (a accountArchive) Types() []capabilities.ItemType {
	return []capabilities.ItemType{capabilities.ItemVM}
}

// archiveDisks are a virtual machine's disks in an archive: their data
// names, Incus's names and sizes; inst is the machine's name in Incus.
func archiveDisks(s MachineSpec, inst string) (names, disks []string, sizes []int64) {
	for i, d := range s.Disks {
		disk := "root"
		if i > 0 {
			disk = inst + "-" + d.Name
		}
		names = append(names, "disk"+strconv.Itoa(i))
		disks = append(disks, disk)
		sizes = append(sizes, int64(d.SizeGB)<<30)
	}
	return names, disks, sizes
}

// archiveSnapshot is the snapshot a virtual machine's disks are read from
// while it keeps running, for an archive.
const archiveSnapshot = "racksail-archive"

// Export implements capabilities.AccountArchive: a virtual machine becomes
// a vm item, its disks raw images read from a snapshot taken for it, so it
// keeps running; a system container becomes a vm item too, with its backup
// as Incus writes it.
func (a accountArchive) Export(ctx context.Context, rd store.Reader, r *store.Resource, dir string) (capabilities.ArchiveExport, error) {
	obj, err := Machine.Decode(r)
	if err != nil {
		return capabilities.ArchiveExport{}, err
	}
	s := obj.Spec
	inst := instanceName(obj.Scope, s.Name)
	id := agent.InstanceName{Name: inst, Owner: string(obj.ID)}
	base := path.Join("data", "vms", s.Name)
	mkdir := agent.EnsureDir.Titled("Make the archive's directory for "+s.Name, agent.EnsureDirInput{Path: path.Join(dir, base), Mode: 0o700, Parents: true})
	key := machineKey(s.Name)
	var modes []string
	for _, n := range s.Networks {
		modes = append(modes, n.Mode)
	}
	if s.Type == TypeContainer {
		file := path.Join(base, s.Name+".tar.gz")
		item := capabilities.ArchiveItem{
			Type: capabilities.ItemVM, Key: key, Title: s.Name, Resource: obj.ID,
			VM:   &capabilities.VMItem{Name: s.Name, CPUs: s.CPUs, MemoryMB: s.MemoryMB, Networks: modes, Container: true},
			Data: []capabilities.ItemData{{Name: capabilities.VMContainerBackup, Type: capabilities.ContentAppData, Format: capabilities.FormatTar}},
		}
		return capabilities.ArchiveExport{
			Items: []capabilities.ArchiveItem{item},
			Contents: []capabilities.ArchiveContent{{
				Type: capabilities.ContentAppData, Resource: obj.ID, Item: key, Name: capabilities.VMContainerBackup, Path: file, Format: capabilities.FormatTar,
			}},
			Steps: []agent.Step{mkdir, agent.ExportInstance.Titled("Write "+s.Name+"'s backup into the archive", agent.ExportInput{
				InstanceName: id, Path: path.Join(dir, file),
			})},
		}, nil
	}
	names, disks, sizes := archiveDisks(s, inst)
	vm := &capabilities.VMItem{
		Name: s.Name, CPUs: s.CPUs, MemoryMB: s.MemoryMB, Firmware: s.Firmware.Type, SecureBoot: s.Firmware.SecureBoot, TPM: s.Firmware.TPM,
	}
	if vm.Firmware == "" {
		vm.Firmware = "uefi"
	}
	item := capabilities.ArchiveItem{Type: capabilities.ItemVM, Key: key, Title: s.Name, Resource: obj.ID, VM: vm}
	snap := agent.SnapshotName{InstanceName: id, Snapshot: archiveSnapshot}
	steps := []agent.Step{
		mkdir,
		agent.DeleteInstanceSnapshot.Titled("Remove a snapshot of "+s.Name+" an earlier archive left", snap),
		agent.CreateInstanceSnapshot.Titled("Take a snapshot of "+s.Name+" to copy its disks from", agent.InstanceSnapshotInput{InstanceName: id, Snapshot: system.SnapshotRequest{Name: archiveSnapshot}}),
	}
	var contents []capabilities.ArchiveContent
	for i, name := range names {
		bus := map[string]string{"": "virtio", "virtio-scsi": "scsi", "virtio-blk": "virtio", "nvme": "virtio"}[s.Disks[i].Bus]
		vm.Disks = append(vm.Disks, capabilities.VMDisk{Data: name, SizeBytes: sizes[i], Bus: bus})
		item.Data = append(item.Data, capabilities.ItemData{Name: name, Type: capabilities.ContentVMDisk, Format: capabilities.FormatRaw, SizeBytes: sizes[i]})
		file := path.Join(base, name+".img")
		contents = append(contents, capabilities.ArchiveContent{Type: capabilities.ContentVMDisk, Resource: obj.ID, Item: key, Name: name, Path: file, Format: capabilities.FormatRaw})
		steps = append(steps, agent.ReadInstanceDisk.Titled(fmt.Sprintf("Write %s's disk %s into the archive", s.Name, s.Disks[i].Name), agent.DiskReadInput{
			InstanceName: id, Disk: system.DiskRead{Instance: inst, Disk: disks[i], Snapshot: archiveSnapshot, Path: path.Join(dir, file), Format: "raw"},
		}))
	}
	vm.Networks = modes
	steps = append(steps, agent.DeleteInstanceSnapshot.Titled("Remove the snapshot of "+s.Name+" its disks were copied from", snap))
	return capabilities.ArchiveExport{Items: []capabilities.ArchiveItem{item}, Contents: contents, Steps: steps}, nil
}

// Import implements capabilities.AccountArchive: each vm item becomes a
// stopped virtual machine, as it was exported when the archive has its
// settings or as the source described it otherwise, and its disk images
// are written into it once it is made. Devices of the source server don't
// come with it, and a network card it can't have as it was goes behind NAT.
func (a accountArchive) Import(ctx context.Context, rd store.Reader, req capabilities.ArchiveImport) (capabilities.ArchivePlan, error) {
	if err := req.Validate(); err != nil {
		return capabilities.ArchivePlan{}, err
	}
	plan := capabilities.ArchivePlan{IDs: map[string]store.ID{}}
	existing, err := listMachines(ctx, rd, nil)
	if err != nil {
		return plan, err
	}
	// Names are the scope's own.
	taken := map[string]bool{}
	for _, mc := range existing {
		if mc.Scope == req.Scope {
			taken[mc.Spec.Name] = true
		}
	}
	for _, it := range req.Items {
		if it.Type != capabilities.ItemVM || it.VM == nil {
			continue
		}
		if it.VM.Container {
			if err := a.container(ctx, rd, req, it, taken, &plan); err != nil {
				return plan, err
			}
			continue
		}
		s, formats := a.specOf(req, it)
		s.Name = freeName(s.Name, req.Scope, s.Disks, taken)
		taken[s.Name] = true
		id := store.NewID(Machine.Info().Prefix)
		var steps []agent.Step
		missing := ""
		for i, d := range it.VM.Disks {
			data, ok := req.DataOf(it.Key, d.Data)
			if !ok || data.Unpacked {
				missing = d.Data
				break
			}
			inst := instanceName(req.Scope, s.Name)
			disk := "root"
			if i > 0 {
				disk = inst + "-" + s.Disks[i].Name
			}
			steps = append(steps, agent.WriteInstanceDisk.Titled(fmt.Sprintf("Write the disk %s of %s", d.Data, s.Name), agent.DiskWriteInput{
				InstanceName: agent.InstanceName{Name: inst, Owner: string(id)},
				Disk:         system.DiskWrite{Instance: inst, Disk: disk, Image: data.Path, Format: formatOf(data.Path, formats, i)},
			}))
		}
		if missing != "" {
			plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: it.Key, Reason: "the archive doesn't hold its disk " + missing})
			continue
		}
		if err := a.behindNAT(ctx, rd, req.Scope, it.Key, &s, &plan); err != nil {
			return plan, err
		}
		spec, err := json.Marshal(s)
		if err != nil {
			return plan, err
		}
		plan.Changes = append(plan.Changes, changeset.Change{Op: changeset.OpCreate, Kind: Machine.Name(), ID: id, Scope: req.Scope, Spec: spec})
		plan.Steps = append(plan.Steps, steps...)
		plan.IDs[it.Key] = id
	}
	return plan, nil
}

// behindNAT puts behind NAT the network cards of a machine an import makes
// that it can't have as they were, and notes it: every card but a NAT one
// of an account's machine, which reaches the network through NAT alone,
// and a card of the server's on the local network while there is no
// interface to bridge, which would otherwise keep the machine from coming
// over at all. Each card keeps its name and MAC address.
func (a accountArchive) behindNAT(ctx context.Context, rd store.Reader, scope store.Scope, key string, s *MachineSpec, plan *capabilities.ArchivePlan) error {
	var uplinks capabilities.LANUplinks
	if bridges, err := capabilities.Bridges.Get(capsOf(a.m.services())); err == nil {
		uplinks, _ = bridges.(capabilities.LANUplinks)
	}
	account := scope.Level != store.ScopeServer
	var moved []string
	for i, n := range s.Networks {
		switch {
		case n.Mode == "nat":
			continue
		case account:
		case n.Mode != "lan" || uplinks == nil:
			continue
		default:
			_, ok, err := uplinks.LANUplink(ctx, rd, n.Uplink)
			if err != nil {
				return err
			}
			if ok {
				continue
			}
		}
		s.Networks[i] = NIC{Name: n.Name, Mode: "nat", MAC: n.MAC}
		moved = append(moved, n.Name)
	}
	if len(moved) == 0 {
		return nil
	}
	cards := strings.Join(moved, ", ")
	note := capabilities.ItemNote{Key: key, Code: "vm_lan_nat", Params: map[string]string{"machine": s.Name, "cards": cards},
		Message: fmt.Sprintf("%s's cards %s are behind NAT, since this server had no interface to bridge onto its network; configure the interface it reaches its network through in the network settings, then put them back on the local network", s.Name, cards)}
	if account {
		note.Code = "vm_account_nat"
		note.Message = fmt.Sprintf("%s's cards %s are behind NAT, since an account's machine reaches the network through NAT alone", s.Name, cards)
	}
	plan.Notes = append(plan.Notes, note)
	return nil
}

// container imports a system container item: a stopped container made from
// its backup, which the import keeps in the imports directory and makes
// the container from, with the settings its resource had. Only Racksail's
// archives say what those are, its disks among them, so a container item
// from elsewhere is skipped.
func (a accountArchive) container(ctx context.Context, rd store.Reader, req capabilities.ArchiveImport, it capabilities.ArchiveItem, taken map[string]bool, plan *capabilities.ArchivePlan) error {
	skip := func(reason string) {
		plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: it.Key, Reason: reason})
	}
	var s MachineSpec
	r, ok := req.Resources[it.Resource]
	if !ok || r.Kind != Machine.Name() || json.Unmarshal(r.Spec, &s) != nil || s.Type != TypeContainer {
		skip("only an archive Racksail made says what a system container's settings and disks are")
		return nil
	}
	d, ok := req.DataOf(it.Key, capabilities.VMContainerBackup)
	if !ok || d.Unpacked {
		skip("the archive doesn't hold its backup as a file")
		return nil
	}
	name := freeName(s.Name, req.Scope, s.Disks, taken)
	taken[name] = true
	id := store.NewID(Machine.Info().Prefix)
	dest := path.Join(importsDirOf(req.Scope), string(id)+".tar.gz")
	s.Name, s.State, s.Source = name, StateStopped, Source{Type: "backup", Backup: dest}
	s.PCI, s.USB, s.Media, s.StoragePool, s.CPUSet = nil, nil, nil, "", nil
	if req.Scope.Level != store.ScopeServer {
		s.Hugepages = false
	}
	if err := a.behindNAT(ctx, rd, req.Scope, it.Key, &s, plan); err != nil {
		return err
	}
	spec, err := json.Marshal(s)
	if err != nil {
		skip(err.Error())
		return nil
	}
	plan.Changes = append(plan.Changes, changeset.Change{Op: changeset.OpCreate, Kind: Machine.Name(), ID: id, Scope: req.Scope, Spec: spec})
	plan.Steps = append(plan.Steps,
		agent.EnsureDir.Titled("Make the imports directory", agent.EnsureDirInput{Path: importsDirOf(req.Scope), Mode: 0o700, Parents: true}),
		agent.KeepBackup.Titled("Keep the backup of "+name, agent.KeepBackupInput{From: d.Path, To: dest}),
		agent.ImportInstance.Titled("Make "+name+" from its backup", agent.ImportInput{
			InstanceName: agent.InstanceName{Name: instanceName(req.Scope, name), Owner: string(id)}, Pool: poolFor(s, name), Path: dest,
		}),
	)
	plan.IDs[it.Key] = id
	return nil
}

// specOf is the machine an item becomes: its settings as they were
// exported, when the archive is Racksail's, or what the source described,
// its libvirt definition first. It returns the disks' formats the
// definition gives.
func (a accountArchive) specOf(req capabilities.ArchiveImport, it capabilities.ArchiveItem) (MachineSpec, []string) {
	vm := it.VM
	var s MachineSpec
	var formats []string
	if r, ok := req.Resources[it.Resource]; ok && r.Kind == Machine.Name() && json.Unmarshal(r.Spec, &s) == nil && s.Type == TypeVM {
		// As it was, but made from its disks, and stopped until someone
		// starts it.
	} else if imp, err := parseLibvirt([]byte(vm.Definition), nil); vm.Definition != "" && err == nil {
		s = imp.Spec
		for _, d := range imp.Disks {
			formats = append(formats, d.Format)
		}
	} else {
		s = MachineSpec{Name: machineName(vm.Name), Type: TypeVM, OS: guessOS(vm.Name), CPUs: max(vm.CPUs, 1), MemoryMB: max(vm.MemoryMB, 128),
			Firmware: Firmware{Type: vm.Firmware, SecureBoot: vm.SecureBoot, TPM: vm.TPM && vm.Firmware == "uefi"}}
		for i, mode := range vm.Networks {
			if mode == "lan" || mode == "nat" || mode == "isolated" {
				s.Networks = append(s.Networks, NIC{Name: "eth" + strconv.Itoa(i), Mode: mode})
			}
		}
	}
	s.Name = machineName(s.Name)
	s.State, s.Source, s.PCI, s.USB, s.Media, s.StoragePool, s.CPUSet = StateStopped, Source{Type: "empty"}, nil, nil, nil, "", nil
	if req.Scope.Level != store.ScopeServer {
		// Huge pages are the server's to set aside, for its own machines.
		s.Hugepages = false
	}
	s.Description = strings.TrimSpace(s.Description)
	if s.Description == "" {
		s.Description = "Imported from " + vm.Name
	}
	disks := make([]Disk, 0, len(vm.Disks))
	for i, d := range vm.Disks {
		name := "root"
		if i > 0 {
			name = "data"
			if i > 1 {
				name += strconv.Itoa(i)
			}
		}
		disk := Disk{Name: name, SizeGB: sizeGB(d.SizeBytes)}
		if i < len(s.Disks) {
			disk.Bus = s.Disks[i].Bus
			disk.SizeGB = max(disk.SizeGB, s.Disks[i].SizeGB)
		}
		disks = append(disks, disk)
	}
	if len(disks) == 0 {
		disks = []Disk{{Name: "root", SizeGB: 20}}
	}
	s.Disks = disks
	return s, formats
}

// formatOf is the format a disk image is in: the one its definition gives,
// or its file's extension says; raw otherwise.
func formatOf(p string, formats []string, i int) string {
	if i < len(formats) && slices.Contains(system.DiskFormats, formats[i]) {
		return formats[i]
	}
	switch strings.ToLower(path.Ext(p)) {
	case ".qcow2", ".qcow":
		return "qcow2"
	case ".vmdk":
		return "vmdk"
	case ".vdi":
		return "vdi"
	case ".vhdx":
		return "vhdx"
	}
	return "raw"
}

// freeName is the name of a machine an import makes from what the archive
// or definition calls it: one the owner's machines may have, with room
// for its disks' volume names, numbered when the owner has it already.
func freeName(base string, scope store.Scope, disks []Disk, taken map[string]bool) string {
	limit := 63 - len(instanceName(scope, "")) // the account's mark
	for _, d := range disks[min(1, len(disks)):] {
		limit = min(limit, 63-len(instanceName(scope, ""))-1-len(d.Name))
	}
	cut := func(n string, room int) string {
		if len(n) > limit-room {
			n = strings.TrimRight(n[:max(limit-room, 1)], "-")
		}
		return n
	}
	name := cut(machineName(base), 0)
	for i := 2; taken[name]; i++ {
		suffix := "-" + strconv.Itoa(i)
		name = cut(machineName(base), len(suffix)) + suffix
	}
	return name
}
