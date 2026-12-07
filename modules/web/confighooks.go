package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The module offers two system hook points. system.phpfpm.pool patches a
// PHP site's PHP-FPM pool, as its settings and their values, and
// system.caddy.config patches each route the edge serves a site with.
// Invariants keep what hooks may only make stricter, and a patched
// document has to load as the service would read it.

const (
	pointPHPPool   = hooks.Point("system.phpfpm.pool")
	pointEdgeRoute = hooks.Point("system.caddy.config")
)

// configServices describe the documents of the module's points.
func configServices() []hooks.ConfigService {
	return []hooks.ConfigService{{
		Point:       pointPHPPool,
		Description: "Patches to a PHP site's PHP-FPM pool, as settings and their values.",
		Check:       checkPool,
		Invariants: []hooks.Invariant{
			hooks.KeepValue("listen", "The socket the site's requests reach PHP on"),
			hooks.KeepValue("listen.mode", "Who may connect to the pool's socket"),
			hooks.KeepValue("pm.status_listen", "The status socket the panel reads"),
			hooks.KeepValue("security.limit_extensions", "Which files PHP runs"),
			hooks.KeepValue("php_admin_value[error_log]", "Where PHP's errors go, which the site's logs show"),
		},
	}, {
		Point:       pointEdgeRoute,
		Description: "Patches to the routes the edge serves a site with, such as a CDN's headers.",
		Check:       checkRoute,
		Invariants: []hooks.Invariant{
			hooks.KeepValue("id", "The route's name within its site"),
			hooks.KeepValue("owner", "The site the route belongs to"),
			hooks.KeepValue("hosts", "The names the route answers, which only the site's domains decide"),
			hooks.KeepValue("tls", "How the route's certificate is obtained"),
		},
	}}
}

var (
	poolKeyPattern = lazyregexp.New(`^[a-z][a-z0-9_.]*(\[[A-Za-z0-9_.]{1,64}\])?$`)
	// poolOrder is the order the pool's own settings are written in;
	// settings hooks add follow, sorted.
	poolOrder = []string{
		"listen", "listen.mode", "pm", "pm.max_children", "pm.process_idle_timeout", "pm.max_requests",
		"pm.status_listen", "pm.status_path", "clear_env", "catch_workers_output", "decorate_workers_output",
		"request_terminate_timeout", "security.limit_extensions", "php_admin_value[error_log]", "php_admin_flag[log_errors]",
		"php_admin_value[upload_tmp_dir]", "php_admin_value[sys_temp_dir]", "php_admin_value[session.save_path]",
	}
)

// checkPool refuses a pool PHP-FPM wouldn't read the way it is written.
func checkPool(_ context.Context, doc map[string]any) error {
	for k, v := range doc {
		if !poolKeyPattern.MatchString(k) || len(k) > 128 {
			return fmt.Errorf("%q isn't a PHP-FPM pool setting", k)
		}
		s, ok := poolValue(v)
		if !ok {
			return fmt.Errorf("the value of %s must be text, a number or a flag", k)
		}
		if strings.ContainsAny(s, "\n\r\x00") || len(s) > 1024 {
			return fmt.Errorf("the value of %s must be one line", k)
		}
	}
	for _, k := range []string{"listen", "pm", "pm.max_children"} {
		if _, ok := doc[k]; !ok {
			return fmt.Errorf("a pool needs %s", k)
		}
	}
	return nil
}

// poolValue writes a setting's value as PHP-FPM reads it.
func poolValue(v any) (string, bool) {
	switch v := v.(type) {
	case string:
		return v, true
	case bool:
		if v {
			return "yes", true
		}
		return "no", true
	case int:
		return fmt.Sprint(v), true
	case float64:
		return fmt.Sprint(v), true
	case json.Number:
		return v.String(), true
	}
	return "", false
}

// checkRoute refuses a route the edge wouldn't load.
func checkRoute(_ context.Context, doc map[string]any) error {
	_, err := routeFrom(doc)
	return err
}

// routeDocument is a route as hooks see it.
func routeDocument(r edge.Route) (map[string]any, error) {
	raw, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	return doc, json.Unmarshal(raw, &doc)
}

// routeFrom reads a patched route back, refusing settings the edge doesn't
// have.
func routeFrom(doc map[string]any) (edge.Route, error) {
	raw, err := json.Marshal(doc)
	if err != nil {
		return edge.Route{}, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var r edge.Route
	if err := dec.Decode(&r); err != nil {
		return edge.Route{}, fmt.Errorf("the route isn't one the edge reads: %w", err)
	}
	return r, r.Validate()
}

// render renders a site as renderSite does, with the patches of the
// module's system hooks, and returns what the hooks contributed for the
// preview.
func (m *Module) render(ctx context.Context, c *siteConfig) (*rendered, []system.Effect, error) {
	runner := m.hookRunner()
	var effects []system.Effect
	if runner != nil && c.PHP != nil {
		res, err := runner.PatchConfig(ctx, "phpfpm", "pool", poolSettings(c))
		if err != nil {
			return nil, nil, err
		}
		c.Pool = res.Config
		effects = append(effects, res.Effects(path.Join(c.ConfigDir, "php-fpm.conf"))...)
	}
	out, err := renderSite(c)
	if err != nil || runner == nil {
		return out, effects, err
	}
	for i, route := range out.Routes {
		doc, err := routeDocument(route)
		if err != nil {
			return nil, nil, err
		}
		res, err := runner.PatchConfig(ctx, "caddy", "config", doc)
		if err != nil {
			return nil, nil, err
		}
		if len(res.Applied) == 0 {
			continue
		}
		patched, err := routeFrom(res.Config)
		if err != nil {
			return nil, nil, err
		}
		out.Routes[i] = patched
		effects = append(effects, res.Effects("edge route "+route.ID+" of "+string(route.Owner))...)
	}
	return out, effects, nil
}

// hookRunner is the panel's hook runner, when it has one.
func (m *Module) hookRunner() *hooks.Runner {
	if svc := m.svc(); svc != nil {
		return svc.Hooks
	}
	return nil
}

// declareConfigs declares the module's system hook points with what their
// patches are checked against.
func declareConfigs(runner *hooks.Runner) error {
	if runner == nil || runner.Registry == nil {
		return nil
	}
	for _, svc := range configServices() {
		if err := runner.Registry.DeclareConfig(svc); err != nil {
			return err
		}
	}
	return nil
}

// poolSettings are a site's PHP-FPM pool, the document the pool's hooks
// patch.
func poolSettings(c *siteConfig) map[string]any {
	p := c.PHP
	tmp := path.Join(c.Dir, "tmp")
	doc := map[string]any{
		"listen": c.appSocket(0, "php.sock"), "listen.mode": "0600",
		"pm": "ondemand", "pm.max_children": p.Workers, "pm.process_idle_timeout": "30s", "pm.max_requests": 1000,
		"clear_env": "no", "catch_workers_output": "yes", "decorate_workers_output": "no",
		"request_terminate_timeout": fmt.Sprintf("%ds", p.MaxExecutionS+30), "security.limit_extensions": ".php",
		"php_admin_value[error_log]": path.Join(c.Dir, "logs", "php-error.log"), "php_admin_flag[log_errors]": "on",
		"php_admin_value[upload_tmp_dir]": tmp, "php_admin_value[sys_temp_dir]": tmp, "php_admin_value[session.save_path]": tmp,
	}
	// A build a site names by its hash alone has no version to go by; one
	// the builder makes for the site has the site's.
	if p.Version >= "8.0" || c.Runtime != nil && c.Runtime.Build != "" && p.Version == "" {
		// Performance reads PHP-FPM's status from this socket; nobody
		// reaches it through the edge.
		doc["pm.status_listen"] = c.appSocket(0, "status.sock")
		doc["pm.status_path"] = "/fpm-status"
	}
	return doc
}

// writePool writes a pool's settings: its own in their order, then those
// hooks added, sorted.
func writePool(b *bytes.Buffer, pool map[string]any) {
	keys := make([]string, 0, len(pool))
	for k := range pool {
		if !slices.Contains(poolOrder, k) {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	for _, k := range append(slices.Clone(poolOrder), keys...) {
		v, ok := pool[k]
		if !ok {
			continue
		}
		s, _ := poolValue(v)
		fmt.Fprintf(b, "%s = %s\n", k, s)
	}
}
