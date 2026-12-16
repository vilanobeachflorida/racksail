package web

import (
	"path"
	"strings"
	"testing"
)

// A site's commands reach their programs as they were given: systemd, which
// runs them, would put variables of its own in for every $ in them.
func TestCommandsReachTheirProgramsWhole(t *testing.T) {
	e := newTestEnv(t)
	url := "https://git.example.com/acme/shop.git"
	SimulateRepository(url, map[string]SimCommit{"main": {Author: "Ann", Message: "Launch", Files: map[string]string{"composer.json": "{}", "index.php": "<?php"}}})
	code := `$total = 3; echo "$total of ${MAX}, $$5";`
	s := e.create(t, SiteSpec{Name: "shop", Stack: StackPHP, Runtime: RuntimeRef{Version: "8.4"}, Source: SiteSource{Type: SourceGit, Git: GitSource{URL: url}},
		Build: BuildSettings{Commands: []string{"composer install --no-dev", "php -r '" + code + "'"}}}, nil)
	e.act(t, Site.Name(), s.ID, actionDeploy, DeployInput{})
	if s = e.site(t, s.ID); s.Status.Release != "r1" {
		t.Fatalf("the site is %s on %q: %s", s.Status.Phase, s.Status.Release, s.Status.Message)
	}
	if log := e.file(t, path.Join(siteDirOf(e.slug, "shop"), "logs", "deploy-r1.log")); !strings.Contains(log, " -r "+code+" in the simulator") {
		t.Errorf("the code didn't reach PHP whole:\n%s", log)
	}
}
