package migration

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"testing/fstest"
)

// CPanelServer is a cPanel server reached live: WHM's API, signed in with
// root's token, and the files its SSH serves, as a fixture of the
// migration's simulated sources, at source.json and files/. WHM lists the
// accounts acme and broken; pkgacct writes acme's next archive to
// /home/cpmove-acme.tar.gz once its session's log has been read Polls
// times, the archives given in turn and the last for every pkgacct after
// them, and broken's session can't be read.
type CPanelServer struct {
	// Polls is how many times a pkgacct session's log is read before it
	// says the archive is made; set before WHM is asked anything.
	Polls int
	// Writes has pkgacct write more to its working directory,
	// /home/cpmove-acme/, each time its log is read until then, as it
	// does while it packs a large home and prints nothing; it removes the
	// directory once the archive is made.
	Writes bool

	token    string
	mu       sync.Mutex
	files    fstest.MapFS
	archives [][]byte
	made     int
	polls    map[string]int
	started  []url.Values
	auth     []string
}

// CPanelRootPassword is root's SSH password on the CPanelServer.
const CPanelRootPassword = "cpanel-demo-password"

// NewCPanelServer is a cPanel server whose WHM takes the API token given.
func NewCPanelServer(token string, archives ...[]byte) *CPanelServer {
	return &CPanelServer{Polls: 2, token: token, archives: archives, polls: map[string]int{}, files: fstest.MapFS{
		"source.json": {Data: []byte(`{"hostname": "cpanel.example.net", "hostKeySeed": "cpanel synthetic host key",
			"passwords": {"root": "` + CPanelRootPassword + `"}, "owners": {"/home/acme": "acme"}, "modes": {"/home/acme": "711"}}`)},
		"files/home/acme/public_html/index.php": {Data: []byte("<?php echo 'live';\n")},
	}}
}

// Open implements fs.FS, with the archives pkgacct wrote so far.
func (s *CPanelServer) Open(name string) (fs.File, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.files.Open(name)
}

// Made is how many archives pkgacct wrote of acme.
func (s *CPanelServer) Made() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.made
}

// Started is what each pkgacct was started with.
func (s *CPanelServer) Started() []url.Values {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]url.Values(nil), s.started...)
}

// Auth is the Authorization header of each request WHM was asked.
func (s *CPanelServer) Auth() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.auth...)
}

// ServeHTTP answers WHM API 1.
func (s *CPanelServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.auth = append(s.auth, r.Header.Get("Authorization"))
	if r.Header.Get("Authorization") != "whm root:"+s.token {
		http.Error(w, "Access denied", http.StatusForbidden)
		return
	}
	whm := func(data any) {
		_ = json.NewEncoder(w).Encode(map[string]any{"metadata": map[string]any{"result": 1, "version": 1, "reason": "OK"}, "data": data})
	}
	q := r.URL.Query()
	if q.Get("api.version") != "1" || path.Dir(r.URL.Path) != "/json-api" {
		http.NotFound(w, r)
		return
	}
	switch path.Base(r.URL.Path) {
	case "version":
		whm(map[string]any{"version": "11.124.0.5"})
	case "gethostname":
		whm(map[string]any{"hostname": "cpanel.example.net"})
	case "listaccts":
		whm(map[string]any{"acct": []map[string]any{{"user": "broken", "domain": "broken.example"}, {"user": "acme", "domain": "example.com"}}})
	case "listpkgs":
		whm(map[string]any{"pkg": []map[string]any{{"name": "Business", "QUOTA": "10240", "MAXPOP": "50", "MAXSQL": 10, "MAXSUB": "unlimited", "MAXADDON": "5"}}})
	case "start_background_pkgacct":
		s.started = append(s.started, q)
		whm(map[string]any{"session_id": q.Get("user") + "-" + strconv.Itoa(len(s.started)), "complete_master_log": "master.log"})
	case "fetch_pkgacct_master_log":
		id := q.Get("session_id")
		if !strings.HasPrefix(id, "acme-") {
			_ = json.NewEncoder(w).Encode(map[string]any{"metadata": map[string]any{"result": 0, "version": 1, "reason": "The session " + id + " doesn't exist."}})
			return
		}
		s.polls[id]++
		lines := `{"contents":"pkgacct started.\n","partial":0}` + "\n" + `{"contents":"Copying homedir...","partial":1}` + "\n"
		const work = "files/home/cpmove-acme/homedir.tar"
		if s.Writes && s.polls[id] < s.Polls {
			s.files[work] = &fstest.MapFile{Data: make([]byte, 1024*s.polls[id]), Mode: 0o600}
		}
		if s.polls[id] >= s.Polls {
			if s.polls[id] == s.Polls && len(s.archives) > 0 {
				s.files["files/home/cpmove-acme.tar.gz"] = &fstest.MapFile{Data: s.archives[min(s.made, len(s.archives)-1)], Mode: 0o600}
				s.made++
			}
			delete(s.files, work)
			lines += `{"contents":"Done\n","partial":0}` + "\n" + `{"contents":"pkgacct completed\n","partial":0}` + "\n"
		}
		whm(map[string]any{"log": lines})
	default:
		http.NotFound(w, r)
	}
}
