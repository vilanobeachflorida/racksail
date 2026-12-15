package marketplace

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Checks of a fit.
const (
	CheckModule  = "module"
	CheckMemory  = "memory"
	CheckDisk    = "disk"
	CheckArch    = "arch"
	CheckFeature = "feature"
)

// FitCheck is one thing an item needs of the server, and whether the
// server has it.
type FitCheck struct {
	Check string `json:"check" enum:"module,memory,disk,arch,feature" doc:"What is checked: a module that must be on, memory, free disk space, the processor architecture or a hardware feature"`
	// Name is the module or the feature checked.
	Name string `json:"name,omitempty" doc:"The module or the hardware feature checked"`
	OK   bool   `json:"ok" doc:"Whether the server has it"`
	// Tight passes a memory check on a server whose memory is mostly in
	// use: what is installed has to share it.
	Tight  bool  `json:"tight,omitempty" doc:"Whether it passes with little to spare: the server has the memory, but less of it is free now than the item needs"`
	NeedMB int64 `json:"needMB,omitempty" doc:"The memory or free disk space it needs, in MiB"`
	HaveMB int64 `json:"haveMB,omitempty" doc:"The memory the server has, or the disk space free where the item's data goes, in MiB"`
	FreeMB int64 `json:"freeMB,omitempty" doc:"The memory free now, in MiB"`
	// Path is the directory whose filesystem a disk check measured.
	Path string   `json:"path,omitempty" doc:"Where the item's data goes, whose filesystem was measured"`
	Arch []string `json:"arch,omitempty" doc:"The processor architectures it runs on"`
	Have string   `json:"have,omitempty" doc:"The server's processor architecture"`
	// Message says the same in English, for the API and the CLI.
	Message string `json:"message" doc:"What the check found, in a sentence"`
}

// Fit is whether an item can be installed on this server.
type Fit struct {
	OK     bool       `json:"ok" doc:"Whether every check passes"`
	Checks []FitCheck `json:"checks" doc:"What the item needs of the server, one check at a time; an item that needs nothing in particular has none"`
}

// Problem is the first check that doesn't pass, said as the reason an
// install is refused; empty when every one passes.
func (f Fit) Problem() string {
	for _, c := range f.Checks {
		if !c.OK {
			return c.Message
		}
	}
	return ""
}

// fitInput is what a fit is worked out from.
type fitInput struct {
	Requires recipes.Requirements
	// On says whether a module is on.
	On      func(id string) bool
	Facts   system.MachineFacts
	Metrics system.SystemMetrics
	// DataPath is where the item's data goes.
	DataPath string
	// Measured says Facts and Metrics were read; without them only the
	// modules are checked.
	Measured bool
}

// mib turns bytes into whole MiB.
func mib(b int64) int64 { return b >> 20 }

// fitOf checks an item's requirements against the server, one check for
// each: the modules it needs, the memory the server has and has free, the
// free space where its data goes, the architecture and the hardware
// features. It reads nothing itself, so the same server gives the same
// answer.
func fitOf(in fitInput) Fit {
	req := in.Requires
	out := Fit{OK: true, Checks: []FitCheck{}}
	add := func(c FitCheck) {
		out.Checks = append(out.Checks, c)
		out.OK = out.OK && c.OK
	}
	for _, mod := range req.Modules {
		on := in.On != nil && in.On(mod)
		c := FitCheck{Check: CheckModule, Name: mod, OK: on, Message: "It needs the " + mod + " module, which is on."}
		if !on {
			c.Message = "It needs the " + mod + " module. Turn it on first."
		}
		add(c)
	}
	if !in.Measured {
		return out
	}
	if req.MemoryMB > 0 && in.Facts.MemoryBytes > 0 {
		need, have := int64(req.MemoryMB), mib(in.Facts.UsableMemory())
		free := mib(in.Metrics.Memory.AvailableBytes)
		c := FitCheck{Check: CheckMemory, NeedMB: need, HaveMB: have, FreeMB: free, OK: have >= need}
		switch {
		case !c.OK:
			c.Message = fmt.Sprintf("It needs %d MiB of memory and the server has %d.", need, have)
		case in.Metrics.Memory.TotalBytes > 0 && free < need:
			c.Tight = true
			c.Message = fmt.Sprintf("The server has the %d MiB of memory it needs, but only %d MiB is free now, so what runs here will share it.", need, free)
		default:
			c.Message = fmt.Sprintf("It needs %d MiB of memory and the server has %d.", need, have)
		}
		add(c)
	}
	if req.DiskMB > 0 {
		if fs, ok := filesystemOf(in.Metrics.Filesystems, in.DataPath); ok {
			need, free := int64(req.DiskMB), mib(fs.FreeBytes)
			c := FitCheck{Check: CheckDisk, NeedMB: need, HaveMB: free, Path: in.DataPath, OK: free >= need}
			c.Message = fmt.Sprintf("It needs %d MiB of free disk space and %s has %d.", need, in.DataPath, free)
			if !c.OK {
				c.Message = fmt.Sprintf("It needs %d MiB of free disk space and %s has only %d. Free some space first.", need, in.DataPath, free)
			}
			add(c)
		}
	}
	if len(req.Arch) > 0 && in.Facts.Arch != "" {
		ok := slices.Contains(req.Arch, in.Facts.Arch)
		c := FitCheck{Check: CheckArch, Arch: slices.Clone(req.Arch), Have: in.Facts.Arch, OK: ok,
			Message: "It runs on " + strings.Join(req.Arch, " and ") + " servers, as this one is."}
		if !ok {
			c.Message = "It runs on " + strings.Join(req.Arch, " or ") + " servers, and this one is " + in.Facts.Arch + "."
		}
		add(c)
	}
	for _, f := range req.Features {
		// x86-64-v2 is a level of Intel's and AMD's instruction set, which
		// other servers needn't have.
		if f == "x86-64-v2" && in.Facts.Arch != "amd64" {
			continue
		}
		ok := recipes.HasFeature(in.Facts, f)
		c := FitCheck{Check: CheckFeature, Name: f, OK: ok, Message: "It needs " + featureName(f) + ", which the server has."}
		if !ok {
			c.Message = "It needs " + featureName(f) + ", which the server doesn't have."
		}
		add(c)
	}
	return out
}

// featureName says what a feature is for people.
func featureName(f string) string {
	switch f {
	case "kvm":
		return "KVM, to run virtual machines"
	case "iommu":
		return "an IOMMU, to pass devices through"
	case "tpm":
		return "a TPM"
	case "virtualization":
		return "hardware virtualization"
	case "x86-64-v2":
		return "a processor with x86-64-v2"
	}
	return "the CPU feature " + f
}

// filesystemOf returns the filesystem a path is on: the mounted one with
// the longest mount point the path is under.
func filesystemOf(list []system.FSUsage, p string) (system.FSUsage, bool) {
	best, found := system.FSUsage{}, false
	for _, fs := range list {
		mount := path.Clean(fs.Mount)
		under := mount == "/" || p == mount || strings.HasPrefix(p, mount+"/")
		if under && (!found || len(mount) > len(path.Clean(best.Mount))) {
			best, found = fs, true
		}
	}
	return best, found
}

// dataPath is where an install's data goes: an account's directory, or the
// server's runtimes and modules for what belongs to the server.
func dataPath(level store.ScopeLevel) string {
	if level == store.ScopeAccount {
		return system.AccountsDir
	}
	return system.RuntimesDir
}

// fit measures a server and checks an item's requirements against it, for
// an install at level: the panel's own for "", and with the Multi-server
// module another server of the cluster, such as the one an account runs
// on. Without an agent only the modules are checked.
func fit(ctx context.Context, svc *modules.Services, req recipes.Requirements, level store.ScopeLevel, server store.ID) (Fit, error) {
	in := fitInput{Requires: req, DataPath: dataPath(level)}
	if svc.Modules != nil {
		in.On = func(id string) bool { return svc.Modules.State(id).IsOn() }
	}
	if svc.Agent != nil && (req.MemoryMB > 0 || req.DiskMB > 0 || len(req.Arch) > 0 || len(req.Features) > 0) {
		client, err := capabilities.AgentOf(ctx, svc.Capabilities, svc.Agent, server)
		if err != nil {
			return Fit{}, err
		}
		facts, err := agent.GetFacts.Call(ctx, client, agent.Empty{}, agent.CallOptions{})
		if err != nil {
			return Fit{}, err
		}
		metrics, err := agent.GetMetrics.Call(ctx, client, agent.MetricsInput{}, agent.CallOptions{})
		if err != nil {
			return Fit{}, err
		}
		in.Facts, in.Metrics, in.Measured = facts, metrics.System, true
	}
	return fitOf(in), nil
}
