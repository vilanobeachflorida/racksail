package hosting

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Capabilities implements modules.CapabilityProvider: the module's part of
// the portable account archive, the accounts monitoring watches with the
// module's own metrics, and which accounts are suspended.
func (m *Module) Capabilities(svc *modules.Services) []capabilities.Provision {
	m.use(svc)
	return []capabilities.Provision{
		capabilities.Archive.Provide(archive{m: m}),
		capabilities.Monitoring.Provide(monitor{m: m}),
		capabilities.Suspensions.Provide(suspensions{m: m}),
		capabilities.Plans.Provide(plans{m: m}),
	}
}

// archive puts an account's plan in its portable archive and takes it back:
// the plan goes to whoever sells it, and the account's customer to the
// account, on the plan the earlier import made.
type archive struct{ m *Module }

// The plan item's limits carry the plan's resources too, under these
// names, so a plan comes back as it was on another Racksail server.
const (
	resourceCPU       = "hosting.cpu"
	resourceCPUWeight = "hosting.cpu_weight"
	resourceMemory    = "hosting.memory_max"
	resourceProcesses = "hosting.processes_max"
	resourceDiskSpeed = "hosting.disk_speed"
)

// The plan item's features carry the plan's switches, under these names.
const (
	featureShell       = "hosting.shell"
	featureDedicatedIP = "hosting.dedicated-ip"
	isolationPrefix    = "hosting.isolation-"
)

func (archive) Kinds() []string { return []string{Customer.Name()} }

func (archive) Types() []capabilities.ItemType { return []capabilities.ItemType{capabilities.ItemPlan} }

// planKey is the key of a plan's item.
func planKey(code string) string { return "plan:" + code }

// Export turns an account's customer into the item of the plan it is
// on. The customer itself travels among the archive's resources.
func (a archive) Export(ctx context.Context, rd store.Reader, r *store.Resource, dir string) (capabilities.ArchiveExport, error) {
	sub, err := Customer.Decode(r)
	if err != nil {
		return capabilities.ArchiveExport{}, err
	}
	plan, err := Plan.Get(ctx, rd, sub.Spec.Plan)
	if err != nil {
		return capabilities.ArchiveExport{}, err
	}
	return capabilities.ArchiveExport{Items: []capabilities.ArchiveItem{planItem(plan.Spec, sub.ID)}}, nil
}

// planItem is a plan as archives and migrations describe it.
func planItem(p PlanSpec, from store.ID) capabilities.ArchiveItem {
	limits := maps.Clone(p.Limits)
	if limits == nil {
		limits = map[string]int64{}
	}
	for name, v := range map[string]int64{
		resourceCPU: int64(p.Resources.CPU), resourceCPUWeight: int64(p.Resources.CPUWeight), resourceMemory: p.Resources.Memory,
		resourceProcesses: int64(p.Resources.Processes), resourceDiskSpeed: int64(p.Resources.DiskSpeed),
	} {
		if v > 0 {
			limits[name] = v
		}
	}
	features := slices.Clone(p.Features)
	if p.Shell {
		features = append(features, featureShell)
	}
	if p.DedicatedIP {
		features = append(features, featureDedicatedIP)
	}
	if p.Isolation != "" && p.Isolation != IsolationSandbox {
		features = append(features, isolationPrefix+string(p.Isolation))
	}
	return capabilities.ArchiveItem{
		Type: capabilities.ItemPlan, Key: planKey(p.Code), Title: p.Name, Resource: from,
		Plan: &capabilities.PlanItem{Name: p.Name, Limits: limits, Features: features},
	}
}

// planFromItem is the plan a plan item describes.
func planFromItem(it capabilities.PlanItem, code string) PlanSpec {
	p := PlanSpec{Name: it.Name, Code: code, Limits: map[string]int64{}}
	for name, v := range it.Limits {
		switch name {
		case resourceCPU:
			p.Resources.CPU = int(v)
		case resourceCPUWeight:
			p.Resources.CPUWeight = int(v)
		case resourceMemory:
			p.Resources.Memory = v
		case resourceProcesses:
			p.Resources.Processes = int(v)
		case resourceDiskSpeed:
			p.Resources.DiskSpeed = int(v)
		default:
			if meterNamePattern.MatchString(name) && v >= 0 {
				p.Limits[name] = v
			}
		}
	}
	for _, f := range it.Features {
		switch {
		case f == featureShell:
			p.Shell = true
		case f == featureDedicatedIP:
			p.DedicatedIP = true
		case strings.HasPrefix(f, isolationPrefix):
			p.Isolation = Isolation(strings.TrimPrefix(f, isolationPrefix))
		case featurePattern.MatchString(f) && !slices.Contains(p.Features, f):
			p.Features = append(p.Features, f)
		}
	}
	if len(p.Limits) == 0 {
		p.Limits = nil
	}
	if p.Isolation != IsolationContainer && p.Isolation != IsolationVM {
		p.Isolation = ""
	}
	return p
}

var nonCode = lazyregexp.New(`[^a-z0-9]+`)

// codeFor makes a plan's code from its name, unique among codes taken.
func codeFor(name string, taken map[string]bool) string {
	base := strings.Trim(nonCode.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if len(base) > 40 {
		base = strings.Trim(base[:40], "-")
	}
	if base == "" {
		base = "plan"
	}
	code := base
	for i := 2; taken[code]; i++ {
		code = fmt.Sprintf("%s-%d", base, i)
	}
	return code
}

// Import takes plan items where they are sold, reusing a plan of the same
// code there, and at an account recreates its customer on the plan an
// earlier import made: as the archive's customer was when Racksail made
// the archive, and on the plan alone when a migration read the account.
func (a archive) Import(ctx context.Context, rd store.Reader, req capabilities.ArchiveImport) (capabilities.ArchivePlan, error) {
	if err := req.Validate(); err != nil {
		return capabilities.ArchivePlan{}, err
	}
	out := capabilities.ArchivePlan{IDs: map[string]store.ID{}}
	if req.Scope.Level == store.ScopeAccount {
		return a.importCustomer(ctx, rd, req, out)
	}
	scope := req.Scope
	existing, _, err := Plan.List(ctx, rd, store.Query{Scope: &scope, Limit: store.MaxLimit})
	if err != nil {
		return out, err
	}
	taken := map[string]bool{}
	byCode := map[string]store.ID{}
	for _, p := range existing {
		if !p.Deleted() {
			taken[p.Spec.Code] = true
			byCode[p.Spec.Code] = p.ID
		}
	}
	for _, it := range req.Items {
		if it.Type != capabilities.ItemPlan || it.Plan == nil {
			out.Skipped = append(out.Skipped, capabilities.SkippedItem{Key: it.Key, Reason: "the hosting module imports plans only"})
			continue
		}
		code, ok := strings.CutPrefix(it.Key, "plan:")
		if !ok || !codePattern.MatchString(code) {
			code = codeFor(it.Plan.Name, taken)
		}
		if id, ok := byCode[code]; ok {
			out.IDs[it.Key] = id
			continue
		}
		spec := planFromItem(*it.Plan, code)
		if fields := planFields(spec, ""); len(fields) > 0 {
			out.Skipped = append(out.Skipped, capabilities.SkippedItem{Key: it.Key, Reason: fields[0].Message})
			continue
		}
		raw, err := json.Marshal(spec)
		if err != nil {
			return out, err
		}
		id := store.NewID(Plan.Info().Prefix)
		taken[code], byCode[code] = true, id
		out.IDs[it.Key] = id
		out.Changes = append(out.Changes, changeset.Change{Op: changeset.OpCreate, Kind: Plan.Name(), ID: id, Scope: req.Scope, Spec: raw})
	}
	return out, nil
}

// importCustomer puts an imported account on its plan.
func (a archive) importCustomer(ctx context.Context, rd store.Reader, req capabilities.ArchiveImport, out capabilities.ArchivePlan) (capabilities.ArchivePlan, error) {
	var plan store.ID
	for _, key := range slices.Sorted(maps.Keys(req.IDs)) {
		if strings.HasPrefix(key, "plan:") {
			plan = req.IDs[key]
			break
		}
	}
	if plan == "" {
		return out, nil
	}
	if existing, err := customerOf(ctx, rd, req.Scope.ID); err != nil || existing != nil {
		return out, err
	}
	spec := CustomerSpec{Plan: plan}
	for _, id := range slices.Sorted(maps.Keys(req.Resources)) {
		r := req.Resources[id]
		if r.Kind != Customer.Name() {
			continue
		}
		var old CustomerSpec
		if err := json.Unmarshal(r.Spec, &old); err != nil {
			return out, fmt.Errorf("the archive's customer %s: %w", id, err)
		}
		spec.Contact, spec.Overrides, spec.Billing, spec.Note = old.Contact, old.Overrides, old.Billing, old.Note
		break
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return out, err
	}
	id := store.NewID(Customer.Info().Prefix)
	out.Changes = append(out.Changes, changeset.Change{
		Op: changeset.OpCreate, Kind: Customer.Name(), ID: id, Scope: req.Scope, Spec: raw,
		Labels: map[string]string{LabelImported: req.Source.Product},
	})
	out.IDs["customer:"+string(req.Scope.ID)] = id
	return out, nil
}

// suspensions says which accounts the module holds back, for the modules
// that let an account's people in other than through the edge.
type suspensions struct{ m *Module }

var _ capabilities.AccountSuspensions = suspensions{}

// Suspension implements capabilities.AccountSuspensions. It goes by what
// was decided, so a sign-in is turned away as soon as the suspension is
// asked for, before its steps have run.
func (suspensions) Suspension(ctx context.Context, rd store.Reader, acct store.ID) (capabilities.AccountSuspension, bool, error) {
	sub, err := customerOf(ctx, rd, acct)
	if err != nil || sub == nil || sub.Deleted() {
		return capabilities.AccountSuspension{}, false, err
	}
	state := sub.Spec.effectiveState()
	if state == StateActive {
		return capabilities.AccountSuspension{}, false, nil
	}
	out := capabilities.AccountSuspension{State: string(state), RemoveAt: sub.Status.RemoveAt}
	if sus := sub.Spec.Suspension; sus != nil {
		out.Reason = string(sus.Reason)
	}
	if at := sub.Status.SuspendedAt; at != nil {
		out.Since = *at
	}
	return out, true, nil
}
