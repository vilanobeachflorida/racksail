package modules

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
)

// NewCapabilities returns the registry of what modules provide each other,
// where what a module provides is available while the manager has it on or
// active, and messages name modules as their manifests do.
func NewCapabilities(m *Manager) *capabilities.Registry {
	return capabilities.NewRegistry(capabilities.Options{
		Active: func(id string) bool { return m.State(id).IsOn() },
		ModuleName: func(id string) string {
			if mod, ok := m.reg.Get(id); ok {
				return mod.Manifest().Name
			}
			return ""
		},
	})
}

// ProvideCapabilities adds to caps what every module provides, and what the
// panel provides from all of them: the data each kind holds, as
// capabilities.Data, and with svc.Publishing, what it does with the edge,
// as capabilities.Edge and capabilities.Certificates; tests without it give
// fakes of those as the core's. A module may only provide capabilities its manifest
// lists under capabilities.provides, and one that provides any must provide
// every capability its manifest lists that has a contract, so manifests,
// which the module manager checks dependencies with, say what the code
// does.
func ProvideCapabilities(caps *capabilities.Registry, reg *Registry, svc *Services) error {
	var errs []error
	if err := caps.Add(capabilities.Core, capabilities.Data.Provide(DataOf(reg))); err != nil {
		errs = append(errs, err)
	}
	if svc != nil && svc.Publishing != nil {
		if err := caps.Add(capabilities.Core, capabilities.Edge.Provide(svc.Publishing), capabilities.Certificates.Provide(svc.Publishing)); err != nil {
			errs = append(errs, err)
		}
	}
	for _, m := range reg.All() {
		cp, ok := m.(CapabilityProvider)
		if !ok {
			continue
		}
		man := m.Manifest()
		provisions := cp.Capabilities(svc)
		var provided []capabilities.Name
		for _, p := range provisions {
			name := p.Name()
			if !slices.Contains(man.Capabilities.Provides, string(name)) {
				errs = append(errs, fmt.Errorf("modules: %s provides %s, which its manifest doesn't list under capabilities.provides", man.ID, name))
				continue
			}
			provided = append(provided, name)
		}
		for _, listed := range man.Capabilities.Provides {
			if _, defined := capabilities.Lookup(capabilities.Name(listed)); defined && !slices.Contains(provided, capabilities.Name(listed)) {
				errs = append(errs, fmt.Errorf("modules: %s lists %s under capabilities.provides but doesn't provide it", man.ID, listed))
			}
		}
		if err := caps.Add(man.ID, provisions...); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// DataOf returns what every module contributes about its kinds' data, on or
// off, since a module that was turned off keeps its data.
func DataOf(reg *Registry) capabilities.DataContributions {
	d := dataContributions{}
	for _, m := range reg.All() {
		bp, ok := m.(BackupProvider)
		if !ok {
			continue
		}
		for _, b := range bp.Backups() {
			if _, taken := d[b.Kind]; !taken {
				d[b.Kind] = b
			}
		}
	}
	return d
}

type dataContributions map[string]Backup

func (d dataContributions) Backup(kind string) (Backup, bool) {
	b, ok := d[kind]
	return b, ok
}

func (d dataContributions) Kinds() []string {
	out := make([]string, 0, len(d))
	for kind := range d {
		out = append(out, kind)
	}
	sort.Strings(out)
	return out
}

// backupProblems checks what modules contribute about their kinds' data:
// each contribution is about a kind of the module's own, once, and a dump
// comes with the steps that load it back.
func backupProblems(mods map[string]Module) []error {
	var errs []error
	for id, m := range mods {
		bp, ok := m.(BackupProvider)
		if !ok {
			continue
		}
		seen := map[string]bool{}
		for _, b := range bp.Backups() {
			switch module, _, _ := strings.Cut(b.Kind, "."); {
			case module != id:
				errs = append(errs, fmt.Errorf("modules: %s contributes the data of %s, a kind of another module", id, b.Kind))
			case seen[b.Kind]:
				errs = append(errs, fmt.Errorf("modules: %s contributes the data of %s twice", id, b.Kind))
			case b.Paths == nil && b.Dump == nil:
				errs = append(errs, fmt.Errorf("modules: %s contributes no paths or dump for %s", id, b.Kind))
			case (b.Dump == nil) != (b.Restore == nil):
				errs = append(errs, fmt.Errorf("modules: %s contributes a dump of %s without the steps that restore it, or the other way round", id, b.Kind))
			}
			seen[b.Kind] = true
		}
	}
	return errs
}
