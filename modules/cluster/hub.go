package cluster

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// TokenLifetime is how long a join token works unless asked otherwise.
const TokenLifetime = 24 * time.Hour

// hub is the cluster's side of the agents' connections: the panel's CA, its
// own certificate and the listener servers join and connect to. It runs
// only while the cluster has servers or one is being added.
type hub struct {
	mu     sync.Mutex
	hub    *agent.Hub
	ca     *agent.CA
	addr   string
	cancel context.CancelFunc
	done   chan struct{}
	// err says why the hub isn't running, for the health check.
	err error
	// clients are the servers' agents' clients, one each, which keep the
	// connections they were handed for the next call.
	clients map[string]*agent.HTTPClient
	// creds are the panel's credentials the running hub presents.
	creds agent.Credentials
}

// clientOf returns the one client of a server's agent the running hub
// hands out: each client keeps connections an agent opened, so a client
// made for every call would soon hold them all.
func (m *Module) clientOf(h *agent.Hub, server store.ID) *agent.HTTPClient {
	m.hub.mu.Lock()
	defer m.hub.mu.Unlock()
	if m.hub.hub != h || h == nil {
		return h.Client(string(server))
	}
	if m.hub.clients == nil {
		m.hub.clients = map[string]*agent.HTTPClient{}
	}
	c, ok := m.hub.clients[string(server)]
	if !ok {
		c = h.Client(string(server))
		m.hub.clients[string(server)] = c
	}
	return c
}

// forget drops a removed server's client.
func (m *Module) forget(server store.ID) {
	m.hub.mu.Lock()
	defer m.hub.mu.Unlock()
	delete(m.hub.clients, string(server))
}

// The module's own secrets: the CA's key and certificate, and the panel's
// certificate the CA issued, which agents check.
const (
	secretCACert    = "ca.crt"
	secretCAKey     = "ca.key"
	secretPanelCert = "panel.crt"
	secretPanelKey  = "panel.key"
)

// moduleRef names one of the module's own secrets, which belong to its
// core.module resource.
func moduleRef(svc *modules.Services, name string) (secrets.Ref, error) {
	if svc == nil || svc.Modules == nil || svc.Secrets == nil {
		return "", errors.New("the cluster module keeps no secrets before it starts")
	}
	id, ok := svc.Modules.Resource("cluster")
	if !ok {
		return "", errors.New("the cluster module has no resource yet")
	}
	return secrets.NewRef(id, name), nil
}

// authority loads the panel's CA and its own credentials, making them the
// first time.
func authority(ctx context.Context, svc *modules.Services) (*agent.CA, agent.Credentials, error) {
	get := func(name string) ([]byte, error) {
		ref, err := moduleRef(svc, name)
		if err != nil {
			return nil, err
		}
		return svc.Secrets.Get(ctx, ref)
	}
	put := func(name string, v []byte) error {
		ref, err := moduleRef(svc, name)
		if err != nil {
			return err
		}
		return svc.Secrets.Put(ctx, ref, v)
	}
	certPEM, errCert := get(secretCACert)
	keyPEM, errKey := get(secretCAKey)
	var ca *agent.CA
	switch {
	case errCert == nil && errKey == nil:
		var err error
		if ca, err = agent.LoadCA(certPEM, keyPEM); err != nil {
			return nil, agent.Credentials{}, err
		}
	case errors.Is(errCert, secrets.ErrNotFound) && errors.Is(errKey, secrets.ErrNotFound):
		var err error
		if ca, keyPEM, err = agent.NewCA("Racksail cluster", time.Now()); err != nil {
			return nil, agent.Credentials{}, err
		}
		// The key first: a certificate kept without it would be useless.
		if err := put(secretCAKey, keyPEM); err != nil {
			return nil, agent.Credentials{}, err
		}
		if err := put(secretCACert, ca.CertPEM()); err != nil {
			return nil, agent.Credentials{}, err
		}
	default:
		return nil, agent.Credentials{}, errors.Join(errCert, errKey)
	}
	panelCert, errCert := get(secretPanelCert)
	panelKey, errKey := get(secretPanelKey)
	creds := agent.Credentials{CertPEM: panelCert, KeyPEM: panelKey, CAPEM: ca.CertPEM()}
	if errCert == nil && errKey == nil {
		if _, err := creds.TLSCertificate(); err == nil && !creds.NeedsRenewal(time.Now()) {
			return ca, creds, nil
		}
	}
	key, csr, err := agent.NewKeyAndCSR("racksail://panel")
	if err != nil {
		return nil, agent.Credentials{}, err
	}
	cert, err := ca.SignCSR(csr, agent.Identity{Role: agent.RolePanel}, time.Now())
	if err != nil {
		return nil, agent.Credentials{}, err
	}
	if err := put(secretPanelKey, key); err != nil {
		return nil, agent.Credentials{}, err
	}
	if err := put(secretPanelCert, cert); err != nil {
		return nil, agent.Credentials{}, err
	}
	return ca, agent.Credentials{CertPEM: cert, KeyPEM: key, CAPEM: ca.CertPEM()}, nil
}

// hubAddress is where the hub listens: the hub port on the address the
// panel listens on. A panel kept to loopback, as in development, keeps its
// hub there on any free port, so two such panels on one machine don't
// collide; no server elsewhere could join it anyway.
func hubAddress(svc *modules.Services) string {
	host := "::"
	if svc != nil {
		if h, _, err := net.SplitHostPort(svc.Config.Panel.Listen); err == nil && h != "" {
			host = h
		}
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() || host == "localhost" {
		return net.JoinHostPort(host, "0")
	}
	return net.JoinHostPort(host, strconv.Itoa(agent.DefaultHubPort))
}

// ensureHub starts the hub when it isn't running.
func (m *Module) ensureHub(ctx context.Context) (*agent.Hub, *agent.CA, error) {
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return nil, nil, ErrHubUnavailable.New("reason", "the cluster module hasn't started")
	}
	m.hub.mu.Lock()
	defer m.hub.mu.Unlock()
	if m.hub.hub != nil {
		return m.hub.hub, m.hub.ca, nil
	}
	ca, creds, err := authority(ctx, svc)
	if err != nil {
		m.hub.err = err
		return nil, nil, ErrHubUnavailable.Wrap(err, "reason", err.Error())
	}
	log := svc.Log
	if log == nil {
		log = slog.Default()
	}
	h, err := agent.NewHub(agent.HubOptions{
		CA: ca, Credentials: creds, Log: log,
		Tokens:  m.redeem,
		Members: m.member,
	})
	if err != nil {
		m.hub.err = err
		return nil, nil, err
	}
	addr := m.listen
	if addr == "" {
		addr = hubAddress(svc)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		m.hub.err = err
		return nil, nil, ErrHubUnavailable.Wrap(err, "reason", err.Error())
	}
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := h.Serve(runCtx, ln); err != nil {
			log.Warn("the cluster's hub stopped", "error", err)
		}
	}()
	m.hub.hub, m.hub.ca, m.hub.addr, m.hub.cancel, m.hub.done, m.hub.err = h, ca, ln.Addr().String(), cancel, done, nil
	m.hub.creds = creds
	log.Info("the cluster's hub is listening", "address", m.hub.addr)
	return h, ca, nil
}

// renewHub restarts the running hub when the panel's certificate it
// presents is due for renewal: the hub can't swap certificates while it
// runs, and the agents connect again on their own.
func (m *Module) renewHub(ctx context.Context) {
	m.hub.mu.Lock()
	due := m.hub.hub != nil && m.hub.creds.NeedsRenewal(time.Now())
	m.hub.mu.Unlock()
	if !due {
		return
	}
	m.stopHub()
	if _, _, err := m.ensureHub(ctx); err != nil {
		if svc := m.services(); svc != nil && svc.Log != nil {
			svc.Log.Warn("restarting the cluster's hub with a renewed certificate", "error", err)
		}
	}
}

// stopHub stops the hub and waits for it.
func (m *Module) stopHub() {
	m.hub.mu.Lock()
	cancel, done := m.hub.cancel, m.hub.done
	m.hub.hub, m.hub.cancel, m.hub.done, m.hub.addr, m.hub.clients = nil, nil, nil, "", nil
	m.hub.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

// running returns the hub while it runs.
func (m *Module) running() (*agent.Hub, string) {
	m.hub.mu.Lock()
	defer m.hub.mu.Unlock()
	return m.hub.hub, m.hub.addr
}

// HubAddress is the address the hub listens on while it runs, and empty
// otherwise. The hub is a listener of the panel's own process, so racksail
// dev, whose server is simulated, has monitoring's check of it reach it
// there.
func (m *Module) HubAddress() string {
	_, addr := m.running()
	return addr
}

// hubError says why the hub couldn't start, if it couldn't.
func (m *Module) hubError() error {
	m.hub.mu.Lock()
	defer m.hub.mu.Unlock()
	return m.hub.err
}

// newToken makes a join token and the secret value kept for it: the
// token's SHA-256 and when it stops working, never the token.
func newToken(lifetime time.Duration, now time.Time) (token string, kept string, expires time.Time, err error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", "", time.Time{}, err
	}
	token = hex.EncodeToString(b)
	expires = now.Add(lifetime).UTC().Truncate(time.Second)
	return token, encodeToken(hashToken(token), expires), expires, nil
}

func hashToken(token string) string {
	s := sha256.Sum256([]byte(token))
	return hex.EncodeToString(s[:])
}

func encodeToken(hash string, expires time.Time) string {
	return "v1:" + hash + ":" + strconv.FormatInt(expires.Unix(), 10)
}

// decodeToken reads a kept token value.
func decodeToken(v string) (hash string, expires time.Time, err error) {
	parts := strings.Split(v, ":")
	if len(parts) != 3 || parts[0] != "v1" || len(parts[1]) != 64 {
		return "", time.Time{}, errors.New("not a join token")
	}
	unix, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil {
		return "", time.Time{}, err
	}
	return parts[1], time.Unix(unix, 0).UTC(), nil
}

// tokenOf reads a server's kept token, if it has one.
func tokenOf(ctx context.Context, svc *modules.Services, s *store.Object[ServerSpec, ServerStatus]) (hash string, expires time.Time, ok bool) {
	if s.Spec.JoinToken == "" || svc == nil || svc.Secrets == nil {
		return "", time.Time{}, false
	}
	v, err := svc.Secrets.Get(ctx, secrets.Ref(s.Spec.JoinToken))
	if err != nil {
		return "", time.Time{}, false
	}
	hash, expires, err = decodeToken(string(v))
	return hash, expires, err == nil
}

// redeem is the hub's token checker: a token works once, before it
// expires, for the server it was made for, which then has joined.
func (m *Module) redeem(ctx context.Context, token, hostname string) (string, error) {
	svc := m.services()
	if svc == nil {
		return "", errors.New("the cluster module hasn't started")
	}
	m.joinMu.Lock()
	defer m.joinMu.Unlock()
	servers, err := listServers(ctx, svc.Store)
	if err != nil {
		return "", err
	}
	offered := hashToken(token)
	now := time.Now()
	for _, s := range servers {
		hash, expires, ok := tokenOf(ctx, svc, s)
		if !ok || s.Deleted() || subtle.ConstantTimeCompare([]byte(hash), []byte(offered)) != 1 {
			continue
		}
		if s.Status.JoinedAt != nil {
			return "", ErrAlreadyJoined.New("server", s.Spec.Name)
		}
		if now.After(expires) {
			return "", fmt.Errorf("the join token of %s expired at %s", s.Spec.Name, expires.Format(time.RFC3339))
		}
		// The join is recorded first, so the change below plans what a
		// joined server gets, such as its DNS secondary. The token then
		// goes from the settings through the change pipeline, and a second
		// use finds nothing to match.
		joined := now.UTC()
		if err := m.writeStatus(ctx, s.ID, func(st *ServerStatus) {
			st.JoinedAt, st.Hostname, st.TokenExpires = &joined, hostname, nil
		}); err != nil {
			return "", err
		}
		spec := s.Spec
		spec.JoinToken = ""
		raw, err := json.Marshal(spec)
		if err != nil {
			return "", err
		}
		_, err = svc.Pipeline.Submit(ctx, changeset.Request{
			Actor: auth.System("cluster"),
			Title: s.Spec.Name + " joined the cluster",
			Changes: []changeset.Change{{
				Op: changeset.OpUpdate, Kind: Server.Name(), ID: s.ID, Revision: s.Revision, Spec: raw, Labels: maps.Clone(s.Labels),
			}},
		})
		if err != nil {
			_ = m.writeStatus(ctx, s.ID, func(st *ServerStatus) { st.JoinedAt, st.Hostname = nil, "" })
			return "", err
		}
		m.publish(ctx, EventJoined, s, "The server "+s.Spec.Name+" joined the cluster.", JoinedData{Server: s.ID, Name: s.Spec.Name, Hostname: hostname})
		return string(s.ID), nil
	}
	return "", errors.New("no server of the cluster has that join token")
}

// member is the hub's member checker: a server belongs while it is in the
// cluster's list, has joined and isn't being removed.
func (m *Module) member(ctx context.Context, server string) (bool, error) {
	svc := m.services()
	if svc == nil {
		return false, nil
	}
	s, err := Server.Get(ctx, svc.Store, store.ID(server))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	return !s.Deleted() && s.Status.JoinedAt != nil, nil
}

// writeStatus changes some fields of a server's status, keeping the rest.
func (m *Module) writeStatus(ctx context.Context, id store.ID, fn func(st *ServerStatus)) error {
	svc := m.services()
	return svc.Store.Write(ctx, store.WriteMeta{Actor: "module:cluster"}, func(tx store.Tx) error {
		s, err := Server.Get(ctx, tx, id)
		if err != nil {
			return err
		}
		st := s.Status
		fn(&st)
		raw, err := json.Marshal(st)
		if err != nil {
			return err
		}
		return tx.UpdateStatus(ctx, id, raw)
	})
}
