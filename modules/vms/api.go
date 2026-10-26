package vms

import (
	"context"
	"net/http"
	"slices"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// tag groups the module's operations in the API reference.
const tag = "Virtual machines"

// OwnerParam says whose a request is about: the server, the default, a
// reseller or an account.
type OwnerParam struct {
	Owner string `query:"owner" doc:"Whose it is about: server, the default, reseller:<id> or account:<id>"`
}

// scope reads the owner, refusing what isn't one.
func (p OwnerParam) scope() (store.Scope, error) {
	if p.Owner == "" {
		return store.ServerScope(), nil
	}
	s, err := store.ParseScope(p.Owner)
	if err != nil {
		return store.Scope{}, i18n.Invalid(i18n.Field("query.owner", i18n.ErrBadValue, "reason", "use server, reseller:<id> or account:<id>"))
	}
	return s, nil
}

// RegisterAPI implements modules.APIProvider: the server's hardware for
// machines, the templates Racksail comes with, importing libvirt
// definitions, uploading ISO images piece by piece and machines' consoles.
func (m *Module) RegisterAPI(a huma.API, svc *modules.Services) {
	m.keep(svc)
	m.registerHost(a, svc)
	m.registerCatalog(a, svc)
	m.registerImport(a, svc)
	m.registerUploads(a, svc)
	m.registerConsole(a, svc)
	m.registerTargets(a, svc)
}

type targetsInput struct {
	ID store.ID `path:"id" doc:"The machine"`
}

// TargetsOutput is the servers a machine could move to.
type TargetsOutput struct {
	Body struct {
		Servers []MigrationTarget `json:"servers" doc:"The cluster's servers, the one the machine runs on among them"`
	}
}

func (m *Module) registerTargets(a huma.API, svc *modules.Services) {
	op := huma.Operation{
		OperationID: "listVmsMachineTargets", Method: http.MethodGet, Path: api.Prefix + "/vms/machines/{id}/targets", Tags: []string{tag}, Security: api.Protected,
		Summary: "List the servers a machine can move to",
		Description: "Lists the servers of the cluster with whether the machine can move to each, while it runs or stopped, and why not, as " +
			"moving it would check. It needs the Multi-server module.",
	}
	perm := auth.KindPermission(Machine.Name(), "migrate")
	api.Describe(&op, api.Info{Kind: Machine.Name(), Operation: "targets", Permission: string(perm), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *targetsInput) (*TargetsOutput, error) {
		obj, err := Machine.Get(ctx, svc.Store, in.ID)
		if err != nil {
			return nil, err
		}
		if err := api.AuthorizeRead(ctx, svc.Authorizer, obj.Meta); err != nil {
			return nil, err
		}
		if err := api.Authorize(ctx, svc.Authorizer, perm, auth.Target{Scope: obj.Scope, Object: obj.ID}); err != nil {
			return nil, err
		}
		targets, err := m.migrationTargets(ctx, svc.Store, obj)
		if err != nil {
			return nil, err
		}
		out := &TargetsOutput{}
		out.Body.Servers = targets
		return out, nil
	})
}

// HostOutput is the server's hardware for machines, with Incus's state.
type HostOutput struct {
	Body struct {
		HostReport
		// Incus is Incus's version, empty while it isn't installed.
		Incus string `json:"incus,omitempty" doc:"The version of Incus, once it is installed"`
		// Pools are Incus's storage pools.
		Pools []system.VirtPool `json:"pools,omitempty" doc:"Incus's storage pools"`
	}
}

func (m *Module) registerHost(a huma.API, svc *modules.Services) {
	op := huma.Operation{
		OperationID: "getVmsHost", Method: http.MethodGet, Path: api.Prefix + "/vms/host", Tags: []string{tag}, Security: api.Protected,
		Summary: "Show the server's hardware for machines",
		Description: "Shows what the server offers virtual machines: its processors and memory, whether it has hardware virtualization, KVM and an " +
			"IOMMU, with what to do when it hasn't, its PCI devices by IOMMU group with whether each can be passed through and to which machine " +
			"it is, its USB devices, its huge pages and Incus's storage pools.",
	}
	api.Describe(&op, api.Info{Kind: Machine.Name(), Operation: "host", Permission: string(PermHostRead), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, _ *struct{}) (*HostOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, PermHostRead, auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		facts, err := agent.GetFacts.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
		if err != nil {
			return nil, err
		}
		own := store.ID("")
		machines, err := listMachines(ctx, svc.Store, &own)
		if err != nil {
			return nil, err
		}
		out := &HostOutput{}
		out.Body.HostReport = hostReport(facts, machines)
		if st, err := agent.VirtStatus.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{}); err == nil {
			out.Body.Incus, out.Body.Pools = st.Version, st.Pools
		}
		return out, nil
	})
}

// CatalogOutput is the templates Racksail comes with.
type CatalogOutput struct {
	Body struct {
		Templates []BuiltinTemplate `json:"templates" doc:"The templates, the popular first"`
		// ImageServer is where images come from.
		ImageServer string `json:"imageServer" doc:"The image server machines made from an image come from"`
		// Drivers is where the virtio drivers for Windows come from.
		Drivers struct {
			URL  string `json:"url" doc:"Where the virtio drivers' ISO image is downloaded from"`
			Name string `json:"name" doc:"The image's name in the library"`
		} `json:"drivers" doc:"The virtio drivers Windows needs, which the ISO library downloads"`
	}
}

func (m *Module) registerCatalog(a huma.API, svc *modules.Services) {
	op := huma.Operation{
		OperationID: "listVmsCatalog", Method: http.MethodGet, Path: api.Prefix + "/vms/catalog", Tags: []string{tag}, Security: api.Protected,
		Summary:     "List the machine templates Racksail comes with",
		Description: "Lists the templates Racksail comes with, which the wizard offers beside those people saved: cloud images of the common distributions, system containers and Windows, with what each needs first.",
	}
	perm := auth.KindPermission(Template.Name(), "read")
	api.Describe(&op, api.Info{Kind: Template.Name(), Operation: "catalog", Permission: string(perm), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *OwnerParam) (*CatalogOutput, error) {
		scope, err := in.scope()
		if err != nil {
			return nil, err
		}
		if err := api.Authorize(ctx, svc.Authorizer, perm, auth.Target{Scope: scope}); err != nil {
			return nil, err
		}
		out := &CatalogOutput{}
		out.Body.Templates, out.Body.ImageServer = BuiltinTemplates(), imageServer
		out.Body.Drivers.URL, out.Body.Drivers.Name = VirtioDriversURL, VirtioDriversName
		return out, nil
	})
}

type inspectInput struct {
	api.KeyedParams
	OwnerParam
	Body struct {
		// Definition is the libvirt XML of a domain.
		Definition string `json:"definition" minLength:"1" maxLength:"262144" doc:"The VM's libvirt definition, as XML: on Unraid, from the VM's XML view"`
		// Paths maps where the source kept its files to where they are.
		Paths map[string]string `json:"paths,omitempty" doc:"Where the source's directories are on this server, such as /mnt/user to the mount of an adopted Unraid array"`
	}
}

// ImportOutput is what a libvirt definition becomes.
type ImportOutput struct {
	Body Imported
}

func (m *Module) registerImport(a huma.API, svc *modules.Services) {
	op := huma.Operation{
		OperationID: "inspectVmsImport", Method: http.MethodPost, Path: api.Prefix + "/vms/imports/inspect", Tags: []string{tag}, Security: api.Protected,
		Summary: "Read a libvirt definition to import a VM",
		Description: "Reads the libvirt definition of a VM, such as one from an Unraid server, and answers with the machine it becomes: its CPUs, memory, " +
			"firmware, TPM, network cards with their MAC addresses and devices, the disk images to import with their sizes as the server reads them, " +
			"and what doesn't carry over. Nothing is made: create the machine with the answer, changing what you like.",
		MaxBodyBytes: maxDefinitionBytes + 64<<10,
	}
	perm := auth.KindPermission(Machine.Name(), "create")
	api.Describe(&op, api.Info{Kind: Machine.Name(), Operation: "inspect", Permission: string(perm), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *inspectInput) (*ImportOutput, error) {
		scope, err := in.scope()
		if err != nil {
			return nil, err
		}
		if err := api.Authorize(ctx, svc.Authorizer, perm, auth.Target{Scope: scope}); err != nil {
			return nil, err
		}
		return api.Keyed(ctx, "inspectVmsImport", in.KeyedParams, func() (*ImportOutput, error) {
			imp, err := parseLibvirt([]byte(in.Body.Definition), in.Body.Paths)
			if err != nil {
				return nil, ErrImportDefinition.New("reason", err.Error())
			}
			for i := range imp.Disks {
				d := &imp.Disks[i]
				if d.Problem == "" && !importAllowed(d.Found, scope) {
					d.Problem = "it must be under " + importsDirOf(scope)
				}
				if d.Problem != "" {
					continue
				}
				info, err := agent.InspectDiskImage.Call(ctx, svc.Agent, agent.PathInput{Path: d.Found}, agent.CallOptions{})
				if err != nil {
					d.Problem = i18n.From(err).Message
					continue
				}
				d.SizeBytes = info.VirtualBytes
				if info.Format != d.Format && d.Format == "raw" {
					d.Format = info.Format
				}
				if i < len(imp.Spec.Disks) {
					imp.Spec.Disks[i].SizeGB = sizeGB(info.VirtualBytes)
					imp.Spec.Source.Disks[i].Format = d.Format
				}
			}
			// A device the definition passes through that this server has
			// no graphics card at is passed through as a plain PCI device.
			if facts, err := agent.GetFacts.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{}); err == nil {
				for i, p := range imp.Spec.PCI {
					j := slices.IndexFunc(facts.PCI, func(d system.PCIDeviceFact) bool { return d.Address == p.Address })
					if j >= 0 && facts.PCI[j].GPU() {
						imp.Spec.PCI[i].GPU = true
					}
				}
			}
			return &ImportOutput{Body: imp}, nil
		})
	})
}
