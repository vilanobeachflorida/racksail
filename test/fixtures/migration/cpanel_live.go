package migration

import (
	"encoding/json"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing/fstest"
)

// CPanelServer is a cPanel server reached live: WHM's API, signed in with
// root's token, the files its SSH serves and what its MySQL answers the
// cPanel importer's queries with, as a fixture of the migration's
// simulated sources, at source.json, files/ and mysql/. WHM lists the
// accounts broken and acme, and those AddAccount adds. acme is the
// account CPanelBackup lays out, its home at /home/acme, its FTP accounts
// in /etc/proftpd/acme and its databases in MySQL. pkgacct writes an
// account's archive to /home/cpmove-<account>.tar.gz once its session
// has been asked after Polls times, without the home or the databases
// when it is started with skiphomedir or skipacctdb, and broken's
// pkgacct fails.
type CPanelServer struct {
	// Polls is how many times a pkgacct session is asked after before it
	// is done; set before WHM is asked anything.
	Polls int
	// Writes has pkgacct write more to its working directory,
	// /home/cpmove-<account>/, each time it is asked after until then, as it
	// does while it packs a large home and prints nothing; it removes the
	// directory once the archive is made.
	Writes bool
	// NoState has WHM answer as the versions without
	// get_pkgacct_session_state do, so pkgacct's log alone says how a
	// session stands.
	NoState bool
	// Hangs are the accounts whose pkgacct never finishes, as one stuck on
	// a hung mount: WHM says their sessions run, and their logs stay as
	// they are. Set it before WHM is asked anything, and with Hang after.
	Hangs []string

	token string
	mu    sync.Mutex
	files fstest.MapFS
	// users are the accounts WHM lists, with their main domains, and
	// trees what pkgacct packs of each but broken, by name.
	users   [][2]string
	trees   map[string]map[string]string
	made    map[string]int
	polls   map[string]int
	started []url.Values
	auth    []string
	refused []string
	stalled []string
}

// CPanelRootPassword is root's SSH password on the CPanelServer.
const CPanelRootPassword = "cpanel-demo-password"

// NewCPanelServer is a cPanel server whose WHM takes the API token given,
// with acme's files changed as CPanelBackupWith changes them.
func NewCPanelServer(token string, changes map[string]string) *CPanelServer {
	s := &CPanelServer{Polls: 2, token: token, polls: map[string]int{}, made: map[string]int{},
		users: [][2]string{{"broken", "broken.example"}, {"acme", "example.com"}},
		trees: map[string]map[string]string{"acme": cpanelAccount(nil)}, files: fstest.MapFS{
			"source.json": {Data: []byte(`{"hostname": "cpanel.example.net", "hostKeySeed": "cpanel synthetic host key",
			"passwords": {"root": "` + CPanelRootPassword + `"}, "owners": {"/home/acme": "acme"}, "modes": {"/home/acme": "711"}}`)},
			"mysql/version.tsv": {Data: []byte("10.6.16-MariaDB-log\n")},
			"mysql/databases.tsv": {Data: []byte("acme_wp\tutf8mb4\t65536\nacme_shop\tlatin1\t32768\n" +
				"information_schema\tutf8mb3\t0\nmysql\tutf8mb4\t1048576\n")},
			"mysql/users.tsv": {Data: []byte("root\tlocalhost\t\n" +
				"acme\tlocalhost\t*6C8989366EAF75BB670AD8EA7A7FC1176A95CEF4\n" +
				"acme_wp\tlocalhost\t*02C9A294B198A7CA52D0A0069FC975EB6A1AB7B7\n" +
				"acme_wp\t%\t*02C9A294B198A7CA52D0A0069FC975EB6A1AB7B7\n" +
				"acme_shop\tlocalhost\t*85D2306085AEF16F9749D85E6EEF83447459765A\n" +
				"other_user\tlocalhost\t*0000000000000000000000000000000000000000\n")},
			"mysql/grants.tsv": {Data: []byte(grantRow("acme", "localhost", `acme\_wp`, allPrivileges) +
				grantRow("acme", "localhost", `acme\_shop`, allPrivileges) +
				grantRow("acme_wp", "localhost", `acme\_wp`, allPrivileges) +
				grantRow("acme_wp", "%", `acme\_wp`, allPrivileges) +
				grantRow("acme_shop", "localhost", `acme\_shop`, "YYYY") +
				grantRow("acme_shop", "localhost", `acme\_%`, "Y"))},
			"mysql/tables.tsv":   {Data: []byte("acme_shop\tlocalhost\tacme_shop\torders\n")},
			"mysql/postgres.tsv": {Data: []byte("postgres\ntemplate0\ntemplate1\nacme_reports\n")},
		}}
	s.Change(changes)
	return s
}

// allPrivileges are the 19 privileges of a row of mysql.db as ALL
// PRIVILEGES grants them: each but the right to grant them on.
const allPrivileges = "YYYYYYNYYYYYYYYYYYY"

// grantRow is a row of mysql.db as the grants query selects it and mysql
// --batch prints it, backslashes doubled, with the privileges given Y in
// turn and N for the rest.
func grantRow(user, host, db, privileges string) string {
	cols := []string{user, host, strings.ReplaceAll(db, `\`, `\\`)}
	for i := range 19 {
		cols = append(cols, map[bool]string{true: "Y", false: "N"}[i < len(privileges) && privileges[i] == 'Y'])
	}
	return strings.Join(cols, "\t") + "\n"
}

// Change changes acme's files as CPanelBackupWith does, as the account
// changes between the scan and a copy: its home's and its FTP accounts'
// at once, and what pkgacct packs from then on.
func (s *CPanelServer) Change(changes map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	maps.Copy(s.trees["acme"], changes)
	s.place("acme")
}

// AddAccount adds an account WHM lists after the others, with a site of
// domain in public_html, the mailbox info@domain and no databases.
func (s *CPanelServer) AddAccount(user, domain string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	home := "/home/" + user
	s.users = append(s.users, [2]string{user, domain})
	s.trees[user] = map[string]string{
		"cp/" + user:                        "USER=" + user + "\nDNS=" + domain + "\nPLAN=Business\nCONTACTEMAIL=owner@" + domain + "\n",
		"userdata/main":                     "main_domain: " + domain + "\n",
		"userdata/" + domain:                "documentroot: " + home + "/public_html\nhomedir: " + home + "\nservername: " + domain + "\nuser: " + user + "\n",
		"version":                           "archive version: 4\npkgacct version: 10\n",
		"homedir/public_html/index.html":    "<p>" + domain + "</p>\n",
		"homedir/etc/" + domain + "/passwd": "info:x:1002:1002::" + home + "/mail/" + domain + "/info:" + home + "\n",
		"homedir/etc/" + domain + "/shadow": "info:$6$" + user + "$abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789abcdefghijklmnopqrstu:19700::::::\n",
		"homedir/mail/" + domain + "/info/cur/1700000000.M1P1.cpanel,S=20:2,S": "Subject: Hello\n\nHi.\n",
	}
	s.place(user)
}

// place lays an account's home and FTP accounts out on the server as its
// tree has them.
func (s *CPanelServer) place(user string) {
	home := "files/home/" + user
	for name := range s.files {
		if strings.HasPrefix(name, home+"/") {
			delete(s.files, name)
		}
	}
	for rel, body := range s.trees[user] {
		h, ok := strings.CutPrefix(rel, "homedir/")
		switch {
		case !ok:
		case strings.HasSuffix(h, "/"):
			s.files[home+"/"+strings.TrimSuffix(h, "/")] = &fstest.MapFile{Mode: fs.ModeDir | 0o755}
		default:
			s.files[home+"/"+h] = &fstest.MapFile{Data: []byte(body), Mode: 0o644}
		}
	}
	if ftp, ok := s.trees[user]["proftpdpasswd"]; ok {
		s.files["files/etc/proftpd/"+user] = &fstest.MapFile{Data: []byte(ftp), Mode: 0o640}
	}
}

// Answer has the server's MySQL answer the query the cPanel importer
// names query with rows, tab-separated lines as mysql --batch prints them.
func (s *CPanelServer) Answer(query, rows string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.files["mysql/"+query+".tsv"] = &fstest.MapFile{Data: []byte(rows)}
}

// Hang has the pkgacct of the accounts named never finish from then on,
// in place of those Hangs named, as between two scans.
func (s *CPanelServer) Hang(users ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Hangs = users
}

// Refuse has WHM refuse the functions named from then on, as it refuses
// those a token's ACLs don't allow.
func (s *CPanelServer) Refuse(fns ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refused = append(s.refused, fns...)
}

// Stall has WHM leave each request for the function named about the
// account named unanswered from then on, until the caller gives up on it,
// as one stuck on a hung MySQL.
func (s *CPanelServer) Stall(fn, user string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stalled = append(s.stalled, fn+" "+user)
}

// stalls says whether WHM leaves a request unanswered (Stall).
func (s *CPanelServer) stalls(r *http.Request) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Contains(s.stalled, path.Base(r.URL.Path)+" "+r.URL.Query().Get("user"))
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
	return s.made["acme"]
}

// Archive is the archive pkgacct wrote of acme last.
func (s *CPanelServer) Archive() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f, ok := s.files["files/home/cpmove-acme.tar.gz"]; ok {
		return f.Data
	}
	return nil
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

// pkgacctLog is what a session's log has printed: the start, and once it
// is done, the end.
func pkgacctLog(done bool) string {
	lines := `{"contents":"pkgacct started.\n","partial":0}` + "\n" + `{"contents":"Copying homedir...","partial":1}` + "\n"
	if done {
		lines += `{"contents":"Done\n","partial":0}` + "\n" + `{"contents":"pkgacct completed\n","partial":0}` + "\n"
	}
	return lines
}

// session is the account a pkgacct session packs, and which pkgacct
// started it, by its ID, <account>-<n>.
func (s *CPanelServer) session(id string) (string, url.Values, bool) {
	i := strings.LastIndexByte(id, '-')
	n, err := strconv.Atoi(id[i+1:])
	if i < 0 || err != nil || n < 1 || n > len(s.started) || s.started[n-1].Get("user") != id[:i] {
		return "", nil, false
	}
	return id[:i], s.started[n-1], true
}

// poll asks after a session of an account's once more, which makes its
// archive once it has been asked after Polls times, and says whether it
// is done.
func (s *CPanelServer) poll(id string) bool {
	user, q, _ := s.session(id)
	if slices.Contains(s.Hangs, user) {
		return false
	}
	s.polls[id]++
	work := "files/home/cpmove-" + user + "/homedir.tar"
	if s.Writes && s.polls[id] < s.Polls {
		s.files[work] = &fstest.MapFile{Data: make([]byte, 1024*s.polls[id]), Mode: 0o600}
	}
	if s.polls[id] < s.Polls {
		return false
	}
	if s.polls[id] == s.Polls {
		tree := map[string]string{}
		for rel, body := range s.trees[user] {
			home := strings.HasPrefix(rel, "homedir/")
			db := rel == "mysql.sql" || strings.HasPrefix(rel, "mysql/") || strings.HasPrefix(rel, "psql/")
			if home && q.Get("skiphomedir") == "1" || db && q.Get("skipacctdb") == "1" {
				continue
			}
			tree[rel] = body
		}
		s.files["files/home/cpmove-"+user+".tar.gz"] = &fstest.MapFile{Data: cpanelArchive("cpmove-"+user, true, tree), Mode: 0o600}
		s.made[user]++
	}
	delete(s.files, work)
	return true
}

// ServeHTTP answers WHM API 1.
func (s *CPanelServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.stalls(r) {
		<-r.Context().Done()
		return
	}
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
	refuse := func(reason string) {
		_ = json.NewEncoder(w).Encode(map[string]any{"metadata": map[string]any{"result": 0, "version": 1, "reason": reason}})
	}
	q := r.URL.Query()
	if q.Get("api.version") != "1" || path.Dir(r.URL.Path) != "/json-api" {
		http.NotFound(w, r)
		return
	}
	if slices.Contains(s.refused, path.Base(r.URL.Path)) {
		refuse("Access denied")
		return
	}
	id := q.Get("session_id")
	user, _, known := s.session(id)
	packs := known && s.trees[user] != nil
	switch path.Base(r.URL.Path) {
	case "version":
		whm(map[string]any{"version": "11.124.0.5"})
	case "gethostname":
		whm(map[string]any{"hostname": "cpanel.example.net"})
	case "listaccts":
		var accts []map[string]any
		for _, u := range s.users {
			accts = append(accts, map[string]any{"user": u[0], "domain": u[1]})
		}
		whm(map[string]any{"acct": accts})
	case "listpkgs":
		whm(map[string]any{"pkg": []map[string]any{{"name": "Business", "QUOTA": "10240", "MAXPOP": "50", "MAXSQL": 10, "MAXSUB": "unlimited", "MAXADDON": "5"}}})
	case "list_mysql_databases_and_users":
		if q.Get("user") != "acme" {
			whm(map[string]any{"mysql_databases": map[string]any{}})
			return
		}
		whm(map[string]any{"mysql_databases": map[string][]string{"acme_wp": {"acme_wp"}, "acme_shop": {"acme_shop"}}})
	case "start_background_pkgacct":
		s.started = append(s.started, q)
		whm(map[string]any{"session_id": q.Get("user") + "-" + strconv.Itoa(len(s.started)), "complete_master_log": "master.log"})
	case "get_pkgacct_session_state":
		switch {
		case s.NoState:
			refuse("Unknown app (get_pkgacct_session_state) requested for this version (1) of the API.")
		case known && user == "broken":
			whm(map[string]any{"state": "FAILED"})
		case packs && s.poll(id):
			whm(map[string]any{"state": "COMPLETED"})
		case packs:
			whm(map[string]any{"state": "RUNNING"})
		default:
			refuse("The session " + id + " doesn't exist.")
		}
	case "fetch_pkgacct_master_log":
		switch {
		case known && user == "broken":
			whm(map[string]any{"log": `{"contents":"pkgacct started.\n","partial":0}` + "\n" +
				`{"contents":"ERROR: the account broken has no home directory\n","partial":0}` + "\n"})
		case packs:
			done := s.polls[id] >= s.Polls
			if s.NoState {
				done = s.poll(id)
			}
			whm(map[string]any{"log": pkgacctLog(done)})
		default:
			refuse("The session " + id + " doesn't exist.")
		}
	default:
		http.NotFound(w, r)
	}
}
