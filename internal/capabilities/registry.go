package capabilities

import (
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// Name is a capability's name, as module manifests list it under
// capabilities.provides and needs: <area>.<capability>, such as
// dns.records or network.firewall.
type Name string

// Core is the provider of the capabilities the panel itself provides, which
// are always available.
const Core = "core"

var namePattern = lazyregexp.New(`^[a-z][a-z0-9]*\.[a-z][a-z0-9-]*$`)

// Errors consumers get when a capability can't be used.
var (
	ErrUnavailable = i18n.Define("capabilities.unavailable", http.StatusConflict, "{capability} comes from {module}, which is off. Turn on {module} to use it.")
	ErrNotProvided = i18n.Define("capabilities.not_provided", http.StatusConflict, "Nothing on this server provides {capability}.")
)

// Info describes a capability.
type Info struct {
	Name Name
	// Title names the capability in messages, such as "DNS records".
	Title string
	// Description says what it offers, for the documentation.
	Description string
	// Many says several modules provide it, each for what it keeps, such
	// as usage reporting for plans: consumers ask every provider with All.
	// Otherwise one module provides it, and consumers reach it with Get.
	Many bool
	// Core says the panel provides it itself, as Core, so it is always
	// there: manifests may list it under needs, and never under provides.
	Core bool
}

// Capability is one contract between modules: what it is and the Go
// interface T its providers implement. Capabilities are package variables
// defined with Define.
type Capability[T any] struct {
	info *Info
	typ  reflect.Type
}

// definitions are the capabilities defined in the binary.
type definitions struct {
	mu     sync.RWMutex
	byName map[Name]*Info
	errs   []error
}

func newDefinitions() *definitions { return &definitions{byName: map[Name]*Info{}} }

var catalog = newDefinitions()

// add records a capability, or the problem with its definition.
func (d *definitions) add(info *Info, typ reflect.Type) error {
	var problem error
	switch {
	case !namePattern.MatchString(string(info.Name)):
		problem = fmt.Errorf("capabilities: %q isn't a capability name like dns.records", info.Name)
	case typ.Kind() != reflect.Interface:
		problem = fmt.Errorf("capabilities: %s is provided as %s, which isn't an interface", info.Name, typ)
	case strings.TrimSpace(info.Title) == "":
		problem = fmt.Errorf("capabilities: %s needs a title", info.Name)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if problem == nil {
		if _, taken := d.byName[info.Name]; taken {
			problem = fmt.Errorf("capabilities: %s is defined twice", info.Name)
		}
	}
	if problem != nil {
		d.errs = append(d.errs, problem)
		return problem
	}
	d.byName[info.Name] = info
	return nil
}

// Define declares a capability whose providers implement the interface T.
// It is meant for package variables; problems, such as a name defined
// twice, are reported by Err, which the binary checks when it starts.
func Define[T any](info Info) *Capability[T] {
	c := &Capability[T]{info: &info, typ: reflect.TypeFor[T]()}
	_ = catalog.add(c.info, c.typ)
	return c
}

// Err reports the problems Define found.
func Err() error {
	catalog.mu.RLock()
	defer catalog.mu.RUnlock()
	return errors.Join(catalog.errs...)
}

// Lookup returns what a capability is, by name.
func Lookup(name Name) (Info, bool) {
	catalog.mu.RLock()
	defer catalog.mu.RUnlock()
	info, ok := catalog.byName[name]
	if !ok {
		return Info{}, false
	}
	return *info, true
}

// Known lists every defined capability, by name.
func Known() []Info {
	catalog.mu.RLock()
	defer catalog.mu.RUnlock()
	out := make([]Info, 0, len(catalog.byName))
	for _, info := range catalog.byName {
		out = append(out, *info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// PanelProvides reports whether the panel provides a capability itself,
// so modules that need it can count on it and none may provide it.
func PanelProvides(name Name) bool {
	info, ok := Lookup(name)
	return ok && info.Core
}

// Info says what the capability is.
func (c *Capability[T]) Info() Info { return *c.info }

// Name is the capability's name.
func (c *Capability[T]) Name() Name { return c.info.Name }

// Provision is one implementation of a capability, as a module's
// CapabilityProvider returns it.
type Provision struct {
	info *Info
	typ  reflect.Type
	impl any
}

// Name is the name of the capability provided.
func (p Provision) Name() Name {
	if p.info == nil {
		return ""
	}
	return p.info.Name
}

// Provide returns impl as the capability's implementation.
func (c *Capability[T]) Provide(impl T) Provision {
	return Provision{info: c.info, typ: c.typ, impl: impl}
}

// Provided is one provider's implementation of a capability several
// modules provide, with the module it comes from.
type Provided[T any] struct {
	Module string
	Impl   T
}

// Options adjust a Registry.
type Options struct {
	// Active reports whether a module is on, so that what it provides is
	// available. Without it every module counts as on, as in tests. What
	// Core provides is always available.
	Active func(module string) bool
	// ModuleName names a module for messages, such as "DNS" for dns; the
	// module's id is used without it.
	ModuleName func(module string) string
}

// Registry keeps the capabilities modules provide and answers consumers.
// It is safe for concurrent use.
type Registry struct {
	opts Options
	mu   sync.RWMutex
	by   map[Name][]entry
}

type entry struct {
	module string
	impl   any
}

// NewRegistry returns an empty registry.
func NewRegistry(opts Options) *Registry {
	return &Registry{opts: opts, by: map[Name][]entry{}}
}

// Add records what a module provides. A capability one module provides at
// a time can't be added by a second module, and a module provides each
// capability once.
func (r *Registry) Add(module string, provisions ...Provision) error {
	if strings.TrimSpace(module) == "" {
		return errors.New("capabilities: a provision needs the module it comes from")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var errs []error
	for _, p := range provisions {
		if err := r.add(module, p); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (r *Registry) add(module string, p Provision) error {
	if p.info == nil {
		return fmt.Errorf("capabilities: %s provides an empty provision", module)
	}
	name := p.info.Name
	if v := reflect.ValueOf(p.impl); !v.IsValid() || (v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface || v.Kind() == reflect.Map || v.Kind() == reflect.Func) && v.IsNil() {
		return fmt.Errorf("capabilities: %s provides %s with nothing", module, name)
	}
	if !reflect.TypeOf(p.impl).Implements(p.typ) {
		return fmt.Errorf("capabilities: %s provides %s with %T, which isn't a %s", module, name, p.impl, p.typ)
	}
	for _, e := range r.by[name] {
		switch {
		case e.module == module:
			return fmt.Errorf("capabilities: %s provides %s twice", module, name)
		case !p.info.Many:
			return fmt.Errorf("capabilities: %s and %s both provide %s, which one module provides at a time", e.module, module, name)
		}
	}
	r.by[name] = append(r.by[name], entry{module: module, impl: p.impl})
	sort.Slice(r.by[name], func(i, j int) bool { return r.by[name][i].module < r.by[name][j].module })
	return nil
}

// Remove forgets what a module provides.
func (r *Registry) Remove(module string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for name, entries := range r.by {
		entries = slices.DeleteFunc(entries, func(e entry) bool { return e.module == module })
		if len(entries) == 0 {
			delete(r.by, name)
			continue
		}
		r.by[name] = entries
	}
}

// Providers lists the modules that provide a capability, whether or not
// they are on.
func (r *Registry) Providers(name Name) []string {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.by[name]))
	for _, e := range r.by[name] {
		out = append(out, e.module)
	}
	return out
}

// Provides lists the capabilities a module provides.
func (r *Registry) Provides(module string) []Name {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []Name
	for name, entries := range r.by {
		if slices.ContainsFunc(entries, func(e entry) bool { return e.module == module }) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

func (r *Registry) active(module string) bool {
	return module == Core || r.opts.Active == nil || r.opts.Active(module)
}

func (r *Registry) moduleName(module string) string {
	if r.opts.ModuleName != nil {
		if name := r.opts.ModuleName(module); name != "" {
			return name
		}
	}
	return module
}

func (r *Registry) entries(name Name) []entry {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return slices.Clone(r.by[name])
}

// ErrMany is what Get answers for a capability several modules provide,
// whose consumers ask each provider with All or Every instead.
var ErrMany = errors.New("several modules provide it, each for what it keeps; ask them all with All or Every")

// Get returns the implementation of a capability one module provides. It
// answers ErrUnavailable, naming the module, while that module is off, and
// ErrNotProvided when no module provides the capability. A nil registry
// provides nothing, as when the API document is exported without services.
// A capability several modules provide has no one implementation, so Get
// refuses it with ErrMany, whether or not anything provides it yet.
func (c *Capability[T]) Get(r *Registry) (T, error) {
	var zero T
	if c.info.Many {
		return zero, fmt.Errorf("capabilities: %s: %w", c.info.Name, ErrMany)
	}
	entries := r.entries(c.info.Name)
	if len(entries) == 0 {
		return zero, ErrNotProvided.New("capability", c.info.Title, "name", string(c.info.Name))
	}
	var off []string
	for _, e := range entries {
		if r.active(e.module) {
			return e.impl.(T), nil
		}
		off = append(off, e.module)
	}
	return zero, ErrUnavailable.New("capability", c.info.Title, "name", string(c.info.Name),
		"module", r.moduleName(off[0]), "moduleId", off[0])
}

// Available reports whether Get would return an implementation.
func (c *Capability[T]) Available(r *Registry) bool {
	_, err := c.Get(r)
	return err == nil
}

// All returns the implementations of every module that provides the
// capability and is on, in the order of the modules' ids.
func (c *Capability[T]) All(r *Registry) []Provided[T] {
	var out []Provided[T]
	for _, e := range r.entries(c.info.Name) {
		if r.active(e.module) {
			out = append(out, Provided[T]{Module: e.module, Impl: e.impl.(T)})
		}
	}
	return out
}

// Every returns the implementations of every module that provides the
// capability, on or off, for work that covers what modules keep while
// they're off too, such as archiving an account with the data a module
// that was turned off kept.
func (c *Capability[T]) Every(r *Registry) []Provided[T] {
	var out []Provided[T]
	for _, e := range r.entries(c.info.Name) {
		out = append(out, Provided[T]{Module: e.module, Impl: e.impl.(T)})
	}
	return out
}
