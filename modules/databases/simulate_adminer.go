package databases

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// The simulated server's Adminer answers as the front page Racksail writes
// for it, and Adminer behind it, would: it signs in with a fresh ticket the
// panel left, once, refuses every other way in, keeps a session to the
// server and user the ticket named, and shows the database it opened with
// its tables, from the simulated engines. Sessions are files in Adminer's
// sessions directory, as PHP keeps them, so new tickets clear the old ones.
func init() {
	sim.RegisterService(adminerUnit, "tcp", "127.0.0.1:"+strconv.Itoa(adminerPort), simAdminer)
}

const (
	// adminerSignedIn is how long a ticket's session lasts, as the front
	// page's RACKSAIL_SESSION_HOURS says.
	adminerSignedIn = 8 * time.Hour
	adminerCookie   = "adminer_sid"
)

// simAdminerSession is what a session keeps: the server, user and database
// the ticket named, until when, and the password Adminer connects with,
// until the person signs out.
type simAdminerSession struct {
	Driver   string `json:"driver"`
	Server   string `json:"server"`
	Username string `json:"username"`
	DB       string `json:"db"`
	Until    int64  `json:"until"`
	Password string `json:"password,omitempty"`
}

var simSessionID = lazyregexp.New(`^[0-9a-f]{32}$`)

func simAdminer(m *sim.Machine, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if r.URL.Path == "/racksail-health" {
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, "ok\n")
		return
	}
	files := m.Backend().Files
	sid, sess := simAdminerOpen(ctx, files, r)
	query := r.URL.Query()
	if query.Has("racksail-ticket") {
		ticket, ok := simTakeTicket(ctx, files, query.Get("racksail-ticket"))
		if !ok {
			simAdminerRefuse(w, "This link was used already or has expired. Open the database from the Racksail panel again.")
			return
		}
		if sid != "" {
			_ = files.Remove(ctx, adminerSession+"/sess_"+sid)
		}
		sid = simNewSessionID()
		sess = &simAdminerSession{
			Driver: ticket.Driver, Server: ticket.Server, Username: ticket.Username, DB: ticket.DB,
			Until: time.Now().Add(adminerSignedIn).Unix(),
		}
		// Adminer signs in with what the ticket carries, then sends the
		// browser on to the database, which a failed sign-in doesn't.
		err := simAdminerConnect(ctx, m, sess.Driver, sess.Server, sess.Username, ticket.Password, sess.DB)
		var refused simRefused
		if err != nil && !errors.As(err, &refused) {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if err == nil {
			sess.Password = ticket.Password
		}
		if !simAdminerSave(ctx, w, files, sid, sess) {
			return
		}
		if err != nil {
			simAdminerLogin(w, sess, err.Error())
			return
		}
		w.Header().Set("Location", "/?"+simAdminerQuery(sess))
		w.WriteHeader(http.StatusFound)
		return
	}
	if sess == nil || sess.Until < time.Now().Unix() {
		simAdminerRefuse(w, "Open databases in Adminer from the Racksail panel.")
		return
	}
	if r.Method == http.MethodPost {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Bad Request", http.StatusBadRequest)
			return
		}
		for key := range r.PostForm {
			if key == "auth" || strings.HasPrefix(key, "auth[") {
				simAdminerRefuse(w, "Adminer signs in through the Racksail panel only.")
				return
			}
		}
	}
	logout := r.Method == http.MethodPost && r.PostForm.Has("logout")
	if !query.Has("username") && !logout {
		w.Header().Set("Location", "?"+simAdminerQuery(sess))
		w.WriteHeader(http.StatusFound)
		return
	}
	if query.Has("username") && (query.Get("username") != sess.Username || query.Get(sess.Driver) != sess.Server) {
		simAdminerRefuse(w, "This session is for another server or user. Open the database from the Racksail panel again.")
		return
	}
	if logout {
		sess.Password = ""
		if simAdminerSave(ctx, w, files, sid, sess) {
			w.Header().Set("Location", "?"+sess.Driver+"="+url.QueryEscape(sess.Server))
			w.WriteHeader(http.StatusFound)
		}
		return
	}
	if sess.Password == "" {
		simAdminerSave(ctx, w, files, sid, sess)
		simAdminerLogin(w, sess, "Session expired, please login again.")
		return
	}
	db := query.Get("db")
	err := simAdminerConnect(ctx, m, sess.Driver, sess.Server, sess.Username, sess.Password, db)
	var tables []simAdminerTable
	if err == nil {
		tables, err = simAdminerTables(ctx, m, sess.Driver, sess.Server, db)
	}
	var refused simRefused
	if errors.As(err, &refused) {
		simAdminerLogin(w, sess, err.Error())
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if !simAdminerSave(ctx, w, files, sid, sess) {
		return
	}
	simAdminerPage(w, sess, db, tables)
}

// simAdminerOpen finds the session a request's cookie names, unless PHP's
// collector would have removed it for being unused.
func simAdminerOpen(ctx context.Context, files system.Files, r *http.Request) (string, *simAdminerSession) {
	c, err := r.Cookie(adminerCookie)
	if err != nil || !simSessionID.MatchString(c.Value) {
		return "", nil
	}
	file := adminerSession + "/sess_" + c.Value
	info, err := files.Stat(ctx, file)
	if err != nil || time.Since(info.ModTime) > sessionLifetime {
		return "", nil
	}
	data, err := files.ReadFile(ctx, file, 64<<10)
	if err != nil {
		return "", nil
	}
	var sess simAdminerSession
	if json.Unmarshal(data, &sess) != nil {
		return "", nil
	}
	return c.Value, &sess
}

// simAdminerSave keeps a session, as PHP does at the end of each request,
// and sends its cookie.
func simAdminerSave(ctx context.Context, w http.ResponseWriter, files system.Files, sid string, sess *simAdminerSession) bool {
	data, err := json.Marshal(sess)
	if err == nil {
		err = files.WriteFile(ctx, adminerSession+"/sess_"+sid, data, 0o600, system.Owner{User: adminerOSUser, Group: adminerOSUser})
	}
	if err != nil {
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return false
	}
	http.SetCookie(w, &http.Cookie{Name: adminerCookie, Value: sid, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	return true
}

func simNewSessionID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// simTicket is a ticket the panel left, which the front page takes once.
type simTicket struct {
	Driver, Server, Username, Password, DB string
}

func simTakeTicket(ctx context.Context, files system.Files, id string) (simTicket, bool) {
	if !ticketPattern.MatchString(id) {
		return simTicket{}, false
	}
	file := adminerTickets + "/" + id + ".json"
	data, err := files.ReadFile(ctx, file, 64<<10)
	_ = files.Remove(ctx, file)
	if err != nil {
		return simTicket{}, false
	}
	var fields map[string]any
	if json.Unmarshal(data, &fields) != nil {
		return simTicket{}, false
	}
	if expires, ok := fields["expires"].(float64); !ok || int64(expires) < time.Now().Unix() {
		return simTicket{}, false
	}
	var values []string
	for _, name := range []string{"driver", "server", "username", "password", "db"} {
		v, ok := fields[name].(string)
		if !ok {
			return simTicket{}, false
		}
		values = append(values, v)
	}
	return simTicket{Driver: values[0], Server: values[1], Username: values[2], Password: values[3], DB: values[4]}, true
}

// simAdminerQuery is where a session's database is in Adminer.
func simAdminerQuery(sess *simAdminerSession) string {
	q := sess.Driver + "=" + url.QueryEscape(sess.Server) + "&username=" + url.QueryEscape(sess.Username)
	if sess.DB != "" {
		q += "&db=" + url.QueryEscape(sess.DB)
	}
	return q
}

// simAdminerServer finds the simulated server Adminer reaches: on its
// socket, or for a server an account runs on the loopback port its
// configuration listens on.
func simAdminerServer(ctx context.Context, m *sim.Machine, driver, server string) (string, error) {
	if driver == "server" {
		if socket, ok := strings.CutPrefix(server, "localhost:"); ok {
			return socket, nil
		}
	} else if dir, port, ok := strings.Cut(server, ":"); ok && strings.HasPrefix(dir, "/") && port != "" {
		return dir, nil
	}
	port, ok := strings.CutPrefix(server, "127.0.0.1:")
	if !ok {
		return "", simRefused(fmt.Sprintf("Unknown server %s.", server))
	}
	files := m.Backend().Files
	dirs, err := files.ReadDir(ctx, configRoot)
	if err != nil {
		return "", err
	}
	for _, d := range dirs {
		name := d.Path[strings.LastIndex(d.Path, "/")+1:]
		for _, conf := range []string{"my.cnf", "postgresql.conf"} {
			data, err := files.ReadFile(ctx, d.Path+"/"+conf, 1<<20)
			if err != nil {
				continue
			}
			if match := simConfigPort.FindSubmatch(data); match != nil && string(match[1]) == port && !simSocketOnly.Match(data) {
				ref := ServerRef{Name: name, Engine: engineMariaDB}
				if conf == "postgresql.conf" {
					ref.Engine = enginePostgreSQL
				}
				return ref.Socket(), nil
			}
		}
	}
	return "", simRefused(fmt.Sprintf("Can't connect to server on '127.0.0.1:%s' (111)", port))
}

// simRefused is why a simulated engine refused Adminer, in its words, which
// Adminer shows on its sign-in page.
type simRefused string

func (r simRefused) Error() string { return string(r) }

var (
	simConfigPort = lazyregexp.New(`(?m)^port = '?(\d+)'?$`)
	simSocketOnly = lazyregexp.New(`(?m)^(listen_addresses = ''|skip_networking = ON)$`)
)

// simAdminerConnect signs in to a simulated server as a user, and opens a
// database when one is named, as the engine's own client does.
func simAdminerConnect(ctx context.Context, m *sim.Machine, driver, server, user, password, db string) error {
	socket, err := simAdminerServer(ctx, m, driver, server)
	if err != nil {
		return err
	}
	name, up, err := simServer(ctx, m, socket)
	if err != nil {
		return err
	}
	pg := driver == "pgsql"
	if !up {
		if pg {
			return simRefused(fmt.Sprintf("connection to server on socket \"%s/.s.PGSQL\" failed: No such file or directory", socket))
		}
		return simRefused(fmt.Sprintf("Can't connect to local server through socket '%s' (2)", socket))
	}
	st, err := simReadState(ctx, m, name)
	if err != nil {
		return err
	}
	if pg {
		u := st.Users[user]
		if u == nil || u.Password != password {
			return simRefused(fmt.Sprintf("FATAL:  password authentication failed for user \"%s\"", user))
		}
		if db != "" && db != "postgres" && !slices.ContainsFunc(postgresRoles, func(role string) bool {
			return slices.Contains(st.Members[user], postgresRole(db, role))
		}) {
			return simRefused(fmt.Sprintf("FATAL:  permission denied for database \"%s\"", db))
		}
		return nil
	}
	if u := st.Users[user+"@localhost"]; u == nil || u.Password != password {
		return simRefused(fmt.Sprintf("Access denied for user '%s'@'localhost' (using password: YES)", user))
	}
	if db != "" && len(st.Grants[user+"@localhost"][db]) == 0 {
		return simRefused(fmt.Sprintf("Access denied for user '%s'@'localhost' to database '%s'", user, db))
	}
	return nil
}

// simReadState reads a simulated server's contents, without changing them.
func simReadState(ctx context.Context, m *sim.Machine, name string) (*simState, error) {
	dir := dataDirOf(name)
	lock := simLock(m, dir)
	lock.Lock()
	defer lock.Unlock()
	return loadState(ctx, m, dir)
}

// simAdminerTable is a table as Adminer lists it.
type simAdminerTable struct {
	Name, Engine string
	Rows, Bytes  int64
}

func simAdminerTables(ctx context.Context, m *sim.Machine, driver, server, db string) ([]simAdminerTable, error) {
	if db == "" {
		return nil, nil
	}
	socket, err := simAdminerServer(ctx, m, driver, server)
	if err != nil {
		return nil, err
	}
	name, _, err := simServer(ctx, m, socket)
	if err != nil {
		return nil, err
	}
	st, err := simReadState(ctx, m, name)
	if err != nil {
		return nil, err
	}
	d, ok := st.Databases[db]
	if !ok {
		return nil, simRefused("Unknown database '" + db + "'")
	}
	var out []simAdminerTable
	for _, t := range sortedKeys(d.Tables) {
		table := d.Tables[t]
		engine := table.Engine
		if engine == "" && driver == "server" {
			engine = "InnoDB"
		}
		out = append(out, simAdminerTable{Name: t, Engine: engine, Rows: table.Rows, Bytes: table.Bytes})
	}
	return out, nil
}

// simAdminerHeaders are the headers Adminer sends with its pages.
func simAdminerHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Frame-Options", "deny")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "origin-when-cross-origin")
}

// simAdminerRefuse answers as the front page's racksail_refuse does.
func simAdminerRefuse(w http.ResponseWriter, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	w.WriteHeader(http.StatusForbidden)
	fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><title>Adminer</title><p style="font-family:sans-serif;margin:3em auto;max-width:32em">%s</p>`, html.EscapeString(message))
}

// simAdminerLogin is Adminer's sign-in page with why signing in failed,
// which it sends with 403, as it does when it can't connect.
func simAdminerLogin(w http.ResponseWriter, sess *simAdminerSession, reason string) {
	simAdminerHeaders(w)
	w.WriteHeader(http.StatusForbidden)
	fmt.Fprintf(w, "<!DOCTYPE html>\n<html lang=\"en\" dir=\"ltr\">\n<meta charset=\"utf-8\">\n<title>Login - Adminer</title>\n"+
		"<div id=\"content\">\n<h2>Login</h2>\n<div class=\"error\">%s</div>\n<p>%s@%s</p>\n</div>\n", html.EscapeString(reason),
		html.EscapeString(sess.Username), html.EscapeString(sess.Server))
}

// simAdminerPage is Adminer's page of a database, with its tables, or of
// the server when no database is open.
func simAdminerPage(w http.ResponseWriter, sess *simAdminerSession, db string, tables []simAdminerTable) {
	simAdminerHeaders(w)
	engine := "MySQL"
	if sess.Driver == "pgsql" {
		engine = "PostgreSQL"
	}
	title := "Server"
	if db != "" {
		title = "Database: " + db
	}
	var b strings.Builder
	fmt.Fprintf(&b, "<!DOCTYPE html>\n<html lang=\"en\" dir=\"ltr\">\n<meta charset=\"utf-8\">\n<meta name=\"robots\" content=\"noindex\">\n"+
		"<title>%s - Adminer</title>\n<div id=\"content\">\n<p id=\"breadcrumb\">%s &raquo; %s\n<h2>%s</h2>\n",
		html.EscapeString(title), engine, html.EscapeString(sess.Server), html.EscapeString(title))
	if db != "" {
		b.WriteString("<h3 id=\"tables-views\">Tables and views</h3>\n")
		if len(tables) == 0 {
			b.WriteString("<p class=\"message\">No tables.</p>\n")
		} else {
			b.WriteString("<table class=\"nowrap\">\n<thead><tr><th>Table<td>Engine<td>Rows<td>Data Length</thead>\n")
			link := "?" + simAdminerQuery(&simAdminerSession{Driver: sess.Driver, Server: sess.Server, Username: sess.Username, DB: db})
			for _, t := range tables {
				fmt.Fprintf(&b, "<tr><th><a href=\"%s&amp;select=%s\">%s</a><td>%s<td>%d<td>%d\n", html.EscapeString(link),
					url.QueryEscape(t.Name), html.EscapeString(t.Name), html.EscapeString(t.Engine), t.Rows, t.Bytes)
			}
			b.WriteString("</table>\n")
		}
	}
	fmt.Fprintf(&b, "</div>\n<div id=\"menu\">\n<h1><a href=\"https://www.adminer.org/\" target=\"_blank\" rel=\"noreferrer noopener\" id=\"h1\">Adminer</a></h1>\n"+
		"<form action=\"\" method=\"post\">\n<p class=\"logout\"><span>Logged as: %s</span> <input type=\"submit\" name=\"logout\" value=\"Logout\">\n</form>\n</div>\n",
		html.EscapeString(sess.Username))
	_, _ = w.Write([]byte(b.String()))
}
