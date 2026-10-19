package capabilities

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
)

type greeter interface{ Greet() string }

type hello string

func (h hello) Greet() string { return string(h) }

var (
	testGreeting = &Capability[greeter]{info: &Info{Name: "test.greeting", Title: "Greetings"}, typ: reflect.TypeFor[greeter]()}
	testGreeters = &Capability[greeter]{info: &Info{Name: "test.greeters", Title: "Greeters", Many: true}, typ: reflect.TypeFor[greeter]()}
)

// Every capability the binary defines has a name, a title, a description
// and an interface, and no name is defined twice.
func TestDefinedCapabilities(t *testing.T) {
	if err := Err(); err != nil {
		t.Fatal(err)
	}
	known := Known()
	if len(known) < 15 {
		t.Fatalf("only %d capabilities are defined", len(known))
	}
	for _, info := range known {
		if info.Description == "" {
			t.Errorf("%s has no description", info.Name)
		}
		if got, ok := Lookup(info.Name); !ok || got != info {
			t.Errorf("Lookup(%s) = %+v, %v", info.Name, got, ok)
		}
	}
	if _, ok := Lookup("dns.nothing"); ok {
		t.Error("Lookup found a capability nobody defined")
	}
}

func TestDefineRefusesBadDefinitions(t *testing.T) {
	d := newDefinitions()
	iface := reflect.TypeFor[greeter]()
	for _, tc := range []struct {
		info Info
		typ  reflect.Type
		want string
	}{
		{Info{Name: "greeting", Title: "Greetings"}, iface, "isn't a capability name"},
		{Info{Name: "Test.Greeting", Title: "Greetings"}, iface, "isn't a capability name"},
		{Info{Name: "test.greeting", Title: "Greetings"}, reflect.TypeFor[hello](), "isn't an interface"},
		{Info{Name: "test.greeting"}, iface, "needs a title"},
	} {
		if err := d.add(&tc.info, tc.typ); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v: %v, want %q", tc.info, err, tc.want)
		}
	}
	if err := d.add(&Info{Name: "test.greeting", Title: "Greetings"}, iface); err != nil {
		t.Fatal(err)
	}
	if err := d.add(&Info{Name: "test.greeting", Title: "Greetings again"}, iface); err == nil || !strings.Contains(err.Error(), "defined twice") {
		t.Errorf("a name defined twice: %v", err)
	}
	if len(d.errs) != 5 {
		t.Errorf("recorded %d problems, want 5", len(d.errs))
	}
}

func TestGetSaysWhatIsMissing(t *testing.T) {
	on := map[string]bool{"dns": true}
	var mu sync.Mutex
	r := NewRegistry(Options{
		Active: func(m string) bool { mu.Lock(); defer mu.Unlock(); return on[m] },
		ModuleName: func(m string) string {
			if m == "dns" {
				return "DNS"
			}
			return ""
		},
	})
	if _, err := testGreeting.Get(r); !ErrNotProvided.Is(err) {
		t.Fatalf("nothing provides it yet: %v", err)
	}
	if err := r.Add("dns", testGreeting.Provide(hello("hi"))); err != nil {
		t.Fatal(err)
	}
	g, err := testGreeting.Get(r)
	if err != nil || g.Greet() != "hi" {
		t.Fatalf("Get = %v, %v", g, err)
	}
	if !testGreeting.Available(r) {
		t.Error("Available says no while the provider is on")
	}

	mu.Lock()
	on["dns"] = false
	mu.Unlock()
	_, err = testGreeting.Get(r)
	if !ErrUnavailable.Is(err) {
		t.Fatalf("the provider is off: %v", err)
	}
	e := i18n.From(err)
	if e.Params["module"] != "DNS" || e.Params["moduleId"] != "dns" || e.Params["capability"] != "Greetings" {
		t.Errorf("params = %v", e.Params)
	}
	if !strings.Contains(err.Error(), "Turn on DNS") {
		t.Errorf("message = %q", err)
	}
	if testGreeting.Available(r) {
		t.Error("Available says yes while the provider is off")
	}

	// A nil registry, as when the API document is exported, provides
	// nothing.
	if _, err := testGreeting.Get(nil); !ErrNotProvided.Is(err) {
		t.Errorf("a nil registry: %v", err)
	}
	if got := testGreeters.All(nil); got != nil {
		t.Errorf("All of a nil registry = %v", got)
	}
}

func TestAddRefusesWhatCantBeProvided(t *testing.T) {
	r := NewRegistry(Options{})
	if err := r.Add("dns", testGreeting.Provide(hello("hi"))); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		module string
		p      Provision
		want   string
	}{
		{"web", testGreeting.Provide(hello("hey")), "both provide"},
		{"dns", testGreeting.Provide(hello("hi")), "twice"},
		{"mail", testGreeters.Provide(nil), "with nothing"},
		{"mail", Provision{}, "empty provision"},
		{"", testGreeters.Provide(hello("x")), "needs the module"},
		{"mail", Provision{info: testGreeting.info, typ: testGreeting.typ, impl: 42}, "isn't a"},
	} {
		if err := r.Add(tc.module, tc.p); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s providing %s: %v, want %q", tc.module, tc.p.Name(), err, tc.want)
		}
	}
	if got := r.Providers("test.greeting"); !slices.Equal(got, []string{"dns"}) {
		t.Errorf("Providers = %v", got)
	}
}

func TestManyProviders(t *testing.T) {
	off := map[string]bool{"mail": true}
	r := NewRegistry(Options{Active: func(m string) bool { return !off[m] }})
	for _, m := range []string{"web", "mail", "dns"} {
		if err := r.Add(m, testGreeters.Provide(hello("from "+m))); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.Add(Core, testGreeters.Provide(hello("from the panel"))); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range testGreeters.All(r) {
		got = append(got, p.Module+": "+p.Impl.Greet())
	}
	if want := []string{"core: from the panel", "dns: from dns", "web: from web"}; !slices.Equal(got, want) {
		t.Errorf("All = %v, want %v", got, want)
	}
	if n := len(testGreeters.Every(r)); n != 4 {
		t.Errorf("Every has %d providers, want 4", n)
	}
	// None of several providers is the one, so Get sends consumers to
	// All, before anything provides the capability too.
	if _, err := testGreeters.Get(r); !errors.Is(err, ErrMany) {
		t.Errorf("Get = %v, want ErrMany", err)
	}
	if _, err := testGreeters.Get(NewRegistry(Options{})); !errors.Is(err, ErrMany) || testGreeters.Available(r) {
		t.Errorf("Get without providers = %v", err)
	}
	if got := r.Provides("mail"); !slices.Equal(got, []Name{"test.greeters"}) {
		t.Errorf("Provides(mail) = %v", got)
	}
	r.Remove("mail")
	if n := len(testGreeters.Every(r)); n != 3 {
		t.Errorf("after Remove, Every has %d providers, want 3", n)
	}
	r.Remove("web")
	r.Remove("dns")
	r.Remove(Core)
	if got := r.Providers("test.greeters"); len(got) != 0 {
		t.Errorf("after removing everyone, Providers = %v", got)
	}
}

// What the panel provides is there whatever Active says.
func TestCoreIsAlwaysOn(t *testing.T) {
	r := NewRegistry(Options{Active: func(string) bool { return false }})
	if err := r.Add(Core, testGreeting.Provide(hello("panel"))); err != nil {
		t.Fatal(err)
	}
	if _, err := testGreeting.Get(r); err != nil {
		t.Fatal(err)
	}
}

func TestRegistryIsSafeForConcurrentUse(t *testing.T) {
	r := NewRegistry(Options{})
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			module := string(rune('a'+i)) + "mod"
			if err := r.Add(module, testGreeters.Provide(hello(module))); err != nil {
				t.Error(err)
			}
			_ = testGreeters.All(r)
			_, _ = testGreeting.Get(r)
		})
	}
	wg.Wait()
	if n := len(testGreeters.All(r)); n != 8 {
		t.Errorf("%d providers, want 8", n)
	}
}
