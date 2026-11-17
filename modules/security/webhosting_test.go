package security

import (
	"encoding/json"
	"path"
	"reflect"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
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
