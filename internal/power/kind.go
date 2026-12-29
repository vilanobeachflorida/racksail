// Package power is the server as a machine that is on: since when, and what
// restarts it or turns it off. Being a kind of the panel's, both are to be
// had in the panel, the API and the command line and from automations, show
// beforehand what they break into, and are in the audit log.
package power

import (
	"context"
	"net/http"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The kind's actions.
const (
	ActionRestart  = "restart"
	ActionShutDown = "shut_down"
)

// ServerSpec is what can be set about the server: nothing, so far.
type ServerSpec struct{}

// ServerStatus is what the panel last saw of the server.
type ServerStatus struct {
	store.Status
	StartedAt time.Time `json:"startedAt,omitzero" doc:"When the server started last"`
}

// Kind is core.server.
var Kind = store.Define[ServerSpec, ServerStatus](store.KindInfo{
	Name: "core.server", Prefix: "server", Scope: store.ScopeServer, Singleton: true,
	Title: "Server", Plural: "server",
	Description: "The server itself: since when it runs, and restarting it or turning it off.",
	Actions: []store.Action{{
		Name: ActionRestart, Title: "Restart the server", ChangeTitle: "Restart the server", Summary: "Restart the server",
		Description: "Restarts the server, which takes a few minutes. Everything it runs stops until then: sites, apps, shares, virtual machines and the panel. " +
			"The preview names the work under way that this breaks into, and what becomes of it. While packages are installed or updated the server isn't restarted.",
		Risk: store.RiskHigh, Past: "restarting", StopsServer: true,
	}, {
		Name: ActionShutDown, Title: "Shut down the server", ChangeTitle: "Shut down the server", Summary: "Turn the server off",
		Description: "Stops everything the server runs and turns it off. It stays off until someone turns it on again, with its power button or, for a virtual server, at " +
			"its provider. The preview names the work under way that this breaks into, and what becomes of it. While packages are installed or updated the server isn't shut down.",
		Risk: store.RiskHigh, Past: "shutting_down", StopsServer: true,
	}},
	Risks: store.Risks{Create: store.RiskLow, Update: store.RiskLow, Delete: store.RiskLow},
	UI: store.UIHints{
		Icon: "power", Hidden: true,
	},
	Backup: store.Backup{Exclude: true, Reason: "It says since when this server runs, which is nothing to bring back."},
})

func init() { store.RegisterKind(Kind) }

// ErrKeep refuses to delete the resource.
var ErrKeep = i18n.Define("power.keep", http.StatusConflict, "This is the server itself, which can't be deleted.")

// Hooks returns the core's hook that keeps the resource. Without it nobody
// could restart the server or shut it down from the panel, and the server's
// certificate authority, which people's devices trust, belongs to it.
func Hooks() []hooks.Registration {
	return []hooks.Registration{{
		Point: hooks.KindPoint(Kind.Name(), "delete", changeset.StageValidate), Kind: hooks.Validate, Owner: "core:server", Label: "Keep the server",
		Security: true, Failure: hooks.Block,
		OnValidate: func(context.Context, *hooks.Context) error { return ErrKeep.New() },
	}}
}
