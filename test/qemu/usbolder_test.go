package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/updates"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

func TestHidesData(t *testing.T) {
	for version, want := range map[string]bool{
		"0.2.0-beta.1": false, "0.2.0-beta.2": false, "0.2.0-beta.2.nightly.20261223.69": true, "0.2.0-beta.3": true, "0.2.0": true, "1.0.0": true,
		"0.0.0-dev": true, "90.0.0-dev": true,
	} {
		if hides, err := hidesData(version); err != nil || hides != want {
			t.Errorf("%s hides the server's own data: %v (%v)", version, hides, err)
		}
	}
	if _, err := hidesData("beta"); err == nil {
		t.Error("beta is a version")
	}
}

// Disks that another system left are taken in by their serial numbers, in
// the order given, whatever else the panel offers.
func TestAdopt(t *testing.T) {
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			fmt.Fprint(w, `{"candidates":[
				{"source":"mdadm","fsType":"xfs","members":[{"serial":"racksail1"}]},
				{"source":"disk","fsType":"xfs","members":[{"serial":"racksail0","partition":1}]},
				{"source":"disk","fsType":"ext4","members":[{"serial":"racksail2","partition":3}]},
				{"source":"disk","fsType":"xfs","members":[{"serial":"racksail1","partition":1}]}]}`)
			return
		}
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		said, _ := json.Marshal(body)
		asked = append(asked, r.Method+" "+r.URL.Path+" "+string(said))
		fmt.Fprint(w, `{"id":"chg_1","state":"applied"}`)
	}))
	defer srv.Close()
	p := &session{panel: srv.URL, client: srv.Client()}
	if err := p.adopt(t.Context(), "array", "racksail1", "racksail2"); err != nil {
		t.Fatal(err)
	}
	want := `POST /api/v1/storage/pools {"confirm":"array","spec":{"disks":[` +
		`{"fileSystem":"xfs","partition":1,"role":"data","serial":"racksail1","slot":"disk1"},{"fileSystem":"ext4","partition":3,"role":"data","serial":"racksail2","slot":"disk2"}],` +
		`"fileSystem":"xfs","import":{"source":"disks"},"name":"array","readOnly":true,"type":"parity"}}`
	if len(asked) != 1 || asked[0] != want {
		t.Errorf("asked for %q\nwant %s", asked, want)
	}
	over, cancel := context.WithCancel(t.Context())
	cancel()
	if err := p.adopt(over, "array", "racksail9"); err == nil {
		t.Error("a disk was taken in that isn't there")
	}
}

// A line runs in a container the way Docker's own command has it run.
func TestInsideAContainer(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 isn't installed")
	}
	installStubs(t, map[string]string{"ssh": trySSH, "sudo": "#!/bin/sh\nexec \"$@\"\n"})
	dir, err := os.MkdirTemp("", "engine")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	l, err := net.Listen("unix", filepath.Join(dir, "docker.sock"))
	if err != nil {
		t.Fatal(err)
	}
	var ran []string
	code := 0
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch what := r.Method + " " + r.URL.Path; what {
		case "POST /containers/films/exec":
			var in struct{ Cmd []string }
			json.NewDecoder(r.Body).Decode(&in)
			ran = in.Cmd
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"Id":"run1"}`)
		case "POST /exec/run1/start":
			fmt.Fprint(w, "Metropolis\r\nNosferatu\r\n")
		case "GET /exec/run1/json":
			fmt.Fprintf(w, `{"ExitCode":%d}`, code)
		default:
			http.Error(w, "no such container", http.StatusNotFound)
		}
	})}
	go srv.Serve(l)
	defer srv.Close()
	a := &appServer{trialServers: trialServers{host: &host{ssh: SSH{Key: "unused", Port: 22, User: "admin"}}}, trialTimes: trialTimes{engine: l.Addr().String()}}
	const line = `cd "/media" && ls | grep -v '%s'`
	said, err := a.inside(t.Context(), "films", line)
	if err != nil || !slices.Equal(lines(said), []string{"Metropolis", "Nosferatu"}) || !slices.Equal(ran, []string{"sh", "-c", line}) {
		t.Errorf("%q said %q (%v)", ran, said, err)
	}
	code = 2
	if said, err := a.inside(t.Context(), "films", line); err == nil || !strings.Contains(err.Error(), "it ended with 2") {
		t.Errorf("a line that failed said %q (%v)", said, err)
	}
	if said, err := a.inside(t.Context(), "gone", line); err == nil || !strings.Contains(err.Error(), "answered with 404: no such container") {
		t.Errorf("a container that isn't there said %q (%v)", said, err)
	}
}

// An app without a domain opens at a port of the server, with the panel's
// certificate.
func TestWebPort(t *testing.T) {
	apps := `{"items":[{"spec":{"name":"prober"},"status":{"container":{"name":"/apps-prober"}}},` +
		`{"spec":{"name":"jellyfin"},"status":{"container":{"name":"apps-jellyfin"},"web":{"port":62017}}},` +
		`{"spec":{"name":"named"},"status":{"container":{"name":"apps-named"},"web":{"url":"https://media.example.test"}}}]}`
	panel := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/containers/apps":
			fmt.Fprint(w, apps)
		case "/health":
			fmt.Fprint(w, "Healthy\n")
		}
	}))
	defer panel.Close()
	a := &appServer{session: &session{panel: panel.URL, client: panel.Client()}}
	if port, err := a.webPort(t.Context(), "apps-jellyfin"); err != nil || port != 62017 {
		t.Errorf("the port is %d (%v)", port, err)
	}
	for container, want := range map[string]string{
		"apps-prober": "the app in apps-prober has no port in place of a host name: ",
		"apps-named":  "the app in apps-named has no port in place of a host name: {URL:https://media.example.test ",
		"apps-gone":   "no app runs in apps-gone: ",
	} {
		if _, err := a.webPort(t.Context(), container); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%s: %v, not %s", container, err, want)
		}
	}
	if ok, err := opensLikePanel(t.Context(), panel.URL, panel.URL+"/health", "Healthy"); !ok || err != nil {
		t.Errorf("an app that is well doesn't open: %v", err)
	}
	if ok, err := opensLikePanel(t.Context(), panel.URL, panel.URL+"/sign-in", "Healthy"); ok || err == nil || !strings.HasPrefix(err.Error(), "it answers 200 OK: ") {
		t.Errorf("another page counts as the app's: %v", err)
	}
	other := httptest.NewUnstartedServer(panel.Config.Handler)
	other.TLS = &tls.Config{Certificates: []tls.Certificate{selfSigned(t)}}
	other.StartTLS()
	defer other.Close()
	if ok, err := opensLikePanel(t.Context(), panel.URL, other.URL+"/health", "Healthy"); ok || err == nil || !strings.Contains(err.Error(), "not the panel's") {
		t.Errorf("another certificate counts as the panel's: %v", err)
	}
}

// smbclient ends well after commands that didn't.
func TestSMB(t *testing.T) {
	log := filepath.Join(t.TempDir(), "log")
	t.Setenv("LOG", log)
	installStubs(t, map[string]string{"smbclient": `#!/bin/sh
printf '%s\n' "$@" >>"$LOG"
case $* in
*gone*) echo "NT_STATUS_OBJECT_NAME_NOT_FOUND opening remote file" ;;
esac
`})
	u := &USBRun{m: Machine{Forwards: map[int]int{portSMB: 4450}}, media: share{password: "secret"}}
	if err := u.smb(t.Context(), "Films/Metropolis (1927)", `get "a.mkv" "/tmp/a.mkv"`); err != nil {
		t.Error(err)
	}
	said, err := os.ReadFile(log)
	want := "//127.0.0.1/Media\n--port=4450\n--user=viewer%secret\n--directory=Films/Metropolis (1927)\n--command=get \"a.mkv\" \"/tmp/a.mkv\"\n"
	if err != nil || string(said) != want {
		t.Errorf("smbclient got\n%s(%v), want\n%s", said, err, want)
	}
	over, cancel := context.WithCancel(t.Context())
	cancel()
	if err := u.smb(over, "Films", "get gone"); err == nil {
		t.Error("a film that isn't there was read")
	}
}

// The mirror is one that Racksail's own downloads use, for whoever trusts
// its certificate.
func TestMirror(t *testing.T) {
	dir := t.TempDir()
	for name, data := range map[string]string{
		updates.ManifestFile:                        `{"tag":"v1.3.0-beta.2","channel":"beta","assets":[]}`,
		updates.ManifestFile + updates.BundleSuffix: `{}`,
		"racksail-linux-amd64":                      "a program",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r, err := readRelease(dir, "amd64")
	want := release{tag: "v1.3.0-beta.2", version: "1.3.0-beta.2", channel: updates.Beta}
	if err != nil || r != want {
		t.Errorf("the folder has %+v (%v)", r, err)
	}
	sum := strings.Repeat("0a", 32)
	image, err := usb.Image{
		Version: "1.3.0-beta.2+20261220", Kernel: "6.12.57+deb13-amd64",
		Boot:   []usb.File{{Name: usb.KernelFile, SHA256: sum, Size: 1}, {Name: usb.InitrdFile, SHA256: sum, Size: 1}, {Name: usb.HeadersFile, SHA256: sum, Size: 1}},
		Layers: []usb.Layer{{Kind: usb.LayerDebian, SHA256: sum, Size: 1}, {Kind: usb.LayerRacksail, SHA256: sum, Size: 1}},
	}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, usb.ReleaseImage("amd64", false)), image, 0o644); err != nil {
		t.Fatal(err)
	}
	want.image = "1.3.0-beta.2+20261220"
	if r, err := readRelease(dir, "amd64"); err != nil || r != want {
		t.Errorf("with an image the folder has %+v (%v)", r, err)
	}
	m, err := startMirror(dir, r)
	if err != nil {
		t.Fatal(err)
	}
	defer m.stop()
	c := updates.NewClient([]string{m.url})
	// This computer is where the machines find it at mirrorHost.
	here := func(ctx context.Context, network, address string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, network, strings.Replace(address, mirrorHost, "127.0.0.1", 1))
	}
	trust := x509.NewCertPool()
	if !trust.AppendCertsFromPEM([]byte(m.certificate)) {
		t.Fatalf("no certificate in %s", m.certificate)
	}
	c.API, c.Downloads = "https://127.0.0.1:1", "https://127.0.0.1:1"
	c.HTTP = &http.Client{Transport: &http.Transport{DialContext: here, TLSClientConfig: &tls.Config{RootCAs: trust}}}
	releases, err := c.Releases(t.Context())
	if err != nil || len(releases) != 1 || releases[0].Tag != r.tag || releases[0].Channel != updates.Beta {
		t.Errorf("the mirror has %+v (%v)", releases, err)
	}
	files, _ := c.AssetURLs(r.tag, updates.Asset{Name: "racksail-linux-amd64"})
	resp, err := c.HTTP.Get(files[0])
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.ContentLength != int64(len("a program")) {
		t.Errorf("%s answered %s", files[0], resp.Status)
	}
	c.HTTP = &http.Client{Transport: &http.Transport{DialContext: here}}
	if _, err := c.Releases(t.Context()); err == nil {
		t.Error("the mirror works without its certificate")
	}
}
