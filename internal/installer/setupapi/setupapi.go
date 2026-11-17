// Package setupapi adds the setup wizard's operations to the API: how far
// the wizard got, what the server is (its name, its memory, which local
// model suits it, a restore the installer left), and the live checks of its
// name, name servers, addresses, port 25 and reverse DNS. The wizard's
// other steps use the operations of what they set up: profiles, the
// network settings, the catalog, backups and notification channels.
package setupapi

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

func init() {
	api.RegisterExtension(api.Extension{Name: "setup", Operations: register, Reserved: []string{"setup"}})
	server := []store.ScopeLevel{store.ScopeServer}
	auth.RegisterPermission(PermRead, "See how far the setup wizard got and run its checks of the server's names, addresses and mail.", server...)
	auth.RegisterPermission(PermManage, "Mark the setup wizard's steps done or skipped, and finish it or offer it again.", server...)
}

// Permissions of the wizard, which only the server's admins have.
const (
	PermRead   auth.Permission = "core.setup.read"
	PermManage auth.Permission = "core.setup.manage"
)

// RestoreErrorFile is where the backups module leaves why the restore the
// installer handed over didn't start.
const RestoreErrorFile = "restore.error"

var tags = []string{"Setup"}

// SetupWizard is the setup wizard as the panel shows it.
type SetupWizard struct {
	SetupProgress
	Server  SetupServer   `json:"server" doc:"What the server is"`
	Restore *SetupRestore `json:"restore,omitempty" doc:"A restore the installer handed over, while it hasn't started"`
}

// SetupServer is what the wizard says about the server.
type SetupServer struct {
	Hostname    string `json:"hostname,omitempty" doc:"Its host name"`
	FQDN        string `json:"fqdn,omitempty" doc:"Its fully qualified name"`
	MemoryBytes int64  `json:"memoryBytes,omitempty" doc:"Its memory"`
	Arch        string `json:"arch,omitempty" doc:"Its architecture: amd64 or arm64"`
	// ModelSize is the size class of local model its memory suits.
	ModelSize string `json:"modelSize,omitempty" enum:"small,medium,large" doc:"The size class of local model the server's memory suits: small from about 4 GB, medium from 8 GB and large from 16 GB; empty below, where a provider suits better"`
	Error     string `json:"error,omitempty" doc:"Why the server couldn't be described"`
}

// SetupRestore is a restore the installer handed over.
type SetupRestore struct {
	// Error is why it didn't start; empty while it waits for the backups
	// module to start it.
	Error string `json:"error,omitempty" doc:"Why the restore didn't start; empty while it waits for the backups module to start it"`
}

// modelSizes are the size classes of local models by the memory they
// need, a little under 16, 8 and 4 GiB since the kernel keeps some
// memory for itself.
var modelSizes = []struct {
	size string
	min  int64
}{
	{"large", 15 << 30},
	{"medium", 7 << 30},
	{"small", 3 << 30},
}

// ModelSize returns the size class of local model a server with this much
// memory suits, or "" when none does.
func ModelSize(memory int64) string {
	for _, s := range modelSizes {
		if memory >= s.min {
			return s.size
		}
	}
	return ""
}

type wizardOutput struct{ Body SetupWizard }

type saveInput struct {
	api.KeyedParams
	Body SetupProgressChange
}

type checkInput struct {
	Body SetupCheckInput
}

type checkOutput struct{ Body SetupChecks }

// extension is the wizard's operations on one panel.
type extension struct {
	svc    *modules.Services
	keeper *keeper
	checks *checker
	now    func() time.Time
}

func register(a huma.API, svc *modules.Services) {
	e := &extension{svc: svc, keeper: &keeper{dir: svc.Config.Paths.State}, now: time.Now}
	if svc.Agent != nil {
		e.checks = newChecker(svc.Agent)
	}
	op := huma.Operation{
		OperationID: "getSetupWizard", Method: http.MethodGet, Path: api.Prefix + "/setup", Tags: tags, Security: api.Protected,
		Summary: "See how far the setup wizard got",
		Description: "The setup wizard's steps with how far each got, whether it is finished, what the server is (its name, its memory and the local model size that suits it) " +
			"and a restore the installer handed over that hasn't started.",
	}
	api.Describe(&op, api.Info{Permission: string(PermRead), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, _ *struct{}) (*wizardOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, PermRead, auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		p, err := e.keeper.load()
		if err != nil {
			return nil, err
		}
		return &wizardOutput{Body: e.describe(ctx, p)}, nil
	})

	op = huma.Operation{
		OperationID: "saveSetupWizard", Method: http.MethodPut, Path: api.Prefix + "/setup", Tags: tags, Security: api.Protected,
		Summary: "Save the setup wizard's progress",
		Description: "Marks steps of the setup wizard done, skipped or to do, and finishes the wizard so the panel stops offering it, or offers it again. " +
			"The steps' own settings are saved by their own operations. Each save is kept in the audit log, and finishing the wizard, offering it again and skipping a step " +
			"publish core.setup.finished, core.setup.reopened and core.setup.step_skipped. With dryRun=true it only checks the request, and answers with the progress it would save.",
	}
	api.Describe(&op, api.Info{Permission: string(PermManage), Risk: store.RiskLow, Reversible: true})
	huma.Register(a, op, func(ctx context.Context, in *saveInput) (*wizardOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, PermManage, auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		var fields []i18n.FieldError
		for i, s := range in.Body.Steps {
			if !validStep(s.ID) {
				fields = append(fields, i18n.Field(fieldPath("body.steps", i, "id"), i18n.ErrBadValue, "reason", "name one of the wizard's steps: "+strings.Join(StepIDs, ", ")))
			}
			if !validState(s.State) {
				fields = append(fields, i18n.Field(fieldPath("body.steps", i, "state"), i18n.ErrBadValue, "reason", "use todo, done or skipped"))
			}
		}
		if len(fields) > 0 {
			return nil, i18n.Invalid(fields...)
		}
		return api.Keyed(ctx, "saveSetupWizard", in.KeyedParams, func() (*wizardOutput, error) {
			by := "racksail"
			if actor, ok := auth.ActorFrom(ctx); ok && actor.Name != "" {
				by = actor.Name
			}
			if in.DryRun {
				p, err := e.keeper.load()
				if err != nil {
					return nil, err
				}
				apply(&p, in.Body, by, e.now().UTC())
				return &wizardOutput{Body: e.describe(ctx, p)}, nil
			}
			before, after, err := e.keeper.update(in.Body, by, e.now().UTC())
			if err != nil {
				return nil, err
			}
			e.record(ctx, in.Body, before, after)
			return &wizardOutput{Body: e.describe(ctx, after)}, nil
		})
	})

	op = huma.Operation{
		OperationID: "checkSetup", Method: http.MethodPost, Path: api.Prefix + "/setup/checks", Tags: tags, Security: api.Protected,
		Summary: "Check the server's names, addresses and mail",
		Description: "Looks at the server the way the internet does: its addresses and the one the internet sees it at, so NAT shows, with the ports to forward to it; " +
			"what its name and its name servers' names resolve to; and, when asked, whether mail can leave on port 25 and what its public addresses' reverse DNS gives. " +
			"Nothing changes.",
	}
	api.Describe(&op, api.Info{Permission: string(PermRead), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *checkInput) (*checkOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, PermRead, auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		if e.checks == nil {
			return nil, i18n.ErrUnavailable.New("what", "The server's agent")
		}
		if len(in.Body.Nameservers) > 13 {
			return nil, i18n.Invalid(i18n.Field("body.nameservers", i18n.ErrBadValue, "reason", "give at most 13 name servers"))
		}
		out := e.checks.run(ctx, in.Body)
		if out.Addresses.NAT && !out.Addresses.CarrierNAT {
			out.Addresses.Forward = e.forwarded(ctx)
		}
		return &checkOutput{Body: out}, nil
	})
}

func fieldPath(base string, i int, field string) string {
	return fmt.Sprintf("%s[%d].%s", base, i, field)
}

// describe adds what the server is to the progress.
func (e *extension) describe(ctx context.Context, p SetupProgress) SetupWizard {
	w := SetupWizard{SetupProgress: p}
	if e.svc.Agent != nil {
		facts, err := agent.GetFacts.Call(ctx, e.svc.Agent, agent.Empty{}, agent.CallOptions{})
		if err != nil {
			w.Server.Error = err.Error()
		} else {
			w.Server = SetupServer{Hostname: facts.Hostname, FQDN: facts.FQDN, MemoryBytes: facts.MemoryBytes, Arch: facts.Arch, ModelSize: ModelSize(facts.MemoryBytes)}
		}
	}
	if dir := e.svc.Config.Paths.State; dir != "" {
		if _, err := os.Stat(filepath.Join(dir, installer.RestoreFile)); err == nil {
			w.Restore = &SetupRestore{}
			reason, err := os.ReadFile(filepath.Join(dir, RestoreErrorFile))
			if err == nil {
				w.Restore.Error = strings.TrimSpace(string(reason))
			} else if !errors.Is(err, fs.ErrNotExist) {
				w.Restore.Error = err.Error()
			}
		}
	}
	return w
}
