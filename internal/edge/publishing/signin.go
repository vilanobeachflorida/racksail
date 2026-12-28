package publishing

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"html"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The panel's sign-in in front of a publication takes three requests. The
// edge asks the panel about every request to the publication (check):
// with a cookie of the publication's host whose session still holds, the
// answer lets the request through with who the person is; without one, a
// browser is sent to the panel (start), which knows the person by its own
// session cookie, which stays on the panel's host. The panel sends them
// back to the publication's host with a one-time code, which the edge
// passes to the panel unasked (callback), and the panel trades it for the
// publication's cookie. A state cookie the check sets binds the code to the
// browser that went to sign in, so nobody can sign someone else in as
// themselves with a code of theirs.
//
// A publication at a port of the server has no host of its own to go back
// to: it is reached where the server is, as the panel is. Its browsers sign
// in to the panel at the very host they reach it at, and go back to that
// host and the publication's port, nowhere else.
const (
	// edgePaths are the panel's paths the edge reaches for publications.
	edgePaths = edge.PanelEdgePaths
	// CheckPrefix is where the edge asks about a publication's requests,
	// followed by its ID.
	CheckPrefix = edgePaths + "check/"
	// CallbackPrefix is where the edge passes the browser coming back from
	// signing in, followed by the publication's ID.
	CallbackPrefix = edgePaths + "sign-in/"
	// StartPath is where the panel's sign-in to a publication starts, among
	// the API's routes.
	StartPath = "/api/v1/edge/sign-in"
	// SignInPath is where, below a publication's own path, the browser
	// comes back from signing in with its code.
	SignInPath = "/.racksail/sign-in"
	// CookieName is the cookie of a publication's host that carries a
	// sign-in, or the state of one that started; at a port of the server,
	// the port follows it (cookieName). The edge keeps it from the
	// upstream.
	CookieName = "racksail_edge"
)

// cookieName is the cookie of publications at a port, or at a host when
// port is 0. Browsers share cookies among all ports of a host, so each port
// has its own, and signing in at one leaves the sign-ins at the others.
func cookieName(port int) string {
	if port == 0 {
		return CookieName
	}
	return CookieName + "_" + strconv.Itoa(port)
}

// checkPath is where the edge asks about a publication's requests. A port
// goes along, as the check reads the cookie before it looks up what the
// publication is.
func checkPath(pub *publication) string {
	path := CheckPrefix + string(pub.ID)
	if pub.Spec.Port != 0 {
		path += "?port=" + strconv.Itoa(pub.Spec.Port)
	}
	return path
}

// Secrets of the sign-in, each 32 random bytes in base64url after a prefix
// that tells them apart.
const (
	tokenPrefix = "edge_"
	statePrefix = "state_"
	stateLife   = 10 * time.Minute
)

var (
	tokenPattern = lazyregexp.New(`^edge_[A-Za-z0-9_-]{43}$`)
	statePattern = lazyregexp.New(`^state_[A-Za-z0-9_-]{43}$`)
	codePattern  = lazyregexp.New(`^[A-Za-z0-9_-]{43}$`)
)

func newSecret(prefix string) string {
	b := make([]byte, 32)
	rand.Read(b)
	return prefix + base64.RawURLEncoding.EncodeToString(b)
}

func hashOf(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// grant is what a one-time code stands for: who signed in, to which
// publication, from which browser and where they go next.
type grant struct {
	publication store.ID
	actor       SessionActor
	state       string
	// host is the publication's host as the browser reaches it, with its
	// port; to is where it goes back to on it, a path and query.
	host    string
	to      string
	expires time.Time
}

// codes keeps one-time codes until they are used or expire. They live a
// minute, so the panel's memory is enough: one lost to a restart is asked
// for again. Each person has a few under way at most, their newest, so
// nobody fills the server's share with sign-ins of their own and keeps
// everyone else from signing in.
type codes struct {
	mu sync.Mutex
	by map[string]grant
	// of are each person's codes under way, oldest first.
	of map[store.ID][]string
}

func newCodes() *codes { return &codes{by: map[string]grant{}, of: map[store.ID][]string{}} }

// person is who stands behind a grant: whoever impersonates someone, or
// the person themselves.
func (g grant) person() store.ID {
	if g.actor.Impersonator != "" {
		return g.actor.Impersonator
	}
	return g.actor.ID
}

// put keeps a code's grant, replacing the person's oldest once they have
// maxCodesEach under way, and reports false while too many sign-ins are
// under way on the server.
func (c *codes) put(hash string, g grant, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	who := g.person()
	mine := slices.DeleteFunc(c.of[who], func(h string) bool {
		other, ok := c.by[h]
		if ok && !now.Before(other.expires) {
			delete(c.by, h)
		}
		return !ok || !now.Before(other.expires)
	})
	for len(mine) >= maxCodesEach {
		delete(c.by, mine[0])
		mine = mine[1:]
	}
	c.of[who] = mine
	if len(c.by) >= maxCodes {
		for h, other := range c.by {
			if !now.Before(other.expires) {
				c.drop(h, other)
			}
		}
		if len(c.by) >= maxCodes {
			if len(mine) == 0 {
				delete(c.of, who)
			}
			return false
		}
	}
	c.by[hash] = g
	c.of[who] = append(c.of[who], hash)
	return true
}

// drop forgets a code.
func (c *codes) drop(hash string, g grant) {
	delete(c.by, hash)
	who := g.person()
	mine := slices.DeleteFunc(c.of[who], func(h string) bool { return h == hash })
	if len(mine) == 0 {
		delete(c.of, who)
		return
	}
	c.of[who] = mine
}

// take returns a code's grant once.
func (c *codes) take(hash string, now time.Time) (grant, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	g, ok := c.by[hash]
	if ok {
		c.drop(hash, g)
	}
	return g, ok && now.Before(g.expires)
}

// verdict is what the check found of a sign-in, kept a little while so a
// page's many requests don't each look it up.
type verdict struct {
	until   time.Time
	allowed bool
	headers http.Header
	// scope, host and port are the publication's, for the page of a refusal.
	scope store.Scope
	host  string
	port  int
}

type verdicts struct {
	mu sync.Mutex
	by map[string]verdict
}

func newVerdicts() *verdicts { return &verdicts{by: map[string]verdict{}} }

func (v *verdicts) get(key string, now time.Time) (verdict, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	got, ok := v.by[key]
	if ok && !now.Before(got.until) {
		delete(v.by, key)
		return verdict{}, false
	}
	return got, ok
}

func (v *verdicts) put(key string, got verdict) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.by) >= maxVerdicts {
		v.by = map[string]verdict{}
	}
	v.by[key] = got
}

// forget drops what was found of a publication's sign-ins, so taking it
// down or changing who may use it takes effect at once.
func (v *verdicts) forget(publication store.ID) {
	prefix := string(publication) + "/"
	v.mu.Lock()
	defer v.mu.Unlock()
	for k := range v.by {
		if strings.HasPrefix(k, prefix) {
			delete(v.by, k)
		}
	}
}

type publication = store.Object[PublicationSpec, PublicationStatus]

// errNotPublished says there is no publication with the panel's sign-in in
// front by that ID.
var errNotPublished = errors.New("no publication with the panel's sign-in in front")

// publication reads a publication with the panel's sign-in in front.
func (s *Service) publication(ctx context.Context, id store.ID) (*publication, error) {
	if !id.Valid() || s.opts.Store == nil {
		return nil, errNotPublished
	}
	r, err := s.opts.Store.Get(ctx, id)
	if store.ErrNotFound.Is(err) {
		return nil, errNotPublished
	}
	if err != nil {
		return nil, err
	}
	if r.Kind != PublicationKind.Name() || r.Deleted() {
		return nil, errNotPublished
	}
	obj, err := PublicationKind.Decode(r)
	if err != nil {
		return nil, err
	}
	if obj.Spec.Access != capabilities.EdgePanel {
		return nil, errNotPublished
	}
	return obj, nil
}

// cookiePath is the path a publication's cookies are for.
func cookiePath(p *publication) string {
	if p.Spec.Path == "" {
		return "/"
	}
	return p.Spec.Path
}

// within reports whether a request path is the publication's or below it.
func within(reqPath, prefix string) bool {
	return prefix == "" || reqPath == prefix || strings.HasPrefix(reqPath, prefix+"/")
}

// secure reports whether the browser reached the edge over HTTPS.
func secure(r *http.Request) bool {
	return r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
}

// reachedAt is where the browser of a request reaches a publication: at its
// host, or at the host of the request when it has a port instead.
func reachedAt(host string, port int, r *http.Request) string {
	if port == 0 {
		return host
	}
	return net.JoinHostPort(edge.NormalizeHost(r.Host), strconv.Itoa(port))
}

// check answers the edge about a request to a publication.
func (s *Service) check(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := store.ID(r.PathValue("publication"))
	now := s.opts.Now()
	port, _ := strconv.Atoi(r.URL.Query().Get("port"))
	cookie := cookieName(port)
	cookies := r.CookiesNamed(cookie)
	for _, c := range cookies {
		if !tokenPattern.MatchString(c.Value) {
			continue
		}
		if v, ok := s.seen.get(string(id)+"/"+hashOf(c.Value), now); ok {
			s.answer(w, r, v)
			return
		}
	}
	pub, err := s.publication(ctx, id)
	if err != nil {
		s.failure(w, r, nil, err, http.StatusNotFound, "edge.signin.not_published.title", "edge.signin.not_published")
		return
	}
	state := ""
	for _, c := range cookies {
		switch {
		case tokenPattern.MatchString(c.Value):
			v, err := s.verify(ctx, c.Value, pub)
			if err != nil {
				s.failure(w, r, pub, err, 0, "", "")
				return
			}
			if v != nil {
				s.answer(w, r, *v)
				return
			}
		case statePattern.MatchString(c.Value):
			state = c.Value
		}
	}
	// Only a browser finding its way to a page can sign in; anything else,
	// such as a script's request once the sign-in ended, is told so.
	if m := r.Header.Get("X-Forwarded-Method"); m != http.MethodGet && m != http.MethodHead {
		s.page(w, r, pub, http.StatusUnauthorized, pageText{title: "edge.signin.sign_in_first.title", message: "edge.signin.sign_in_first"})
		return
	}
	host := edge.NormalizeHost(r.Host)
	base := s.panelBase()
	if pub.Spec.Port != 0 {
		base = s.panelFor(host)
	}
	panel, err := url.Parse(base)
	if err != nil || base == "" {
		s.page(w, r, pub, http.StatusServiceUnavailable, pageText{title: "edge.signin.cant.title", message: "edge.signin.unreachable"})
		return
	}
	uri := r.Header.Get("X-Forwarded-Uri")
	if !strings.HasPrefix(uri, "/") || strings.HasPrefix(uri, "//") {
		uri = cookiePath(pub)
	}
	if at := edge.NormalizeHost(panel.Host); pub.Spec.Port != 0 && at != host {
		// The panel only answers at another name or address of the server,
		// so the publication is visited there too: the way back after
		// signing in is to the host the panel was reached at.
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, "https://"+net.JoinHostPort(at, strconv.Itoa(pub.Spec.Port))+uri, http.StatusFound)
		return
	}
	proto := "https"
	if !secure(r) {
		proto = "http"
	}
	if state == "" {
		state = newSecret(statePrefix)
		http.SetCookie(w, &http.Cookie{
			Name: cookie, Value: state, Path: cookiePath(pub), MaxAge: int(stateLife.Seconds()),
			HttpOnly: true, Secure: secure(r), SameSite: http.SameSiteLaxMode,
		})
	}
	to := r.Host
	if pub.Spec.Port != 0 {
		to = reachedAt("", pub.Spec.Port, r)
	}
	q := url.Values{"publication": {string(pub.ID)}, "to": {proto + "://" + to + uri}, "state": {state}}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, base+StartPath+"?"+q.Encode(), http.StatusFound)
}

// answer writes what the check found of a sign-in.
func (s *Service) answer(w http.ResponseWriter, r *http.Request, v verdict) {
	if !v.allowed {
		text := pageText{title: "edge.signin.no_access.title", message: "edge.signin.no_access"}
		s.render(w, r, s.lookOf(r.Context(), v.scope), http.StatusForbidden, text, reachedAt(v.host, v.port, r), extra{})
		return
	}
	for k, vals := range v.headers {
		w.Header()[k] = vals
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
}

// verify finds whether a sign-in still lets its person through to a
// publication, and with which headers about them: the session is the
// publication's and hasn't expired, what they signed in to the panel with
// still works, and they may use what the publication belongs to. nil says
// it doesn't sign anyone in here: another publication's, as a cookie for a
// path above this one's is, or one that is no more, which is forgotten.
func (s *Service) verify(ctx context.Context, token string, pub *publication) (*verdict, error) {
	hash := hashOf(token)
	sess, err := s.opts.Sessions.Get(ctx, hash)
	if store.ErrNotFound.Is(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if sess.Publication != pub.ID {
		return nil, nil
	}
	now := s.opts.Now()
	gone := func() (*verdict, error) {
		return nil, s.opts.Sessions.Delete(ctx, hash)
	}
	if !now.Before(sess.Expires) {
		return gone()
	}
	user, err := s.opts.Users.User(ctx, sess.Actor.ID)
	if store.ErrNotFound.Is(err) || err == nil && user.Disabled {
		return gone()
	}
	if err != nil {
		return nil, err
	}
	actor := sess.Actor.actor(user.Grants)
	if s.opts.SignedIn != nil && !s.opts.SignedIn.SignedIn(ctx, actor) {
		return gone()
	}
	v := verdict{until: now.Add(verdictLife), scope: pub.Scope, host: pub.Spec.Host, port: pub.Spec.Port}
	target := auth.Target{Scope: pub.Scope, Object: pub.Spec.Owner}
	switch err := s.opts.Authorizer.Authorize(ctx, actor, auth.Permission(pub.Spec.Permission), target); {
	case i18n.ErrForbidden.Is(err):
	case err != nil:
		return nil, err
	default:
		v.allowed = true
		v.headers = http.Header{}
		set := func(name, value string) {
			if value = oneLine(value); value != "" {
				v.headers.Set(name, value)
			}
		}
		set(capabilities.EdgeUserHeader, user.Username)
		set(capabilities.EdgeEmailHeader, user.Email)
		set(capabilities.EdgeNameHeader, user.Name)
		groups, err := s.groups(ctx, user.Grants, pub)
		if err != nil {
			return nil, err
		}
		set(capabilities.EdgeGroupsHeader, strings.Join(groups, ","))
	}
	s.seen.put(string(pub.ID)+"/"+hash, v)
	return &v, nil
}

// groups are a person's roles on what a publication belongs to: those of
// their grants on it, or on a scope that reaches it.
func (s *Service) groups(ctx context.Context, grants []auth.Grant, pub *publication) ([]string, error) {
	var out []string
	covers, _ := s.opts.Authorizer.(auth.GrantChecker)
	for _, g := range grants {
		if g.Object != "" && g.Object != pub.Spec.Owner {
			continue
		}
		reaches := g.Scope == pub.Scope
		if covers != nil && !reaches {
			ok, err := covers.Covers(ctx, g.Scope, pub.Scope)
			if err != nil {
				return nil, err
			}
			reaches = ok
		}
		if reaches && !slices.Contains(out, string(g.Role)) {
			out = append(out, string(g.Role))
		}
	}
	return out, nil
}

// oneLine keeps a header value to one line of printable characters.
func oneLine(v string) string {
	return strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return -1
		}
		return r
	}, v)
}

// destination checks where a browser goes back to after signing in: a
// page of the publication, on its host as the browser reached it. One at a
// port is on the host the browser reached the panel at, which is the
// server's own for sure: any other could be someone else's, who would get
// the code.
func destination(pub *publication, to, panelHost string) (*url.URL, bool) {
	u, err := url.Parse(to)
	if err != nil || len(to) > 4096 || strings.ContainsAny(to, "\\\r\n") || u.Scheme != "https" || u.User != nil || u.Opaque != "" || u.Fragment != "" {
		return nil, false
	}
	host := pub.Spec.Host
	if pub.Spec.Port != 0 {
		if u.Port() != strconv.Itoa(pub.Spec.Port) {
			return nil, false
		}
		host = edge.NormalizeHost(panelHost)
	}
	if host == "" || edge.NormalizeHost(u.Host) != host {
		return nil, false
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			return nil, false
		}
	}
	if u.Path == "" {
		u.Path = "/"
	}
	if strings.HasPrefix(u.Path, "//") || !within(u.Path, pub.Spec.Path) {
		return nil, false
	}
	return u, true
}

// crossSite reports whether the browser came from another site, which
// keeps the panel's session cookie, a strict one, from the request.
func crossSite(r *http.Request) bool {
	site := r.Header.Get("Sec-Fetch-Site")
	return site == "" || site == "cross-site"
}

// start is where the browser comes to the panel to sign in to a
// publication, with the API's sign-in in force: signed in to the panel and
// allowed to use what the publication belongs to, the person is sent back
// to the publication's host with a one-time code; not signed in, to the
// panel's screens, which come back here once they are.
func (s *Service) start(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	q := r.URL.Query()
	state := q.Get("state")
	pub, err := s.publication(ctx, store.ID(q.Get("publication")))
	if err != nil || !statePattern.MatchString(state) {
		s.failure(w, r, nil, err, http.StatusNotFound, "edge.signin.not_published.title", "edge.signin.not_published_start")
		return
	}
	dest, ok := destination(pub, q.Get("to"), r.Host)
	if !ok {
		s.page(w, r, pub, http.StatusBadRequest, pageText{title: "edge.signin.cant.title", message: "edge.signin.wrong_destination"})
		return
	}
	actor, signedIn := auth.ActorFrom(ctx)
	if !signedIn || actor.Pending != "" || actor.Type != auth.ActorUser {
		// The panel's session cookie is strict, so a browser coming from
		// another site doesn't send it; coming again from the panel's own
		// page, it does.
		if !signedIn && q.Get("again") == "" && crossSite(r) {
			q.Set("again", "1")
			s.refresh(w, r, pub, StartPath+"?"+q.Encode())
			return
		}
		q.Del("again")
		http.Redirect(w, r, "/#continue="+url.QueryEscape(StartPath+"?"+q.Encode()), http.StatusSeeOther)
		return
	}
	target := auth.Target{Scope: pub.Scope, Object: pub.Spec.Owner}
	if err := s.opts.Authorizer.Authorize(ctx, actor, auth.Permission(pub.Spec.Permission), target); err != nil {
		if i18n.ErrForbidden.Is(err) {
			host := dest.Hostname()
			if pub.Spec.Port != 0 {
				host = dest.Host
			}
			s.page(w, r, pub, http.StatusForbidden, pageText{title: "edge.signin.no_access.title", message: "edge.signin.no_access_host", params: map[string]any{"host": host}})
			return
		}
		s.failure(w, r, pub, err, 0, "", "")
		return
	}
	code := newSecret("")
	now := s.opts.Now()
	g := grant{publication: pub.ID, actor: actorOf(actor), state: state, host: dest.Host, to: dest.RequestURI(), expires: now.Add(codeLife)}
	if !s.codes.put(hashOf(code), g, now) {
		s.page(w, r, pub, http.StatusServiceUnavailable, pageText{title: "edge.signin.cant.title", message: "edge.signin.server_busy"})
		return
	}
	back := "https://" + dest.Host + strings.TrimSuffix(pub.Spec.Path, "/") + SignInPath + "?code=" + code
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// callback trades a one-time code for the publication's cookie, on the
// publication's host, and sends the browser where it was going.
func (s *Service) callback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	id := store.ID(r.PathValue("publication"))
	code := r.URL.Query().Get("code")
	now := s.opts.Now()
	// The pages are dressed as the publication's host is, while it is
	// still there to say whose that is.
	shown, _ := s.publication(ctx, id)
	expired := func() {
		s.page(w, r, shown, http.StatusBadRequest, pageText{title: "edge.signin.cant.title", message: "edge.signin.expired"})
	}
	if !codePattern.MatchString(code) {
		expired()
		return
	}
	g, ok := s.codes.take(hashOf(code), now)
	if !ok || g.publication != id || !strings.EqualFold(r.Host, g.host) {
		expired()
		return
	}
	cookie := CookieName
	if shown != nil {
		cookie = cookieName(shown.Spec.Port)
	}
	matched := false
	for _, c := range r.CookiesNamed(cookie) {
		if subtle.ConstantTimeCompare([]byte(c.Value), []byte(g.state)) == 1 {
			matched = true
		}
	}
	if !matched {
		s.page(w, r, shown, http.StatusBadRequest, pageText{title: "edge.signin.cant.title", message: "edge.signin.other_browser"})
		return
	}
	pub, err := s.publication(ctx, id)
	if err != nil {
		s.failure(w, r, nil, err, http.StatusNotFound, "edge.signin.not_published.title", "edge.signin.not_published")
		return
	}
	token := newSecret(tokenPrefix)
	if err := s.opts.Sessions.Put(ctx, Session{Hash: hashOf(token), Publication: pub.ID, Actor: g.actor, Created: now, Expires: now.Add(sessionLife)}); err != nil {
		s.failure(w, r, pub, err, 0, "", "")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: cookieName(pub.Spec.Port), Value: token, Path: cookiePath(pub), MaxAge: int(sessionLife.Seconds()),
		HttpOnly: true, Secure: secure(r), SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, g.to, http.StatusSeeOther)
}

// failure answers with a page for what went wrong: errNotPublished as the
// status and words given, anything else as the panel being unable to
// answer, which it logs.
func (s *Service) failure(w http.ResponseWriter, r *http.Request, pub *publication, err error, status int, title, message string) {
	if err == nil || errors.Is(err, errNotPublished) {
		s.page(w, r, pub, status, pageText{title: title, message: message})
		return
	}
	s.opts.Log.Warn("answering a sign-in to a publication", "error", err)
	s.page(w, r, pub, http.StatusServiceUnavailable, pageText{title: "edge.signin.cant.title", message: "edge.signin.check_failed"})
}

// page answers a browser with a short page about a publication, dressed as
// its host is; the server's own look when there is none.
func (s *Service) page(w http.ResponseWriter, r *http.Request, pub *publication, status int, text pageText) {
	scope, host := store.ServerScope(), ""
	if pub != nil {
		scope, host = pub.Scope, reachedAt(pub.Spec.Host, pub.Spec.Port, r)
	}
	s.render(w, r, s.lookOf(r.Context(), scope), status, text, host, extra{})
}

// refresh answers with a page that goes on to target at once, from the
// panel's own page.
func (s *Service) refresh(w http.ResponseWriter, r *http.Request, pub *publication, target string) {
	link := html.EscapeString(target)
	say := s.wordsFor(r)
	more := extra{
		head: `<meta http-equiv="refresh" content="0;url=` + link + `">`,
		body: `<p><a href="` + link + `">` + html.EscapeString(say.say("edge.signin.continue", nil)) + `</a></p>`,
	}
	text := pageText{title: "edge.signin.signing_in.title", message: "edge.signin.signing_in"}
	s.render(w, r, s.lookOf(r.Context(), pub.Scope), http.StatusOK, text, reachedAt(pub.Spec.Host, pub.Spec.Port, r), more)
}
