package migration

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

// opened is a source opened for a migration.
type opened struct {
	// importer is checked as every importer is: through ScopedImporter.
	importer hooks.Importer
	// inner is the importer itself, for the optional interfaces of the
	// sources the module comes with.
	inner   any
	session *remote.Session
	// env is what the connect step opened, for a source the module comes
	// with.
	env source.Env
	// upload and fetched are what opening found of the uploaded or
	// fetched archive, which the job keeps in the status.
	upload  *openedUpload
	fetched *FetchedState
	m       *Module
	mig     *store.Object[MigrationSpec, MigrationStatus]
	// sessions are those of the SSH endpoints transfers name, by where
	// they reach.
	sessions map[string]*remote.Session
}

// scope is what an importer is opened for: the migration, with its saved
// settings, which hold references to its own secrets alone.
func scopeOf(mig *store.Object[MigrationSpec, MigrationStatus]) hooks.ImportScope {
	raw, _ := json.Marshal(mig.Spec.Settings)
	return hooks.ImportScope{Migration: mig.ID, Settings: raw}
}

// secret resolves one of the migration's secret settings.
func (m *Module) secret(ctx context.Context, mig *store.Object[MigrationSpec, MigrationStatus], setting hooks.SecretSetting) (string, error) {
	ref, err := scopeOf(mig).Ref(setting)
	if err != nil {
		return "", ErrSourceSecrets.Wrap(err)
	}
	v, err := m.services().Secrets.Get(ctx, ref)
	if err != nil {
		return "", err
	}
	return string(v), nil
}

// endpoint resolves how a source is reached over SSH, with the values of
// the secrets it signs in with.
func (m *Module) endpoint(ctx context.Context, mig *store.Object[MigrationSpec, MigrationStatus], ep *hooks.SSHEndpoint) (remote.Endpoint, error) {
	if ep == nil || ep.Host == "" {
		return remote.Endpoint{}, fmt.Errorf("the source has no SSH settings")
	}
	if !hooks.ValidHostKey(ep.HostKey) {
		return remote.Endpoint{}, ErrNoHostKey.New()
	}
	out := remote.Endpoint{Host: ep.Host, Port: ep.Port, User: ep.User, Fingerprint: ep.HostKey}
	var err error
	switch {
	case ep.Key != "":
		out.Key, err = m.secret(ctx, mig, ep.Key)
	case ep.Password != "":
		out.Password, err = m.secret(ctx, mig, ep.Password)
	default:
		err = ErrSourceSecrets.New()
	}
	return out, err
}

// open connects to a migration's source: a source the module comes with,
// once its connect step opened the reach the settings choose, or an
// add-on's provider of provide.importer, with its settings' secret values
// filled in.
func (m *Module) open(ctx context.Context, mig *store.Object[MigrationSpec, MigrationStatus]) (*opened, error) {
	svc := m.services()
	o := &opened{m: m, mig: mig, sessions: map[string]*remote.Session{}}
	scope := scopeOf(mig)
	if b, ok := source.Lookup(mig.Spec.Source); ok {
		env := source.Env{Migration: mig.ID, Settings: mig.Spec.Settings, Mapping: mig.Spec.Mapping, Reach: b.ReachOf(mig.Spec.Settings),
			Secret: func(ctx context.Context, setting hooks.SecretSetting) (string, error) {
				return m.secret(ctx, mig, setting)
			},
			Places: o.places, Room: o.room, BandwidthKiB: mig.Spec.BandwidthKiB}
		connect := b.Connect
		if connect == nil {
			connect = source.ConnectReach
		}
		if err := connect(ctx, &env, reacher{o}); err != nil {
			return nil, err
		}
		o.env = env
		if o.session == nil {
			o.session = env.Session
		}
		imp, err := b.Open(ctx, env)
		if err != nil {
			return nil, err
		}
		o.importer, o.inner = hooks.ScopedImporter(imp, scope), imp
		return o, nil
	}
	if svc.Hooks == nil || svc.Hooks.Registry == nil {
		return nil, ErrUnknownSource.New("source", mig.Spec.Source)
	}
	reg, ok := svc.Hooks.Registry.Provider(hooks.ProvideImporter, mig.Spec.Source)
	if !ok {
		return nil, ErrUnknownSource.New("source", mig.Spec.Source)
	}
	filled, err := m.filledSettings(ctx, mig)
	if err != nil {
		return nil, err
	}
	v, err := reg.Provider.Open(ctx, filled)
	if err != nil {
		return nil, err
	}
	switch imp := v.(type) {
	case auth.Caller:
		o.importer = hooks.RemoteImporter(imp, scope)
	case hooks.Importer:
		o.importer = hooks.ScopedImporter(imp, scope)
	default:
		return nil, fmt.Errorf("the importer %s opened to %T", mig.Spec.Source, v)
	}
	o.inner = v
	return o, nil
}

// Errors of the reaches the migration opens.
var (
	ErrUploadIncomplete = i18n.Define("migration.upload_incomplete", http.StatusConflict,
		"The archive isn't all uploaded yet: {bytes} of {size} are there. Carry on uploading it first.")
	// ErrUploadMismatch is the agent's, so it keeps its code from an agent
	// on another server.
	ErrUploadMismatch = remote.ErrUploadMismatch
)

// openedUpload is the upload a source was opened with: the state the agent
// had of it, with the SHA-256 it was checked to make, and when, so a piece
// that arrived since isn't taken as checked.
type openedUpload struct {
	state   *UploadState
	checked time.Time
}

// reacher opens the reaches of a migration's source for its connect
// step, with the migration's secrets and its staging directory.
type reacher struct{ o *opened }

func (r reacher) SSH(ctx context.Context, ep *hooks.SSHEndpoint) (*remote.Session, error) {
	s, err := r.o.dial(ctx, ep)
	if err == nil && r.o.session == nil {
		r.o.session = s
	}
	return s, err
}

// Uploaded opens the uploaded archive once every piece the settings
// describe is there, as the agent has them rather than as the status last
// said, checking the SHA-256 they make unless that was done since the last
// piece arrived.
func (r reacher) Uploaded(ctx context.Context) (*remote.Archive, error) {
	mig, svc := r.o.mig, r.o.m.services()
	up := mig.Spec.Settings.Upload
	if up == nil {
		return nil, fmt.Errorf("the source has no upload settings")
	}
	dir := remote.UploadDir(mig.ID)
	opts := agent.CallOptions{Owner: mig.ID}
	prev := mig.Status.Upload
	prog := remote.UploadProgress{Parts: []int{}}
	if ours(up, prev) {
		var err error
		if prog, err = remote.UploadStatus.Call(ctx, svc.Agent, remote.UploadStatusInput{Dir: dir}, opts); err != nil {
			return nil, err
		}
	}
	st := uploadState(up, prog, prev)
	if !st.Complete {
		return nil, ErrUploadIncomplete.New("bytes", sizeText(st.Bytes), "size", sizeText(up.SizeBytes))
	}
	started := time.Now().UTC()
	if st.SHA256 == "" || (up.SHA256 != "" && st.SHA256 != up.SHA256) {
		out, err := remote.CheckUpload.Call(ctx, svc.Agent, remote.CheckUploadInput{Dir: dir, SizeBytes: up.SizeBytes, SHA256: up.SHA256}, opts)
		if err != nil {
			return nil, err
		}
		st.SHA256 = out.SHA256
	}
	r.o.upload = &openedUpload{state: st, checked: started}
	return remote.OpenArchive(ctx, svc.Agent, mig.ID, dir)
}

// Fetch fetches an archive for the source into the staging directory and
// opens it. Its name starts with a dot, which the names of the downloads
// transfers ask for never do.
func (r reacher) Fetch(ctx context.Context, ep hooks.HTTPEndpoint, name string) (*remote.Archive, error) {
	dest := downloadDir(r.o) + "/." + safeName(name)
	stats, err := r.o.fetch(ctx, ep, dest)
	if err != nil {
		return nil, err
	}
	r.o.fetched = &FetchedState{SizeBytes: stats.SizeBytes, SHA256: stats.SHA256, At: time.Now().UTC()}
	return remote.OpenArchive(ctx, r.o.m.services().Agent, r.o.mig.ID, dest)
}

// API makes a client of the source's API with its token's value.
func (r reacher) API(ctx context.Context, s source.APISettings) (*source.APIClient, error) {
	token, err := r.o.m.secret(ctx, r.o.mig, source.SettingAPIToken)
	if err != nil {
		return nil, err
	}
	dial, err := r.o.m.dialer(ctx)
	if err != nil {
		return nil, err
	}
	return source.NewAPIClient(s, token, dial)
}

// Mount opens a directory mounted on this server.
func (r reacher) Mount(ctx context.Context, p string) (*remote.Mounted, error) {
	return remote.OpenMounted(ctx, r.o.m.services().Agent, r.o.mig.ID, p)
}

// places opens where the storage module mounted the places of the
// source's pools for the migration, and says why it couldn't open those it
// leaves out.
func (o *opened) places(ctx context.Context) (map[string]*remote.Mounted, map[string]error) {
	out, failed := map[string]*remote.Mounted{}, map[string]error{}
	for place, dir := range o.mig.Status.Mounts {
		m, err := remote.OpenMounted(ctx, o.m.services().Agent, o.mig.ID, dir)
		if err != nil {
			failed[place] = err
			continue
		}
		out[place] = m
	}
	return out, failed
}

// dialer connects to sources' hosts at an address that isn't this
// server's, as SSH sessions check theirs. Tests replace only how the
// address checked is connected to, so the check always runs.
func (m *Module) dialer(ctx context.Context) (source.Dialer, error) {
	own, err := remote.OwnAddresses(ctx, m.services().Agent)
	if err != nil {
		return nil, err
	}
	connect := m.dial
	if connect == nil {
		d := &net.Dialer{Timeout: 30 * time.Second}
		connect = d.DialContext
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		a, err := remote.Address(ctx, host, own, m.resolve)
		if err != nil {
			return nil, err
		}
		return connect(ctx, network, net.JoinHostPort(a.String(), port))
	}, nil
}

// fetch fetches a file over HTTPS into dest, in the staging directory,
// from the address the URL's host checks out at, signed in with the
// secret the endpoint names.
func (o *opened) fetch(ctx context.Context, ep hooks.HTTPEndpoint, dest string) (remote.FetchStats, error) {
	svc := o.m.services()
	u, err := url.Parse(ep.URL)
	if err != nil {
		return remote.FetchStats{}, err
	}
	own, err := remote.OwnAddresses(ctx, svc.Agent)
	if err != nil {
		return remote.FetchStats{}, err
	}
	addr, err := remote.Address(ctx, u.Hostname(), own, o.m.resolve)
	if err != nil {
		return remote.FetchStats{}, err
	}
	in := remote.FetchInput{URL: ep.URL, Addr: addr, CertSHA256: ep.CertSHA256, SHA256: ep.SHA256, Dest: dest, MaxBytes: remote.MaxExtractBytes, BandwidthKiB: o.mig.Spec.BandwidthKiB}
	if r := o.m.stagingRoom(ctx); r.ok {
		in.MaxBytes = max(min(r.free, remote.MaxExtractBytes), 1)
	}
	if ep.Secret != "" {
		v, err := o.m.secret(ctx, o.mig, ep.Secret)
		if err != nil {
			return remote.FetchStats{}, err
		}
		in.Header, in.Value = ep.Header, ep.Prefix+v
	}
	return remote.Fetch.Call(ctx, svc.Agent, in, agent.CallOptions{Owner: o.mig.ID})
}

// filledSettings are the migration's settings with the values of their
// secrets in place of the references, as add-ons get them.
func (m *Module) filledSettings(ctx context.Context, mig *store.Object[MigrationSpec, MigrationStatus]) (json.RawMessage, error) {
	s := mig.Spec.Settings
	fill := func(setting hooks.SecretSetting, field *string) error {
		if *field == "" {
			return nil
		}
		v, err := m.secret(ctx, mig, setting)
		*field = v
		return err
	}
	if s.SSH != nil {
		ssh := *s.SSH
		s.SSH = &ssh
		if err := fill(source.SettingSSHPassword, &ssh.Password); err != nil {
			return nil, err
		}
		if err := fill(source.SettingSSHKey, &ssh.Key); err != nil {
			return nil, err
		}
	}
	if s.Mail != nil {
		mail := *s.Mail
		s.Mail = &mail
		if err := fill(source.SettingMailPasswords, &mail.Passwords); err != nil {
			return nil, err
		}
	}
	if len(s.Options) > 0 {
		opts := maps.Clone(s.Options)
		s.Options = opts
		for _, name := range source.SecretFieldNames() {
			if v, ok := opts[name]; ok && v != "" {
				if err := fill(source.OptionSecret(name), &v); err != nil {
					return nil, err
				}
				opts[name] = v
			}
		}
	}
	return json.Marshal(s)
}

// dial opens a session to an SSH endpoint the migration's settings, or a
// transfer, name.
func (o *opened) dial(ctx context.Context, ep *hooks.SSHEndpoint) (*remote.Session, error) {
	if ep == nil {
		return nil, fmt.Errorf("the source has no SSH settings")
	}
	key := fmt.Sprintf("%s|%d|%s|%s|%s|%s", strings.ToLower(ep.Host), ep.Port, ep.User, ep.HostKey, ep.Key, ep.Password)
	if s, ok := o.sessions[key]; ok {
		return s, nil
	}
	resolved, err := o.m.endpoint(ctx, o.mig, ep)
	if err != nil {
		return nil, err
	}
	s, err := remote.Dial(ctx, o.m.services().Agent, o.mig.ID, resolved, o.m.resolve)
	if err != nil {
		return nil, err
	}
	o.sessions[key] = s
	return s, nil
}
