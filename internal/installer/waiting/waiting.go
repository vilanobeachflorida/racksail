// Package waiting answers at the panel's address on a server that runs from
// a USB stick (decision R6) while the pool with its data isn't there. The
// panel's database is on that pool, so the panel itself doesn't start: it
// would set up a new, empty server. This page says which disks are missing
// instead, and the server restarts by itself once they are back. Nobody can
// sign in here, so what it offers besides, restarting now and starting
// without the pool, takes a code that the server's own screen shows.
package waiting

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"html/template"
	"log/slog"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/api/httpapi"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/theme"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// ErrWaiting is what the panel's API answers while the server waits.
var ErrWaiting = i18n.Define("stick.waiting", http.StatusServiceUnavailable,
	"This server waits for the pool with its data, {pool}. Open the panel's address in a browser to see which disks are missing.")

// Options are what a Page works with.
type Options struct {
	Client agent.Client
	// State is what the server's start found.
	State usb.State
	// Hostname names the server.
	Hostname string
	// CodeFile is where the code waits for the server's own screen.
	CodeFile string
	// AllowFrom are the only networks the page answers, when there are any,
	// as for the panel.
	AllowFrom []netip.Prefix
	Log       *slog.Logger
	// Every is how often it looks at the disks, and Settle how long a pool
	// whose disks are all back is given before the server restarts.
	Every, Settle time.Duration
}

// Page is what a server that waits for its pool shows.
type Page struct {
	o     Options
	code  string
	page  *template.Template
	css   template.CSS
	wrong time.Duration

	mu sync.Mutex
	// seen is what the agent last said, once it has.
	seen *agent.StickState
	// restarts says the server is about to, and over that it starts without
	// the pool then.
	restarts, over bool
}

//go:embed page.html
var pageHTML string

// New makes the page, with a new code for the server's screen.
func New(o Options) (*Page, error) {
	if o.Every == 0 {
		o.Every = 5 * time.Second
	}
	if o.Settle == 0 {
		o.Settle = 10 * time.Second
	}
	page, err := template.New("page").Parse(pageHTML)
	if err != nil {
		return nil, err
	}
	look := theme.Default()
	p := &Page{o: o, page: page, css: template.CSS(look.CSS()), code: auth.NewCode(2), wrong: time.Second}
	return p, os.WriteFile(o.CodeFile, []byte(p.code+"\n"), 0o600)
}

// Watch looks at the pool's disks until ctx is done, and has the server
// restart once every one that was missing is back, and its stick is plugged
// in. One whose disks were all there from the start waits for a person, or
// it would restart forever.
func (p *Page) Watch(ctx context.Context) {
	lacked, back := false, time.Time{}
	// What keeps going wrong is logged once.
	said := ""
	warn := func(doing string, err error) {
		if said != err.Error() && ctx.Err() == nil {
			p.o.Log.Warn(doing, "error", err)
			said = err.Error()
		}
	}
	for {
		st, err := agent.StickStatus.Call(ctx, p.o.Client, agent.Empty{}, agent.CallOptions{})
		switch {
		case err != nil:
			warn("looking for the disks of the server's data pool", err)
		case len(st.Missing) > 0:
			lacked, back = true, time.Time{}
		case lacked && back.IsZero():
			back = time.Now()
			p.o.Log.Info("the disks of the server's data pool are back; the server restarts")
		case lacked && time.Since(back) >= p.o.Settle:
			if err := p.restart(ctx, false); err != nil {
				warn("restarting the server", err)
			}
		}
		p.mu.Lock()
		if err == nil {
			p.seen = &st
		}
		done := p.restarts
		p.mu.Unlock()
		if done {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(p.o.Every):
		}
	}
}

// restart has the server restart in a moment, so that whoever asked still
// gets an answer. One that can't now, as without its stick, forgets nothing
// before.
func (p *Page) restart(ctx context.Context, over bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.restarts {
		return nil
	}
	if over {
		if _, err := agent.RestartServer.Call(ctx, p.o.Client, agent.Empty{}, agent.CallOptions{Check: true}); err != nil {
			return err
		}
		if _, err := agent.StartOver.Call(ctx, p.o.Client, agent.Empty{}, agent.CallOptions{}); err != nil {
			return err
		}
		p.o.Log.Warn("the server forgets the pool with its data and starts as a new one")
	}
	if _, err := agent.RestartServer.Call(ctx, p.o.Client, agent.Empty{}, agent.CallOptions{}); err != nil {
		return err
	}
	p.restarts, p.over = true, over
	return nil
}

// Handler answers every request to the panel: the API's with ErrWaiting,
// which programs can tell apart, and all others with the page.
func (p *Page) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", p.serve("state"))
	mux.HandleFunc("GET /restart", p.serve("restart"))
	mux.HandleFunc("GET /start-over", p.serve("start-over"))
	mux.HandleFunc("POST /restart", p.act("restart"))
	mux.HandleFunc("POST /start-over", p.act("start-over"))
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		problem := httpapi.FromError(ErrWaiting.New("pool", p.pool()))
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(problem.Status)
		_ = json.NewEncoder(w).Encode(problem)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		h.Set("Retry-After", "30")
		if !p.allowed(r.RemoteAddr) {
			http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// allowed reports whether an address may see the page.
func (p *Page) allowed(remote string) bool {
	if len(p.o.AllowFrom) == 0 {
		return true
	}
	from, err := netip.ParseAddrPort(remote)
	// A client on IPv4 reaches a dual-stack listener as an IPv4-mapped IPv6
	// address.
	return err == nil && slices.ContainsFunc(p.o.AllowFrom, func(n netip.Prefix) bool { return n.Contains(from.Addr().Unmap()) })
}

func (p *Page) pool() string {
	if p.o.State.Pool == nil {
		return ""
	}
	return p.o.State.Pool.Name
}

// act does what a form asks once its code is right.
func (p *Page) act(what string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		words := wordsFor(r)
		r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
		if !auth.SameHash(auth.HashCode(r.PostFormValue("code")), auth.HashCode(p.code)) {
			p.o.Log.Warn("a wrong code was given to the page of the waiting server", "from", r.RemoteAddr)
			select {
			case <-r.Context().Done():
			case <-time.After(p.wrong):
			}
			p.render(w, r, what, http.StatusForbidden, words.T("installer.waiting.wrong_code"))
			return
		}
		if err := p.restart(r.Context(), what == "start-over"); err != nil {
			p.o.Log.Error("restarting the waiting server", "error", err)
			why := words.T("installer.waiting.failed", "error", err.Error())
			if p.stickOut(r.Context()) {
				why = words.T("installer.waiting.no_stick")
			}
			p.render(w, r, what, http.StatusConflict, why)
			return
		}
		http.Redirect(w, r, "/", http.StatusSeeOther)
	}
}

// stickOut reports whether the stick the server started from was pulled
// out.
func (p *Page) stickOut(ctx context.Context) bool {
	st, err := agent.StickStatus.Call(ctx, p.o.Client, agent.Empty{}, agent.CallOptions{})
	return err == nil && !st.Present
}

func (p *Page) serve(what string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p.render(w, r, what, http.StatusServiceUnavailable, "")
	}
}

// disk is a disk of the pool as the page lists it.
type disk struct {
	Name string
	// Known says the agent has looked for it, and There that it is
	// connected.
	Known, There bool
}

// view is what page.html is filled in with.
type view struct {
	W         installer.Words
	Lang, Dir string
	Nonce     string
	CSS       template.CSS
	Hostname  string
	// What is state, restart or start-over, or restarts once the server is
	// about to.
	What  string
	Over  bool
	Error string
	Pool  string
	Disks []disk
	// Missing says a disk isn't there, and Back that each of them is again.
	Missing, Back bool
	// StickOut says the stick was pulled out, without which the server can't
	// start again.
	StickOut bool
	Problem  string
}

func (p *Page) render(w http.ResponseWriter, r *http.Request, what string, status int, problem string) {
	words := wordsFor(r)
	nonce := make([]byte, 16)
	_, _ = rand.Read(nonce)
	v := view{
		W: words, Lang: words.Tag(), Dir: words.Direction(), Nonce: base64.StdEncoding.EncodeToString(nonce), CSS: p.css,
		Hostname: p.o.Hostname, What: what, Error: problem, Pool: p.pool(), Problem: p.o.State.Problem,
	}
	p.mu.Lock()
	seen := p.seen
	if p.restarts {
		v.What, v.Over = "restarts", p.over
	}
	p.mu.Unlock()
	if p.o.State.Pool != nil {
		for _, d := range p.o.State.Pool.Disks {
			listed := disk{Name: installer.PoolDiskName(words, d), Known: seen != nil}
			listed.There = seen != nil && !slices.Contains(seen.Missing, d)
			v.Missing = v.Missing || listed.Known && !listed.There
			v.Disks = append(v.Disks, listed)
		}
		v.Back = seen != nil && !v.Missing
	}
	v.StickOut = seen != nil && !seen.Present
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'nonce-"+v.Nonce+"'; script-src 'nonce-"+v.Nonce+"'; connect-src 'self'; "+
		"form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
	var b strings.Builder
	if err := p.page.Execute(&b, v); err != nil {
		p.o.Log.Error("rendering the page of the waiting server", "error", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(status)
	_, _ = w.Write([]byte(b.String()))
}

// wordsFor are the page's words, in the browser's language.
func wordsFor(r *http.Request) installer.Words {
	return installer.WordsFor(string(i18n.Negotiate(r.Header.Get("Accept-Language"), installer.Messages().Locales())))
}
