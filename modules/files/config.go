package files

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// sshTunables are the settings of a login's sign-ins that system hooks at
// system.sshd.config may change: what it may do stays the module's.
type sshTunables struct {
	MaxSessions             int    `json:"maxSessions,omitempty" doc:"How many sessions one connection may have"`
	MaxAuthTries            int    `json:"maxAuthTries,omitempty" doc:"How many sign-in attempts one connection has"`
	ClientAliveInterval     int    `json:"clientAliveInterval,omitempty" doc:"Seconds of silence after which the server checks the client is there; never when zero"`
	ClientAliveCountMax     int    `json:"clientAliveCountMax,omitempty" doc:"How many checks may go unanswered before the connection ends"`
	UnusedConnectionTimeout int    `json:"unusedConnectionTimeout,omitempty" doc:"Seconds a connection without sessions stays open; always when zero"`
	LogLevel                string `json:"logLevel,omitempty" doc:"How much the SSH server logs of the login's sign-ins"`
}

// sshLogLevels are the log levels sshd takes.
var sshLogLevels = []string{"QUIET", "FATAL", "ERROR", "INFO", "VERBOSE", "DEBUG", "DEBUG1", "DEBUG2", "DEBUG3"}

// defaultTunables are a login's settings before any hook changes them.
var defaultTunables = sshTunables{MaxSessions: 10, MaxAuthTries: 6, ClientAliveCountMax: 3, LogLevel: "INFO"}

func (t sshTunables) check() error {
	switch {
	case t.MaxSessions < 0 || t.MaxSessions > 100:
		return fmt.Errorf("maxSessions is from 1 to 100: %w", system.ErrInvalid)
	case t.MaxAuthTries < 0 || t.MaxAuthTries > 20:
		return fmt.Errorf("maxAuthTries is from 1 to 20: %w", system.ErrInvalid)
	case t.ClientAliveInterval < 0 || t.ClientAliveInterval > 3600:
		return fmt.Errorf("clientAliveInterval is from 0 to 3600 seconds: %w", system.ErrInvalid)
	case t.ClientAliveCountMax < 0 || t.ClientAliveCountMax > 10:
		return fmt.Errorf("clientAliveCountMax is from 1 to 10: %w", system.ErrInvalid)
	case t.UnusedConnectionTimeout < 0 || t.UnusedConnectionTimeout > 86400:
		return fmt.Errorf("unusedConnectionTimeout is from 0 to 86400 seconds: %w", system.ErrInvalid)
	case t.LogLevel != "" && !slices.Contains(sshLogLevels, t.LogLevel):
		return fmt.Errorf("logLevel %q isn't one sshd knows: %w", t.LogLevel, system.ErrInvalid)
	}
	return nil
}

// sshdPoint is where system hooks patch a login's settings.
const sshdPoint = hooks.Point("system.sshd.config")

// sshdConfig is what hooks at system.sshd.config are offered: the login
// and what it is for, which they may only make stricter, and its tunables.
var sshdConfig = hooks.ConfigService{
	Point: sshdPoint,
	Description: "Patches the SSH server's settings for one SFTP user or shell login before they are written: maxSessions, maxAuthTries, " +
		"clientAliveInterval, clientAliveCountMax, unusedConnectionTimeout and logLevel. The login, its kind and its account can't change, " +
		"and an SFTP user that only reads can't be made to write.",
	Check: checkSSHDDoc,
	Invariants: []hooks.Invariant{
		hooks.KeepValue("login", "the login the settings are for"),
		hooks.KeepValue("account", "the account the login belongs to"),
		hooks.KeepValue("kind", "what the login is for"),
		hooks.KeepTrue("readOnly", "an SFTP user that only reads"),
	},
}

// declareConfig declares the module's configuration point once.
func declareConfig(reg *hooks.Registry) {
	if reg == nil {
		return
	}
	if _, ok := reg.ConfigService(sshdPoint); !ok {
		_ = reg.DeclareConfig(sshdConfig)
	}
}

// sshdDoc is a login's settings as hooks see them.
func sshdDoc(in LoginInput, t sshTunables) map[string]any {
	doc := map[string]any{"login": in.Login, "account": in.Account, "kind": in.Kind, "readOnly": in.ReadOnly}
	raw, _ := json.Marshal(t)
	var fields map[string]any
	_ = json.Unmarshal(raw, &fields)
	for k, v := range fields {
		doc[k] = v
	}
	return doc
}

// tunablesOf reads the tunables back from a patched document.
func tunablesOf(doc map[string]any) (sshTunables, error) {
	var t sshTunables
	fields := map[string]any{}
	for k, v := range doc {
		switch k {
		case "login", "account", "kind", "readOnly":
		case "maxSessions", "maxAuthTries", "clientAliveInterval", "clientAliveCountMax", "unusedConnectionTimeout", "logLevel":
			fields[k] = v
		default:
			return t, fmt.Errorf("the SSH server's settings for a login have no %s: %w", k, system.ErrInvalid)
		}
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		return t, err
	}
	if err := json.Unmarshal(raw, &t); err != nil {
		return t, fmt.Errorf("the SSH server's settings for a login: %v: %w", err, system.ErrInvalid)
	}
	return t, t.check()
}

func checkSSHDDoc(ctx context.Context, doc map[string]any) error {
	_, err := tunablesOf(doc)
	return err
}

// tunables offers a login's settings to the hooks at system.sshd.config
// and returns what they made of them, or the defaults while the panel has
// no hooks.
func (m *Module) tunables(ctx context.Context, in LoginInput) (sshTunables, error) {
	svc := m.services()
	if svc == nil || svc.Hooks == nil {
		return defaultTunables, nil
	}
	declareConfig(svc.Hooks.Registry)
	res, err := svc.Hooks.PatchConfig(ctx, "sshd", "config", sshdDoc(in, defaultTunables))
	if err != nil {
		return sshTunables{}, err
	}
	return tunablesOf(res.Config)
}
