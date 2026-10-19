package store

import (
	"errors"
	"fmt"
	"maps"
	"sort"
	"strings"
	"sync"
)

// KindRegistry holds the defined kinds by name and TypeID prefix.
type KindRegistry struct {
	mu       sync.RWMutex
	byName   map[string]Kind
	byPrefix map[string]string // prefix -> kind name or reserved purpose
	// byPath and byOperation say which kind has each API path and operation
	// ID, which no two kinds may share.
	byPath      map[string]string
	byOperation map[string]string
}

// NewKindRegistry returns an empty registry.
func NewKindRegistry() *KindRegistry {
	return &KindRegistry{byName: map[string]Kind{}, byPrefix: map[string]string{}, byPath: map[string]string{}, byOperation: map[string]string{}}
}

// What a KindConflict says a kind would take.
const (
	ConflictName      = "name"
	ConflictPrefix    = "prefix"
	ConflictPath      = "path"
	ConflictOperation = "operation"
)

// KindConflict is why a kind can't be registered: its name, its TypeID
// prefix, its API path or the ID of one of the operations the API generates
// for it is already another's.
type KindConflict struct {
	// Kind is the kind that can't be registered.
	Kind string
	// What is what it would take: ConflictName, ConflictPrefix, ConflictPath
	// or ConflictOperation.
	What string
	// Value is the name, prefix, path or operation ID.
	Value string
	// Owner is the kind that has it, or for a prefix reserved for IDs that
	// aren't resources, what they are (Reserved).
	Owner    string
	Reserved bool
}

func (c *KindConflict) Error() string {
	switch c.What {
	case ConflictName:
		return fmt.Sprintf("kind %q is registered twice", c.Kind)
	case ConflictPrefix:
		return fmt.Sprintf("kind %q: prefix %q is already used by %s", c.Kind, c.Value, c.Owner)
	case ConflictPath:
		return fmt.Sprintf("kind %q: its operations would be served at %s, which are %s's; give it another plural", c.Kind, c.Value, c.Owner)
	}
	return fmt.Sprintf("kind %q: its operation %s would have the ID of an operation of %s; rename the kind or the action", c.Kind, c.Value, c.Owner)
}

// Register adds a kind. It fails when the kind's definition has problems, or
// its name, its prefix, its API path or the ID of one of the operations the
// API generates for it is another kind's, with a *KindConflict: two kinds of
// a module with the same plural, or a kind named site_history beside a kind
// site, whose history operation would have its get operation's ID.
func (r *KindRegistry) Register(k Kind) error {
	if err := k.Err(); err != nil {
		return err
	}
	info := k.Info()
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.byName[info.Name]; ok {
		return &KindConflict{Kind: info.Name, What: ConflictName, Value: info.Name, Owner: info.Name}
	}
	if owner, ok := r.byPrefix[info.Prefix]; ok {
		_, kind := r.byName[owner]
		return &KindConflict{Kind: info.Name, What: ConflictPrefix, Value: info.Prefix, Owner: owner, Reserved: !kind}
	}
	if err := r.checkClaims(info); err != nil {
		return err
	}
	r.byName[info.Name] = k
	r.byPrefix[info.Prefix] = info.Name
	r.claim(info)
	return nil
}

// checkClaims refuses a kind whose API path or operation IDs another kind
// has. The caller holds r.mu.
func (r *KindRegistry) checkClaims(info *KindInfo) error {
	if owner, ok := r.byPath[info.Path()]; ok && owner != info.Name {
		return &KindConflict{Kind: info.Name, What: ConflictPath, Value: info.Path(), Owner: owner}
	}
	for _, id := range info.OperationIDs() {
		if owner, ok := r.byOperation[id]; ok && owner != info.Name {
			return &KindConflict{Kind: info.Name, What: ConflictOperation, Value: id, Owner: owner}
		}
	}
	return nil
}

// claim records a kind's API path and operation IDs as its own, and release
// gives back those a definition of it had. The caller holds r.mu.
func (r *KindRegistry) claim(info *KindInfo) {
	r.byPath[info.Path()] = info.Name
	for _, id := range info.OperationIDs() {
		r.byOperation[id] = info.Name
	}
}

func (r *KindRegistry) release(info *KindInfo) {
	if r.byPath[info.Path()] == info.Name {
		delete(r.byPath, info.Path())
	}
	for _, id := range info.OperationIDs() {
		if r.byOperation[id] == info.Name {
			delete(r.byOperation, id)
		}
	}
}

// Replace swaps a registered kind for a new definition of it with the same
// name and prefix, as when the add-on that adds it is upgraded. The kind's
// API path and operation IDs become the new definition's, which a new
// plural or a new action changes, and are checked against the other kinds'
// as Register checks them. Code that holds the old definition keeps a
// consistent one.
func (r *KindRegistry) Replace(k Kind) error {
	if err := k.Err(); err != nil {
		return err
	}
	info := k.Info()
	r.mu.Lock()
	defer r.mu.Unlock()
	old, ok := r.byName[info.Name]
	if !ok {
		return fmt.Errorf("kind %q isn't registered", info.Name)
	}
	if old.Info().Prefix != info.Prefix {
		return fmt.Errorf("kind %q: its prefix %q can't become %q", info.Name, old.Info().Prefix, info.Prefix)
	}
	if err := r.checkClaims(info); err != nil {
		return err
	}
	r.release(old.Info())
	r.byName[info.Name] = k
	r.claim(info)
	return nil
}

// Unregister removes a kind registered while the panel runs, such as one an
// add-on added, once nothing of it is left, and frees its name, its prefix,
// its API path and its operation IDs, so the same kind, or another, can be
// registered with them again. Kinds registered as the binary starts are
// never removed.
func (r *KindRegistry) Unregister(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	k, ok := r.byName[name]
	if !ok {
		return
	}
	delete(r.byName, name)
	if r.byPrefix[k.Info().Prefix] == name {
		delete(r.byPrefix, k.Info().Prefix)
	}
	r.release(k.Info())
}

// Clone returns a registry with the same kinds and reserved prefixes, for
// finding out whether changes would register without making them.
func (r *KindRegistry) Clone() *KindRegistry {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return &KindRegistry{
		byName: maps.Clone(r.byName), byPrefix: maps.Clone(r.byPrefix),
		byPath: maps.Clone(r.byPath), byOperation: maps.Clone(r.byOperation),
	}
}

// Reserve claims a TypeID prefix for IDs that aren't resources, such as
// change sets or jobs, so no kind can take it.
func (r *KindRegistry) Reserve(prefix, purpose string) error {
	if !ValidPrefix(prefix) {
		return fmt.Errorf("invalid prefix %q", prefix)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if owner, ok := r.byPrefix[prefix]; ok {
		return fmt.Errorf("prefix %q is already used by %s", prefix, owner)
	}
	r.byPrefix[prefix] = purpose
	return nil
}

// Get returns the kind with the given name.
func (r *KindRegistry) Get(name string) (Kind, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	k, ok := r.byName[name]
	return k, ok
}

// ForID returns the kind whose prefix matches id.
func (r *KindRegistry) ForID(id ID) (Kind, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	name, ok := r.byPrefix[id.Prefix()]
	if !ok {
		return nil, false
	}
	k, ok := r.byName[name]
	return k, ok
}

// OwnerKind returns the kind whose resources own the resources of a scope
// level: core.account owns accounts' resources, and core.reseller, or a
// module's kind named reseller that isn't an account's, as the module that
// keeps resellers defines it, owns resellers'. The panel's screens choose
// owners by the same rule. An owner belongs to itself, as an account's scope
// is the account.
func (r *KindRegistry) OwnerKind(level ScopeLevel) (Kind, bool) {
	if level != ScopeAccount && level != ScopeReseller {
		return nil, false
	}
	if k, ok := r.Get("core." + string(level)); ok {
		return k, true
	}
	for _, k := range r.All() {
		info := k.Info()
		if strings.HasSuffix(info.Name, "."+string(level)) && info.Scope != ScopeAccount {
			return k, true
		}
	}
	return nil, false
}

// All returns every registered kind sorted by name.
func (r *KindRegistry) All() []Kind {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Kind, 0, len(r.byName))
	for _, k := range r.byName {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Info().Name < out[j].Info().Name })
	return out
}

// TypeID prefixes of IDs that aren't resources. They are reserved in the
// process-wide registry so no kind can take them.
const (
	PrefixChangeSet = "chg"
	PrefixJob       = "job"
	PrefixEvent     = "evt"
	PrefixAudit     = "aud"
	PrefixSession   = "ses"
	PrefixToken     = "tok"
	PrefixRequest   = "req"
)

// The process-wide kind registry, filled while packages initialize.
var kinds = func() *KindRegistry {
	r := NewKindRegistry()
	for prefix, purpose := range map[string]string{
		PrefixChangeSet: "change sets", PrefixJob: "jobs", PrefixEvent: "events", PrefixAudit: "audit records",
		PrefixSession: "sessions", PrefixToken: "API tokens", PrefixRequest: "request IDs",
	} {
		r.byPrefix[prefix] = purpose
	}
	return r
}()

// Kinds returns the process-wide kind registry.
func Kinds() *KindRegistry { return kinds }

// registerErrs are the problems RegisterKind and ReservePrefix met while
// packages initialized.
var registerErrs = struct {
	sync.Mutex
	errs []error
}{}

func recordErr(err error) error {
	if err != nil {
		registerErrs.Lock()
		registerErrs.errs = append(registerErrs.errs, err)
		registerErrs.Unlock()
	}
	return err
}

// RegisterKind adds a kind to the process-wide registry, as the core does
// for its own kinds from init functions. Modules don't call it: their kinds
// are registered with them. Problems are also reported by Err.
func RegisterKind(k Kind) error { return recordErr(kinds.Register(k)) }

// ReservePrefix claims a TypeID prefix in the process-wide registry, for IDs
// that aren't resources. Problems are also reported by Err.
func ReservePrefix(prefix, purpose string) error { return recordErr(kinds.Reserve(prefix, purpose)) }

// Err reports the problems RegisterKind and ReservePrefix met, which every
// role checks before it starts.
func Err() error {
	registerErrs.Lock()
	defer registerErrs.Unlock()
	return errors.Join(registerErrs.errs...)
}
