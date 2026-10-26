package modules

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// panelEdge stands in for the panel's publishing through the edge.
type panelEdge struct {
	*capabilitiestest.Edge
	*serviceCerts
}

// serviceCerts names the fake's field apart from its Certificates method.
type serviceCerts = capabilitiestest.Certificates

func (panelEdge) SignIn() http.Handler { return http.NotFoundHandler() }

// mailer provides mail.sending, as the mail module does.
type mailer struct {
	Base
	provisions []capabilities.Provision
}

func (m mailer) Capabilities(svc *Services) []capabilities.Provision { return m.provisions }

type submission struct{}

func (submission) Submission(ctx context.Context) (capabilities.MailSubmission, error) {
	return capabilities.MailSubmission{Host: "localhost", Port: 587}, nil
}

type noFirewall struct{}

func (noFirewall) Open(ctx context.Context, rd store.Reader, req capabilities.OpeningsRequest) ([]changeset.Change, error) {
	return nil, nil
}

func (noFirewall) Close(ctx context.Context, rd store.Reader, owner store.ID) ([]changeset.Change, error) {
	return nil, nil
}

func (noFirewall) Openings(ctx context.Context, rd store.Reader, owner store.ID) ([]capabilities.FirewallOpening, error) {
	return nil, nil
}

func TestProvideCapabilitiesHoldsModulesToTheirManifests(t *testing.T) {
	for _, tc := range []struct {
		name     string
		provides string
		give     []capabilities.Provision
		want     string
	}{
		{"listed and provided", "[mail.sending, mail.mailboxes]", []capabilities.Provision{capabilities.Mail.Provide(submission{})}, ""},
		{"provided but not listed", "[mail.mailboxes]", []capabilities.Provision{capabilities.Mail.Provide(submission{})}, "doesn't list"},
		{"listed but not provided", "[mail.sending, network.firewall]", []capabilities.Provision{capabilities.Mail.Provide(submission{})}, "doesn't provide it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := NewRegistry()
			m := mailer{Base: NewBase(manifestYAML("mail", "dependencies: {}\ncapabilities: {provides: "+tc.provides+"}\n")), provisions: tc.give}
			if err := reg.Add(m, store.NewKindRegistry()); err != nil {
				t.Fatal(err)
			}
			caps := capabilities.NewRegistry(capabilities.Options{})
			err := ProvideCapabilities(caps, reg, &Services{})
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				if _, err := capabilities.Mail.Get(caps); err != nil {
					t.Error(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

// Modules that provide nothing yet are left to their manifests, so the
// names those list don't need code before the module has any.
func TestProvideCapabilitiesSkipsModulesWithoutProvisions(t *testing.T) {
	reg := NewRegistry()
	m := testModule{NewBase(manifestYAML("net", "required: true\ndependencies: {}\ncapabilities: {provides: [network.firewall]}\n"))}
	if err := reg.Add(m, store.NewKindRegistry()); err != nil {
		t.Fatal(err)
	}
	caps := capabilities.NewRegistry(capabilities.Options{})
	if err := ProvideCapabilities(caps, reg, &Services{Publishing: panelEdge{capabilitiestest.NewEdge(), capabilitiestest.NewCertificates()}}); err != nil {
		t.Fatal(err)
	}
	if _, err := capabilities.Firewall.Get(caps); !capabilities.ErrNotProvided.Is(err) {
		t.Errorf("Get = %v", err)
	}
	// What the panel provides is there all the same: every capability
	// marked as the panel's, which modules may need without a provider.
	if _, err := capabilities.Data.Get(caps); err != nil {
		t.Error(err)
	}
	for _, info := range capabilities.Known() {
		if got := caps.Providers(info.Name); info.Core != slices.Equal(got, []string{capabilities.Core}) {
			t.Errorf("%s is provided by %v", info.Name, got)
		}
	}
}

func TestNewCapabilitiesFollowsTheModulesStates(t *testing.T) {
	reg := NewRegistry()
	kinds := store.NewKindRegistry()
	for _, m := range []Module{
		testModule{NewBase(manifestYAML("network", "required: true\ndependencies: {}\ncapabilities: {provides: [network.firewall]}\n"))},
		mailer{Base: NewBase(manifestYAML("mail", "dependencies: {}\ncapabilities: {provides: [mail.sending]}\n")),
			provisions: []capabilities.Provision{capabilities.Mail.Provide(submission{})}},
	} {
		if err := reg.Add(m, kinds); err != nil {
			t.Fatal(err)
		}
	}
	mgr := NewManager(reg, ManagerOptions{Services: &Services{Kinds: kinds}})
	caps := NewCapabilities(mgr)
	if err := caps.Add("network", capabilities.Firewall.Provide(noFirewall{})); err != nil {
		t.Fatal(err)
	}
	if err := ProvideCapabilities(caps, reg, &Services{}); err != nil {
		t.Fatal(err)
	}
	_, err := capabilities.Mail.Get(caps)
	if !capabilities.ErrUnavailable.Is(err) || !strings.Contains(err.Error(), "Turn on Mail") {
		t.Errorf("mail is off: %v", err)
	}
	mgr.setState("mail", StateActive)
	if _, err := capabilities.Mail.Get(caps); err != nil {
		t.Errorf("mail is active: %v", err)
	}
	mgr.setState("mail", StateStopping)
	if capabilities.Mail.Available(caps) {
		t.Error("mail is stopping, and what it provides is still offered")
	}
}

type siteData struct{ Base }

func (siteData) Backups() []Backup {
	return []Backup{{
		Kind: "web.site",
		Paths: func(ctx context.Context, r *store.Resource) ([]string, error) {
			return []string{"/srv/racksail/sites/" + string(r.ID)}, nil
		},
		Exclude: []string{"cache/*"},
	}}
}

type badData struct {
	Base
	backups []Backup
}

func (b badData) Backups() []Backup { return b.backups }

func TestDataOfEveryModule(t *testing.T) {
	reg := NewRegistry()
	if err := reg.Add(siteData{NewBase(manifestYAML("web", "dependencies: {}\n"))}, store.NewKindRegistry()); err != nil {
		t.Fatal(err)
	}
	data := DataOf(reg)
	if got := data.Kinds(); !slices.Equal(got, []string{"web.site"}) {
		t.Errorf("Kinds = %v", got)
	}
	b, ok := data.Backup("web.site")
	if !ok || b.Exclude[0] != "cache/*" {
		t.Fatalf("Backup = %+v, %v", b, ok)
	}
	paths, err := b.Paths(context.Background(), &store.Resource{Meta: store.Meta{ID: "site_x"}})
	if err != nil || paths[0] != "/srv/racksail/sites/site_x" {
		t.Errorf("Paths = %v, %v", paths, err)
	}
	if _, ok := data.Backup("dns.zone"); ok {
		t.Error("a kind nobody contributes has data")
	}
}

func TestRegistryErrChecksDataContributions(t *testing.T) {
	paths := func(ctx context.Context, r *store.Resource) ([]string, error) { return nil, nil }
	dump := func(ctx context.Context, r *store.Resource, dir string) ([]agent.Step, error) { return nil, nil }
	for want, backups := range map[string][]Backup{
		"a kind of another module":          {{Kind: "dns.zone", Paths: paths}},
		"twice":                             {{Kind: "web.site", Paths: paths}, {Kind: "web.site", Paths: paths}},
		"no paths or dump":                  {{Kind: "web.site"}},
		"without the steps that restore it": {{Kind: "web.site", Dump: dump}},
	} {
		reg := NewRegistry()
		if err := reg.Add(badData{Base: NewBase(manifestYAML("web", "dependencies: {}\n")), backups: backups}, store.NewKindRegistry()); err != nil {
			t.Fatal(err)
		}
		if err := reg.Err(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%+v: %v, want %q", backups, err, want)
		}
	}
}
