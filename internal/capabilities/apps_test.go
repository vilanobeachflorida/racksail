package capabilities

import (
	"slices"
	"testing"
)

// An Unraid template's WebUI names the container's port as [PORT:n], the
// port the app's address is reached at as a number, or no port for the
// scheme's own; a page elsewhere is no web interface of the app's.
func TestParseUnraidWebUI(t *testing.T) {
	for _, c := range []struct {
		webUI string
		want  UnraidWebUI
		ok    bool
	}{
		{"http://[IP]:[PORT:8096]", UnraidWebUI{Port: 8096, Mapped: true, Scheme: "http"}, true},
		{"http://[IP]:[PORT:32400]/web", UnraidWebUI{Port: 32400, Mapped: true, Scheme: "http", Path: "/web"}, true},
		{"https://[IP]:[PORT:8443]/", UnraidWebUI{Port: 8443, Mapped: true, Scheme: "https"}, true},
		{"[IP]:[PORT:5050]", UnraidWebUI{Port: 5050, Mapped: true, Scheme: "http"}, true},
		{"http://[IP]:8080/", UnraidWebUI{Port: 8080, Scheme: "http"}, true},
		{"http://[IP]/admin", UnraidWebUI{Port: 80, Scheme: "http", Path: "/admin"}, true},
		{" HTTPS://[ip] ", UnraidWebUI{Port: 443, Scheme: "https"}, true},
		{"https://github.com/linuxserver/docker-plex", UnraidWebUI{}, false},
		{"http://192.0.2.10:8080", UnraidWebUI{}, false},
		{"http://[IP]:99999", UnraidWebUI{}, false},
		{"http://[IP]:[PORT:0]", UnraidWebUI{}, false},
		{"http://[IP]:80a", UnraidWebUI{}, false},
		{"", UnraidWebUI{}, false},
	} {
		got, ok := ParseUnraidWebUI(c.webUI)
		if got != c.want || ok != c.ok {
			t.Errorf("%q is %+v, %v; want %+v, %v", c.webUI, got, ok, c.want, c.ok)
		}
	}
}

// A port the address names as a number is the server's for an app on a
// bridge, mapped to one of the container's, and the container's own on
// the server's network or an address of the app's own.
func TestUnraidWebUIContainerPort(t *testing.T) {
	hostPorts := map[uint16]uint16{8081: 80}
	for _, c := range []struct {
		webUI   string
		bridged bool
		want    uint16
		ok      bool
	}{
		{"http://[IP]:[PORT:80]", true, 80, true},
		{"http://[IP]:8081", true, 80, true},
		{"http://[IP]:8082", true, 0, false},
		{"http://[IP]", true, 0, false},
		{"http://[IP]:8082", false, 8082, true},
		{"http://[IP]/admin", false, 80, true},
	} {
		web, _ := ParseUnraidWebUI(c.webUI)
		if got, ok := web.ContainerPort(c.bridged, hostPorts); got != c.want || ok != c.ok {
			t.Errorf("%q, bridged %v: %d, %v; want %d, %v", c.webUI, c.bridged, got, ok, c.want, c.ok)
		}
	}
}

// dockerMan splits ExtraNetworks at commas and spaces and joins the app to
// each network besides its own; Unraid's Tailscale hook runs for true.
func TestUnraidExtraNetworksAndTailscale(t *testing.T) {
	for _, c := range []struct {
		field, network string
		want           []string
	}{
		{"proxynet, Bridge,db proxynet", "bridge", []string{"proxynet", "db"}},
		{" proxynet\tdb\n", "br0", []string{"proxynet", "db"}},
		{"ProxyNet", "proxynet", nil},
		{" , ", "bridge", nil},
		{"", "bridge", nil},
	} {
		if got := UnraidExtraNetworks(c.field, c.network); !slices.Equal(got, c.want) {
			t.Errorf("%q beside %s: %q, want %q", c.field, c.network, got, c.want)
		}
	}
	for enabled, want := range map[string]bool{"true": true, " True ": true, "false": false, "": false, "yes": false, "1": false} {
		if got := UnraidTailscale(enabled); got != want {
			t.Errorf("TailscaleEnabled %q: %v, want %v", enabled, got, want)
		}
	}
}
