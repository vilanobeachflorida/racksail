package migration

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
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
// with what it needs to reach it, or an add-on's provider of
// provide.importer, with its settings' secret values filled in.
func (m *Module) open(ctx context.Context, mig *store.Object[MigrationSpec, MigrationStatus]) (*opened, error) {
	svc := m.services()
	o := &opened{m: m, mig: mig, sessions: map[string]*remote.Session{}}
	scope := scopeOf(mig)
	if b, ok := source.Lookup(mig.Spec.Source); ok {
		env := source.Env{Migration: mig.ID, Settings: mig.Spec.Settings, Mapping: mig.Spec.Mapping}
		if b.Reach == source.ReachSSH {
			s, err := o.dial(ctx, mig.Spec.Settings.Endpoint())
			if err != nil {
				return nil, err
			}
			env.Session, o.session = s, s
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
