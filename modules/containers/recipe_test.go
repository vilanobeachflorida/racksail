package containers

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// vaultwarden is a catalog recipe that installs a container app, as the
// docs show recipe authors: the password input goes into the app's secret
// variables, and the names of those variables into secretEnvNames.
const vaultwarden = `format: 1
kind: app
id: vaultwarden
name: Vaultwarden
version: "1.32.0"
summary: A password manager server that Bitwarden's apps talk to.
license: AGPL-3.0-only
licenseClass: open-source
categories: [security]
maintainers: [{name: Racksail maintainers, github: vilanobeachflorida}]
requires: {modules: [containers], memoryMB: 128, diskMB: 100}
inputs:
  - {name: domain, type: domain, label: Domain, required: true}
  - {name: adminToken, type: password, label: Admin token, required: true}
resources:
  - name: app
    kind: containers.app
    spec:
      name: vaultwarden
      image: vaultwarden/server:1.32.0
      env: {DOMAIN: "https://${inputs.domain}"}
      secretEnv: "ADMIN_TOKEN=${inputs.adminToken}"
      secretEnvNames: [ADMIN_TOKEN]
      volumes: [{name: data, path: /data}]
      web: {port: 80, publish: true, host: "${inputs.domain}", access: public}
health:
  - {type: http, target: "https://${inputs.domain}/alive", expect: "200"}
tests:
  inputs: {domain: vault.example.test, adminToken: correct-horse-battery}
`

func TestACatalogRecipeInstallsAnApp(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	r, err := recipes.Parse([]byte(vaultwarden))
	if err != nil {
		t.Fatal(err)
	}
	values, err := r.Values(r.Tests.Inputs)
	if err != nil {
		t.Fatal(err)
	}
	req, err := r.Request(values, store.ServerScope(), e.Kinds)
	if err != nil {
		t.Fatal(err)
	}
	// The token goes in the change's secrets, never in the app's settings.
	if len(req.Changes) != 1 || req.Changes[0].Secrets["secretEnv"] != "ADMIN_TOKEN=correct-horse-battery" || strings.Contains(string(req.Changes[0].Spec), "correct-horse") {
		t.Fatalf("the request %+v", req.Changes)
	}
	cs := e.MustApply(t, req)
	app, err := AppKind.Get(ctx, e.Store, cs.Changes[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if app.Status.Phase != store.PhaseReady || !slices.Equal(app.Spec.SecretEnvNames, []string{"ADMIN_TOKEN"}) || app.Spec.SecretEnv == "" || strings.Contains(app.Spec.SecretEnv, "correct-horse") {
		t.Fatalf("the app %+v, %+v", app.Spec, app.Status.Status)
	}
	c, _ := e.Machine.ContainerSpecOf(docker, "vaultwarden")
	if !slices.Contains(c.Env, "ADMIN_TOKEN=correct-horse-battery") || !slices.Contains(c.Env, "DOMAIN=https://vault.example.test") {
		t.Errorf("the container's variables %v", c.Env)
	}
	if app.Status.Web == nil || app.Status.Web.URL != "https://vault.example.test" {
		t.Errorf("the web interface %+v", app.Status.Web)
	}
	// A password anywhere but the secret variables would be kept in plain
	// text, so the recipe is refused.
	leaky, err := recipes.Parse([]byte(strings.Replace(vaultwarden, `env: {DOMAIN: "https://${inputs.domain}"}`, `env: {TOKEN: "${inputs.adminToken}"}`, 1)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := leaky.Request(values, store.ServerScope(), e.Kinds); err == nil {
		t.Error("a recipe put the token in a plain variable")
	}
}
