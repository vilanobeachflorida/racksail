package performance

import (
	"context"
	"path"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// pointPHPPool is where web hosting offers each PHP site's PHP-FPM pool to
// system hooks before it writes it.
const pointPHPPool = hooks.Point("system.phpfpm.pool")

// poolHooks give every PHP site's pool its access log while the module is
// on, and have web hosting write the pools again when the module is turned
// on or off. Without web hosting there are no pools, and nothing to patch.
func (m *Module) poolHooks(svc *modules.Services) []hooks.Registration {
	if svc == nil || svc.Hooks == nil || svc.Hooks.Registry == nil || !svc.Hooks.Registry.Known(pointPHPPool) {
		return nil
	}
	return []hooks.Registration{
		{Point: pointPHPPool, Kind: hooks.System, Owner: owner, Label: "Performance", Deadline: 2 * time.Second, OnConfig: m.patchPool},
		{Point: hooks.ModuleOn(moduleID), Kind: hooks.Observe, Owner: owner, Label: "Performance", OnObserve: m.rewritePools},
		{Point: hooks.ModuleOff(moduleID), Kind: hooks.Observe, Owner: owner, Label: "Performance", OnObserve: m.rewritePools},
	}
}

// patchPool is the system hook of PHP-FPM's pools: while the module is on,
// a site's pool writes its access log to the site's logs, beside PHP's
// errors, where web hosting keeps them.
func (m *Module) patchPool(_ context.Context, p *hooks.ConfigPatch) error {
	if !m.on() {
		return nil
	}
	errLog, _ := p.Config["php_admin_value[error_log]"].(string)
	dir := path.Dir(errLog)
	if !path.IsAbs(errLog) || path.Base(dir) != "logs" {
		return nil
	}
	p.Config["access.log"] = path.Join(dir, accessLogName)
	// Quoted, since PHP-FPM reads braces outside quotes as more than text.
	p.Config["access.format"] = `"` + accessFormat + `"`
	return nil
}

// rewritePools has web hosting write every PHP site's pool again once the
// module is on, with its access log, or off, without it.
func (m *Module) rewritePools(ctx context.Context, _ *hooks.Context) {
	svc := m.services()
	if svc == nil || svc.Store == nil || svc.Modules == nil {
		return
	}
	reason := "performance reads PHP's access log"
	if !m.on() {
		reason = "performance no longer reads PHP's access log"
	}
	if err := eachOf(ctx, svc.Store, svc.Kinds, kindSite, func(r *store.Resource) error {
		s := &site{res: r}
		if decodeJSON(r.Spec, &s.spec) == nil && decodeJSON(r.Status, &s.status) == nil && s.php() {
			svc.Modules.Enqueue(r.ID, reason)
		}
		return nil
	}); err != nil {
		m.log().Warn("having web hosting write PHP's pools again", "error", err)
	}
}
