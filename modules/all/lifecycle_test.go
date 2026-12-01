package all

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/ai"
	"github.com/vilanobeachflorida/racksail/modules/automations"
	"github.com/vilanobeachflorida/racksail/modules/backups"
	"github.com/vilanobeachflorida/racksail/modules/builder"
	"github.com/vilanobeachflorida/racksail/modules/cluster"
	"github.com/vilanobeachflorida/racksail/modules/containers"
	"github.com/vilanobeachflorida/racksail/modules/databases"
	"github.com/vilanobeachflorida/racksail/modules/dns"
	"github.com/vilanobeachflorida/racksail/modules/files"
	"github.com/vilanobeachflorida/racksail/modules/home"
	"github.com/vilanobeachflorida/racksail/modules/hosting"
	"github.com/vilanobeachflorida/racksail/modules/mail"
	"github.com/vilanobeachflorida/racksail/modules/marketplace"
	"github.com/vilanobeachflorida/racksail/modules/migration"
	"github.com/vilanobeachflorida/racksail/modules/monitoring"
	"github.com/vilanobeachflorida/racksail/modules/network"
	"github.com/vilanobeachflorida/racksail/modules/performance"
	"github.com/vilanobeachflorida/racksail/modules/security"
	"github.com/vilanobeachflorida/racksail/modules/shares"
	"github.com/vilanobeachflorida/racksail/modules/storage"
	"github.com/vilanobeachflorida/racksail/modules/vms"
	"github.com/vilanobeachflorida/racksail/modules/web"
)

// fresh makes a new instance of each bundled module, for a panel of its
// own rather than the registered ones the binary shares.
var fresh = map[string]func() modules.Module{
	"ai":          func() modules.Module { return ai.New() },
	"automations": func() modules.Module { return automations.New() },
	"backups":     func() modules.Module { return backups.New() },
	"builder":     func() modules.Module { return builder.New() },
	"cluster":     func() modules.Module { return cluster.New() },
	"containers":  func() modules.Module { return containers.New() },
	"databases":   func() modules.Module { return databases.New() },
	"dns":         func() modules.Module { return dns.New() },
	"files":       func() modules.Module { return files.New() },
	"home":        func() modules.Module { return home.New() },
	"hosting":     func() modules.Module { return hosting.New() },
	"mail":        func() modules.Module { return mail.New() },
	"marketplace": func() modules.Module { return marketplace.New() },
	"migration":   func() modules.Module { return migration.New() },
	"monitoring":  func() modules.Module { return monitoring.New() },
	"network":     func() modules.Module { return network.New() },
	"performance": func() modules.Module { return performance.New() },
	"security":    func() modules.Module { return security.New() },
	"shares":      func() modules.Module { return shares.New() },
	"storage":     func() modules.Module { return storage.New() },
	"vms":         func() modules.Module { return vms.New() },
	"web":         func() modules.Module { return web.New() },
}

// Every registered module passes the on, use, off and remove harness in a
// test of its own, which uses it through its kinds when it has any, and
// passes it again here among the real modules of the binary, with what it
// requires on before it: on, every capability its manifest needs is there,
// from the panel or from a module that is on with it, and turned off and
// removed it leaves the server as it found it. A required module is never
// turned off, so its own test is a lifecycle of its own, being on from the
// start and used.
func TestEveryModulePassesTheLifecycle(t *testing.T) {
	for _, m := range modules.Default().All() {
		man := m.Manifest()
		t.Run(man.ID, func(t *testing.T) {
			kp, hasKinds := m.(modules.KindProvider)
			hasKinds = hasKinds && len(kp.Kinds()) > 0
			switch harness, used := lifecycleTests(t, man.ID, man.Required); {
			case man.Required && !harness:
				t.Errorf("%s is required and has no TestLifecycle of its own", man.ID)
			case !harness:
				t.Errorf("no test of %s runs it through modulestest.Lifecycle", man.ID)
			case hasKinds && !man.Required && !used:
				t.Errorf("%s keeps resources of its own kinds, and its lifecycle test doesn't use it: give the modulestest.Use its Changes", man.ID)
			}
			newModule, ok := fresh[man.ID]
			if !ok {
				t.Fatalf("%s is registered, and this test can't make one of its own; add it to fresh", man.ID)
			}
			if man.Required {
				return
			}
			var others []modules.Module
			for id, build := range fresh {
				if id != man.ID {
					others = append(others, build())
				}
			}
			opts := modulestest.Options{Capabilities: map[string][]capabilities.Provision{
				capabilities.Core: {capabilities.Edge.Provide(capabilitiestest.NewEdge()), capabilities.Certificates.Provide(capabilitiestest.NewCertificates())},
			}}
			modulestest.LifecycleWith(t, opts, newModule(), modulestest.Use{
				Setup: func(t *testing.T, e *modulestest.Env) {
					networkSetUp(t, e)
					for _, dep := range requirements(man) {
						if !e.Manager.State(dep).IsOn() {
							e.TurnOn(t, dep)
						}
					}
				},
				On: func(t *testing.T, e *modulestest.Env) {
					for _, need := range man.Capabilities.Needs {
						providers := e.Capabilities.Providers(capabilities.Name(need))
						if !slices.ContainsFunc(providers, func(p string) bool { return p == capabilities.Core || e.Manager.State(p).IsOn() }) {
							t.Errorf("%s is on and needs %s, which none of %v provides while on", man.ID, need, providers)
						}
					}
				},
			}, others...)
		})
	}
	if len(fresh) != len(IDs) {
		t.Errorf("fresh makes %d modules, and there are %d", len(fresh), len(IDs))
	}
}

// networkSetUp waits until the network module has set itself up: it is
// required, so it starts with the panel, and the first time it starts it
// applies the firewall and records the server's network in the background.
// What that installs is the panel's, and must be there before the server's
// footprint is taken rather than land while the tested module turns on.
func networkSetUp(t *testing.T, e *modulestest.Env) {
	t.Helper()
	ctx := context.Background()
	ready := func() bool {
		fw, _, err := network.Firewall.List(ctx, e.Store, store.Query{Limit: 1})
		if err != nil {
			t.Fatal(err)
		}
		settings, _, err := network.Settings.List(ctx, e.Store, store.Query{Limit: 1})
		if err != nil {
			t.Fatal(err)
		}
		return len(fw) > 0 && fw[0].Status.Phase == store.PhaseReady &&
			len(settings) > 0 && settings[0].Status.Phase == store.PhaseReady
	}
	deadline := time.Now().Add(30 * time.Second)
	for !ready() {
		if time.Now().After(deadline) {
			t.Fatal("the network module hasn't applied the firewall and recorded the server's network")
		}
		time.Sleep(10 * time.Millisecond)
	}
	e.Settle(t)
}

// requirements are the modules a module can't be on without: those it
// requires, and the first of those it requires one of.
func requirements(man *modules.Manifest) []string {
	out := slices.Clone(man.Dependencies.Requires)
	if len(man.Dependencies.RequiresAny) > 0 {
		out = append(out, man.Dependencies.RequiresAny[0])
	}
	return out
}

// lifecycleTests reads a module's own tests: whether they run it through
// the harness, or, for a required module, have a TestLifecycle of their
// own, and whether every harness run uses it, its modulestest.Use given
// Changes in the call or in the function of the package that makes it.
func lifecycleTests(t *testing.T, id string, required bool) (harness, used bool) {
	t.Helper()
	dir := filepath.Join("..", id)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	funcs := map[string]*ast.FuncDecl{}
	var calls []*ast.CallExpr
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, entry.Name()), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncDecl:
				if n.Recv == nil {
					funcs[n.Name.Name] = n
					if required && n.Name.Name == "TestLifecycle" {
						harness = true
					}
				}
			case *ast.CallExpr:
				if sel, ok := n.Fun.(*ast.SelectorExpr); ok && isPackage(sel.X, "modulestest") && (sel.Sel.Name == "Lifecycle" || sel.Sel.Name == "LifecycleWith") {
					calls = append(calls, n)
				}
			}
			return true
		})
	}
	if len(calls) > 0 {
		harness = true
	}
	used = len(calls) > 0
	for _, call := range calls {
		at := 2
		if call.Fun.(*ast.SelectorExpr).Sel.Name == "LifecycleWith" {
			at = 3
		}
		if len(call.Args) <= at || !setsChanges(call.Args[at], funcs) {
			used = false
		}
	}
	return harness, used
}

// setsChanges reports whether an expression is a modulestest.Use with
// Changes, or a call of a function of the package whose Use has them.
func setsChanges(e ast.Expr, funcs map[string]*ast.FuncDecl) bool {
	var root ast.Node = e
	if call, ok := e.(*ast.CallExpr); ok {
		if name, ok := call.Fun.(*ast.Ident); ok && funcs[name.Name] != nil {
			root = funcs[name.Name]
		}
	}
	found := false
	ast.Inspect(root, func(n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		if !ok {
			return !found
		}
		if sel, ok := lit.Type.(*ast.SelectorExpr); ok && isPackage(sel.X, "modulestest") && sel.Sel.Name == "Use" {
			for _, el := range lit.Elts {
				if kv, ok := el.(*ast.KeyValueExpr); ok {
					if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "Changes" {
						found = true
					}
				}
			}
		}
		return !found
	})
	return found
}

func isPackage(e ast.Expr, name string) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == name
}
