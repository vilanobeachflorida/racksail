package security

import (
	"encoding/json"
	"errors"
	"net/http"
	"path"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/web"
)

// jsonFields lists the fields a type's JSON holds by their dotted paths,
// with the kind of each, as encoding/json names them: through pointers,
// slices and embedded structs.
func jsonFields(t reflect.Type, prefix string, out map[string]reflect.Kind) {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return
	}
	for f := range t.Fields() {
		if !f.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" {
			continue
		}
		if f.Anonymous && name == "" {
			jsonFields(f.Type, prefix, out)
			continue
		}
		if name == "" {
			name = f.Name
		}
		ft := f.Type
		for ft.Kind() == reflect.Pointer || ft.Kind() == reflect.Slice {
			ft = ft.Elem()
		}
		out[prefix+name] = ft.Kind()
		jsonFields(ft, prefix+name+".", out)
	}
}

// What the module reads of web hosting's sites, actions and plans is
// there under the same names and of the same kinds, so a change in web
// hosting that would leave the deploy checks reading nothing fails here.
func TestWebHostingAsTheModuleReadsIt(t *testing.T) {
	for _, c := range []struct {
		what         string
		mirror, real reflect.Type
	}{
		{"a site's settings", reflect.TypeFor[siteSpec](), web.Site.SpecType()},
		{"a site's status", reflect.TypeFor[siteStatus](), web.Site.StatusType()},
		{"a deploy's input", reflect.TypeFor[deployInput](), reflect.TypeFor[web.DeployInput]()},
		{"a rollback's input", reflect.TypeFor[rollbackInput](), reflect.TypeFor[web.RollbackInput]()},
		{opCopyTree, reflect.TypeFor[copyTreeStep](), web.CopyTree.InputType()},
		{opExtractArchive, reflect.TypeFor[extractStep](), agent.ExtractArchive.InputType()},
		{opSwitchRelease, reflect.TypeFor[switchStep](), web.SwitchRelease.InputType()},
	} {
		mirror, real := map[string]reflect.Kind{}, map[string]reflect.Kind{}
		jsonFields(c.mirror, "", mirror)
		jsonFields(c.real, "", real)
		if len(mirror) == 0 {
			t.Errorf("the module reads nothing of %s", c.what)
		}
		for name, kind := range mirror {
			got, ok := real[name]
			switch {
			case !ok:
				t.Errorf("the module reads %s of %s, which web hosting doesn't have", name, c.what)
			case got != kind:
				t.Errorf("the module reads %s of %s as a %s, and web hosting has a %s", name, c.what, kind, got)
			}
		}
	}

	for want, got := range map[string]string{
		opCopyTree:       web.CopyTree.Name(),
		opExtractArchive: agent.ExtractArchive.Name(),
		opSwitchRelease:  web.SwitchRelease.Name(),
	} {
		if got != want {
			t.Errorf("the module looks for steps of %s, and web hosting's are %s", want, got)
		}
	}

	if web.Site.Name() != siteKind {
		t.Errorf("the module checks changes of %s, and web hosting's sites are %s", siteKind, web.Site.Name())
	}
	inputs := map[string]any{}
	for _, a := range web.Site.Info().Actions {
		inputs[a.Name] = a.Input
	}
	for action, input := range map[string]any{
		actionDeploy: web.DeployInput{}, actionPush: nil, actionRefresh: nil, actionRollback: web.RollbackInput{},
	} {
		got, ok := inputs[action]
		switch {
		case !ok:
			t.Errorf("web hosting's sites have no %s action", action)
		case input != nil && reflect.TypeOf(got) != reflect.TypeOf(input):
			t.Errorf("web hosting's %s takes a %T, and the module reads a %T", action, got, input)
		}
	}

	// A release is where web hosting fetches one.
	raw, err := json.Marshal(web.CheckoutInput{
		Site: web.SiteDir{Account: "acme", Name: "blog"}, Release: "r3", URL: "https://git.example.com/blog.git", Ref: "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	effects, err := web.Checkout.Effects(raw)
	if err != nil {
		t.Fatal(err)
	}
	want := path.Join(system.AccountDir("acme"), releaseDir("blog", "r3"))
	if len(effects) != 1 || effects[0].Target != want {
		t.Errorf("web hosting fetches a release into %v, and the module reads it at %s", effects, want)
	}
}

// paramOf reads a parameter of the error of def within err, as the hook
// that refused a change wraps it.
func paramOf(err error, def *i18n.Def, name string) string {
	for err != nil {
		var e *i18n.Error
		if !errors.As(err, &e) {
			return ""
		}
		if e.Code == def.Code {
			s, _ := e.Params[name].(string)
			return s
		}
		err = e.Unwrap()
	}
	return ""
}

// The release the check reads before a change of a site's settings is the
// one web hosting itself then makes live, whichever way it picks it: the
// newest release built from the app's release the settings name, the one
// they hold the site at, or none when the change builds a new release or
// leaves the live one where it is. Each change is first previewed with a
// shell in every release kept on the server that isn't live, which the
// check refuses naming the release it read, and then made with them gone.
func TestTheCheckReadsWhatWebHostingMakesLive(t *testing.T) {
	e := newWebEnv(t)
	v1 := e.appRelease(t, "blog-1.0", map[string]string{"index.php": "<?php echo 'one';"})
	v2 := e.appRelease(t, "blog-2.0", map[string]string{"index.php": "<?php echo 'two';"})
	v3 := e.appRelease(t, "blog-3.0", map[string]string{"index.php": "<?php echo 'three';"})
	blog := e.site(t, "blog", web.SiteSource{Type: web.SourceArchive, Archive: v1}, nil)
	r1 := e.siteObj(t, blog).Status.Release
	if _, err := e.act(t, blog, "deploy", web.DeployInput{}); err != nil {
		t.Fatal(err)
	}
	s := e.siteObj(t, blog)
	r2 := s.Status.Release
	if r1 == "" || r2 == r1 || s.Spec.Release != r2 {
		t.Fatalf("live %q then %q, held at %q", r1, r2, s.Spec.Release)
	}

	files := e.Machine.Backend().Files
	change := func(what string, edit func(*web.SiteSpec)) (read, live string) {
		t.Helper()
		s := e.siteObj(t, blog)
		spec := s.Spec
		edit(&spec)
		req := changeset.Request{Title: what, Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: web.Site.Name(), ID: blog, Spec: mustJSON(spec)}}}
		var shells []string
		for _, r := range s.Status.Releases {
			if r.Ready && r.ID != s.Status.Release {
				p := path.Join(system.AccountDir(e.slug), releaseDir("blog", r.ID), "x.php")
				e.write(t, p, []byte(evalShell))
				shells = append(shells, p)
			}
		}
		req.DryRun = true
		_, err := e.Submit(t, req)
		if err != nil && !ErrWebShell.Is(err) {
			t.Fatalf("%s: %v", what, err)
		}
		if err != nil {
			file := paramOf(err, ErrWebShell, "file")
			rest, ok := strings.CutPrefix(file, releaseDir("blog", "")+"/")
			if read, _, _ = strings.Cut(rest, "/"); !ok || read == "" {
				t.Fatalf("%s: refused for %q", what, file)
			}
		}
		for _, p := range shells {
			if err := files.Remove(ctx, p); err != nil {
				t.Fatal(err)
			}
		}
		req.DryRun = false
		e.MustApply(t, req)
		return read, e.siteObj(t, blog).Status.Release
	}
	expect := func(what, read, live, wantRead, wantLive string) {
		t.Helper()
		if read != wantRead || live != wantLive {
			t.Errorf("%s: the check read %q and %q went live, wanted %q and %q", what, read, live, wantRead, wantLive)
		}
	}

	// A new release of the app lets go of the release the deploy held the
	// site at, and is built and made live by the change itself.
	read, r3 := change("upgrade", func(s *web.SiteSpec) { s.Source.Archive = v2 })
	if read != "" || r3 == r1 || r3 == r2 || r3 == "" {
		t.Fatalf("upgrade: the check read %q and %q went live", read, r3)
	}
	read, live := change("back to the first release of the app", func(s *web.SiteSpec) { s.Source.Archive = v1 })
	expect("back to the first release of the app", read, live, r2, r2)
	read, live = change("hold", func(s *web.SiteSpec) { s.Release = r1 })
	expect("hold", read, live, r1, r1)
	read, live = change("let go", func(s *web.SiteSpec) { s.Release = "" })
	expect("let go", read, live, r2, r2)
	// A release of the app the site had before keeps it where the
	// settings hold it.
	read, live = change("upgrade while held", func(s *web.SiteSpec) { s.Source.Archive, s.Release = v2, r1 })
	expect("upgrade while held", read, live, r1, r1)
	read, live = change("let go on the upgrade", func(s *web.SiteSpec) { s.Release = "" })
	expect("let go on the upgrade", read, live, r3, r3)
	read, live = change("hold where it is", func(s *web.SiteSpec) { s.Release = r3 })
	expect("hold where it is", read, live, "", r3)
	// One it never had lets go of the release the settings name, kept or
	// not, and builds a new one.
	read, r4 := change("upgrade naming a kept release", func(s *web.SiteSpec) { s.Source.Archive, s.Release = v3, r1 })
	if read != "" || r4 == "" || r4 == r1 || r4 == r3 {
		t.Fatalf("upgrade naming a kept release: the check read %q and %q went live", read, r4)
	}
}

// A site's findings are those in the folder web hosting keeps the site's
// files in, which the server works out from the site rather than each
// screen: another site's, another account's, or those of what isn't a
// site aren't among them, and a folder narrows them further.
func TestFindingsOfASite(t *testing.T) {
	e := newWebEnv(t)
	blog := e.site(t, "blog", web.SiteSource{Type: web.SourceUpload}, nil)
	shop := e.site(t, "shop", web.SiteSource{Type: web.SourceUpload}, nil)
	if got, want := e.siteObj(t, blog).Status.Dir, path.Join(system.AccountDir(e.slug), siteDir("blog")); got != want {
		t.Fatalf("web hosting keeps the site's files in %s, and the module looks in %s", got, want)
	}
	other := e.Account(t)
	at := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	for _, f := range []Finding{
		{Scope: e.scope, Path: "sites/blog/x.php"}, {Scope: e.scope, Path: "sites/blog/wp/y.php"},
		{Scope: e.scope, Path: "sites/blog2/x.php"}, {Scope: e.scope, Path: "sites/shop/x.php"}, {Scope: other, Path: "sites/blog/x.php"},
	} {
		f.Account, f.Engine, f.Rule, f.Title, f.Severity, f.State = f.Scope.ID, "rules", "php.eval.request", "Runs PHP code a request sends", SeverityHigh, StateOpen
		f.FirstSeen, f.LastSeen = at, at
		f.ID = f.key()
		if err := e.m.putFinding(ctx, f); err != nil {
			t.Fatal(err)
		}
	}
	api := apiAs(t, e.Env, e.m, e.Admin)
	for query, want := range map[string][]string{
		"site=" + string(blog):                                  {"sites/blog/wp/y.php", "sites/blog/x.php"},
		"site=" + string(shop):                                  {"sites/shop/x.php"},
		"site=" + string(blog) + "&folder=sites/blog/wp":        {"sites/blog/wp/y.php"},
		"site=" + string(blog) + "&folder=sites":                {"sites/blog/wp/y.php", "sites/blog/x.php"},
		"site=" + string(blog) + "&folder=sites/shop":           nil,
		"site=" + string(blog) + "&account=" + string(other.ID): nil,
		"site=" + string(e.scope.ID):                            nil,
	} {
		resp := api.Get("/api/v1/security/findings?" + query)
		if resp.Code != http.StatusOK {
			t.Fatalf("%s = %d %s", query, resp.Code, resp.Body)
		}
		var got []string
		for _, f := range decodeBody[FindingList](t, resp.Body.Bytes()).Items {
			if f.Account != e.scope.ID {
				t.Errorf("%s listed %s of another account", query, f.Path)
			}
			got = append(got, f.Path)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s = %v, wanted %v", query, got, want)
		}
	}
}

// What a plan's steps bring into a site is read as the check reads it, and
// a step whose files the check can't read fails it rather than being
// passed over, so they never go live unread. Steps of another account, or
// that read from outside its files, which web hosting refuses itself, and
// a switch to the release that is live already bring nothing.
func TestReleaseTargetsFailClosed(t *testing.T) {
	root := system.AccountDir("acme")
	st := siteStatus{Release: "r1", Releases: []siteRelease{{ID: "r1", Ready: true}, {ID: "r2", Ready: true}, {ID: "r3"}}}
	switchTo := func(release string) agent.Step {
		in := switchStep{Release: release}
		in.Site.Account, in.Site.Name = "acme", "blog"
		return agent.Step{Op: opSwitchRelease, Input: in}
	}
	targets, err := releaseTargets("acme", []agent.Step{
		{Op: opExtractArchive, Input: extractStep{Root: root + "/sites/blog", Archive: ".racksail/uploads/u0000000000000001.tar.gz", Format: "tar.gz"}},
		{Op: opCopyTree, Input: copyTreeStep{Account: "acme", From: root + "/sites/shop/current"}},
		switchTo("r2"), switchTo("r1"), switchTo("r3"),
		{Op: opCopyTree, Input: copyTreeStep{Account: "other", From: system.AccountDir("other") + "/sites/x/files"}},
		{Op: opCopyTree, Input: copyTreeStep{Account: "acme", From: "/srv/elsewhere"}},
		{Op: "EnsureDir", Input: "anything"},
	}, "blog", st)
	if err != nil {
		t.Fatal(err)
	}
	want := []releaseTarget{
		{input: ScanReleaseInput{Account: "acme", Path: "sites/blog/.racksail/uploads/u0000000000000001.tar.gz", Format: "tar.gz"}, archive: true},
		{input: ScanReleaseInput{Account: "acme", Path: "sites/shop/current", Format: "dir"}},
		{input: ScanReleaseInput{Account: "acme", Path: "sites/blog/releases/r2", Format: "dir"}, kept: "r2"},
	}
	if !reflect.DeepEqual(targets, want) {
		t.Errorf("targets = %+v", targets)
	}

	for _, c := range []struct {
		step agent.Step
		why  string
	}{
		{agent.Step{Op: opExtractArchive, Input: extractStep{Root: root + "/sites/blog", Archive: ".racksail/uploads/u0000000000000002.tar.zst", Format: "tar.zst"}}, "tar.zst archive"},
		{agent.Step{Op: opCopyTree, Input: copyTreeStep{Account: "acme", From: root + "/sites/../sites/shop/files"}}, "isn't a clean path"},
		{agent.Step{Op: opSwitchRelease, Input: "r2"}, "couldn't be read"},
		{agent.Step{Op: opCopyTree, Input: func() {}}, "couldn't be read"},
	} {
		if targets, err := releaseTargets("acme", []agent.Step{c.step}, "blog", st); err == nil || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%s of %T: %v, %v", c.step.Op, c.step.Input, targets, err)
		}
	}
}
