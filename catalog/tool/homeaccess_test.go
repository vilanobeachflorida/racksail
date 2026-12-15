package main

import (
	"fmt"
	"maps"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/modules/containers"
)

// Some of the apps for home servers can read and change everything they
// are given, and have no sign-in of their own, so what matters most about
// them is who reaches them. These lists say it for each app, so that no
// change to a recipe opens one without a change here.

// homePanelOnly are the apps, by name, that only people signed in to the
// panel can open, whatever is chosen at install: they ask nobody to sign
// in and would let anyone who reached them run programs, read and change
// files or set up devices.
var homePanelOnly = []string{
	"bazarr", "calibre", "cloudcmd", "handbrake", "jackett", "lazylibrarian", "lm-studio", "medusa", "metube",
	"nzbhydra2", "sickchill", "smokeping", "teslamate", "transmission", "zigbee2mqtt",
}

// homePublicOnly are the apps, by name, that are open to everyone,
// whatever is chosen at install: other servers, or the visitors of other
// sites, have to reach them, and they ask for a sign-in or a key
// themselves.
var homePublicOnly = []string{"authentik", "collabora", "keycloak", "onlyoffice", "shlink", "synapse"}

// homeKnownPasswords are the items whose app starts with a password
// everyone can look up.
var homeKnownPasswords = []string{"bookstack", "grocy", "mealie", "redmine", "wallabag"}

// homeOpenPorts are the ports of the server that apps, by name, open to
// everyone: those other people's programs connect to, as a torrent's
// other downloaders, Git over SSH, a game's players and the devices of
// Syncthing and Plex do.
var homeOpenPorts = map[string][]string{
	"deluge":       {"58946/tcp", "58946/udp"},
	"gitea":        {"2223/tcp"},
	"gitlab":       {"2225/tcp"},
	"gogs":         {"2224/tcp"},
	"minecraft":    {"25565/tcp"},
	"plex":         {"32400/tcp"},
	"qbittorrent":  {"6881/tcp", "6881/udp"},
	"resilio-sync": {"55555/tcp", "55555/udp"},
	"sftpgo":       {"2022/tcp"},
	"syncthing":    {"22000/tcp", "22000/udp"},
	"transmission": {"51413/tcp", "51413/udp"},
}

// homeLANPorts are the ports that apps, by name, open to private networks
// alone: those the devices at home use.
var homeLANPorts = map[string][]string{
	"adguard-home": {"53/tcp", "53/udp"},
	"mosquitto":    {"1883/tcp"},
	"pihole":       {"53/tcp", "53/udp"},
	"tvheadend":    {"9982/tcp"},
	"unifi":        {"10001/udp", "3478/udp", "8080/tcp"},
}

// homePrivate are the networks no one on the internet comes from: private
// ones, those carriers and Tailscale share, and an interface's own.
var homePrivate = []netip.Prefix{
	netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("172.16.0.0/12"), netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("fc00::/7"), netip.MustParsePrefix("fe80::/10"),
}

// checkAccess checks who reaches an item's apps: which ports of the server
// they open, and to whom, and who can open their web interfaces.
func (h *homeEnv) checkAccess(t *testing.T, id string, apps map[string]*homeApp) {
	t.Helper()
	r := h.recipe(t, id)
	choice := slices.IndexFunc(r.Inputs, func(in recipes.Input) bool { return in.Name == "access" })
	for res, app := range apps {
		name := app.Spec.Name
		var everyone, lan []string
		for _, p := range app.Spec.Ports {
			at := fmt.Sprintf("%d/%s", p.Host, p.Protocol)
			switch {
			case !p.Open:
			case len(p.From) == 0:
				everyone = append(everyone, at)
			default:
				lan = append(lan, at)
				for _, from := range p.From {
					n, err := netip.ParsePrefix(from)
					if err != nil || !slices.ContainsFunc(homePrivate, func(p netip.Prefix) bool { return p.Contains(n.Addr()) && p.Bits() <= n.Bits() }) {
						t.Errorf("%s opens port %s to %s, which isn't a private network: %v", name, at, from, err)
					}
				}
			}
		}
		slices.Sort(everyone)
		slices.Sort(lan)
		if !slices.Equal(everyone, homeOpenPorts[name]) || !slices.Equal(lan, homeLANPorts[name]) {
			t.Errorf("%s opens %v to everyone and %v to private networks, not %v and %v", name, everyone, lan, homeOpenPorts[name], homeLANPorts[name])
		}
		if app.Spec.Web == nil {
			continue
		}
		i := slices.IndexFunc(r.Resources, func(x recipes.Resource) bool { return x.Name == res })
		web, _ := r.Resources[i].Spec["web"].(map[string]any)
		access, _ := web["access"].(string)
		want := "${inputs.access}"
		switch {
		case slices.Contains(homePanelOnly, name):
			want = containers.AccessPanel
		case slices.Contains(homePublicOnly, name):
			want = containers.AccessPublic
		case choice < 0:
			t.Errorf("%s doesn't ask who can open %s", id, name)
		}
		if access != want {
			t.Errorf("%s can be opened by %q, not by %q", name, access, want)
		}
	}
	if slices.Contains(homeKnownPasswords, id) && (choice < 0 || r.Inputs[choice].Default != containers.AccessPanel || !strings.Contains(r.Description, "everyone knows")) {
		t.Errorf("%s starts with a password everyone knows, and doesn't say so, or is open to everyone unless something else is chosen", id)
	}
}

// homeSecretsShared are the variables that hold the password or key of an
// app others of its item sign in to: a database or a search engine.
var homeSecretsShared = []string{"MARIADB_PASSWORD", "MEILI_MASTER_KEY", "MONGO_INITDB_ROOT_PASSWORD", "POSTGRES_PASSWORD"}

// homeTypedPasswords are the databases, by name, whose password the app's
// own setup page asks for, so that no other app of the item is given it.
var homeTypedPasswords = []string{"piwigo-mariadb"}

// homeOnShared are the items with a database of their own that are on the
// network all of the server's apps share, as those apps ask LiteLLM by its
// name, and it asks Ollama.
var homeOnShared = []string{"litellm"}

// checkTogether checks what the apps of one item are to each other: alone
// on the network the item makes, as it does when it has several, where
// they find one another by their names, and with the password of their
// database, which is the one asked for at install, where it is needed.
func (h *homeEnv) checkTogether(t *testing.T, id string, inst *homeInstallation, apps map[string]*homeApp) {
	t.Helper()
	networks := h.networks(t, inst)
	if own := len(apps) > 1 && !slices.Contains(homeOnShared, id); len(networks) > 1 || len(networks) == 0 && own {
		t.Fatalf("%s's apps have %d networks of their own", id, len(networks))
	}
	if len(networks) == 1 {
		h.ownNetwork(t, apps, networks[0].Spec.Name)
	}
	if len(apps) == 1 {
		return
	}
	texts := map[string]string{}
	for _, app := range apps {
		c, _ := h.container(t, app)
		texts[app.Spec.Name] = strings.Join(slices.Concat(c.Env, c.Entrypoint[:max(len(c.Entrypoint)-1, 0)], c.Command), "\n")
	}
	names := func(text, name string) bool {
		return regexp.MustCompile(`(^|[^a-z0-9-])` + regexp.QuoteMeta(name) + `([^a-z0-9-]|$)`).MatchString(text)
	}
	for _, app := range apps {
		name := app.Spec.Name
		others := maps.Clone(texts)
		delete(others, name)
		known := false
		for other, text := range others {
			known = known || names(text, name) || names(texts[name], other)
		}
		if !known {
			t.Errorf("%s neither names another app of its item nor is named by one", name)
		}
		if app.Spec.Web != nil {
			continue
		}
		c, _ := h.container(t, app)
		vars := homeVars(c)
		for _, k := range homeSecretsShared {
			v, set := vars[k]
			if !set {
				continue
			}
			shared := false
			for _, text := range others {
				shared = shared || names(text, name) && strings.Contains(text, v)
			}
			if typed := slices.Contains(homeTypedPasswords, name); v == "" || shared == typed {
				t.Errorf("%s's %s is given to another app of its item along with its name: %v", name, k, shared)
			}
		}
	}
}

// homeImageUsers are the apps, by name, whose container starts as root
// though their image doesn't, and whose program runs as root. The image
// has nothing to change user with before its program starts, and the
// volumes are root's.
var homeImageUsers = []string{"mattermost", "pgadmin"}

// Every app that starts as root where its image wouldn't is one whose
// first lines, checked by checkStep, start its program as the image's
// user, or one of the few that can't.
func TestHomeAppsRunAsTheirImagesUser(t *testing.T) {
	cat, err := Load("..")
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range cat.Items {
		for _, res := range it.Recipe.Resources {
			if res.Kind != containers.AppKind.Name() {
				continue
			}
			user, _ := res.Spec["user"].(string)
			name, _ := res.Spec["name"].(string)
			if uid, _, _ := strings.Cut(user, ":"); uid != "0" {
				continue
			}
			if homeSteps[name].runs == "" && !slices.Contains(homeImageUsers, name) {
				t.Errorf("%s's %s runs as root, and nothing here says why", it.Recipe.ID, name)
			}
		}
	}
}

// Each pattern an input's value has to match can be read: a broken one
// would only show once somebody filled that input in.
func TestCatalogInputPatternsCompile(t *testing.T) {
	cat, err := Load("..")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, it := range cat.Items {
		for _, in := range it.Recipe.Inputs {
			if in.Pattern == "" {
				continue
			}
			checked++
			if _, err := regexp.Compile("^(?:" + in.Pattern + ")$"); err != nil {
				t.Errorf("%s's %s: %v", it.Recipe.ID, in.Name, err)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no input in the catalog has a pattern")
	}
}
