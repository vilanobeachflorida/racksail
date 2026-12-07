package mail

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/mail/render"
)

// Roundcube's package runs Roundcube's update script as root when it is
// upgraded and config.inc.php is root's, and the script loads that file,
// which is PHP. The rest of /etc/roundcube is the package's, among it the
// Apache and lighttpd settings it links into those servers' own, which
// they read as root. So /etc/roundcube takes no raw file: the agent
// renders config.inc.php itself from webmail's settings, as
// ConfigureCyrus writes Cyrus's configuration.

// roundcubeEtc is where Roundcube reads its configuration.
var roundcubeEtc = path.Dir(render.RoundcubeConfig)

// webmailUnit is the service that runs webmail's PHP.
const webmailUnit = render.WebmailBase + ".service"

// desKeyPattern is a key Roundcube's encryption takes: 24 characters, as
// the module makes them.
var desKeyPattern = lazyregexp.New(`^[A-Za-z0-9+/=_.-]{24}$`)

// WebmailColors are the panel theme's colors webmail takes.
type WebmailColors struct {
	Brand   string `json:"brand,omitempty" maxLength:"64" doc:"The color of buttons and selections, as a hex color such as #2f6fdf"`
	OnBrand string `json:"onBrand,omitempty" maxLength:"64" doc:"The color of text on the brand color"`
	Link    string `json:"link,omitempty" maxLength:"64" doc:"The color of links"`
}

// WebmailSettingsInput is what webmail's config.inc.php says.
type WebmailSettingsInput struct {
	ProductName  string         `json:"productName,omitempty" maxLength:"60" doc:"The name webmail shows; Webmail when left out"`
	Plugins      []string       `json:"plugins,omitempty" maxItems:"20" doc:"Roundcube's plugins webmail turns on beside the panel's own"`
	UploadMB     int            `json:"uploadMB" minimum:"1" maximum:"200" doc:"The largest attachment, in MB"`
	SessionHours int            `json:"sessionHours" minimum:"1" maximum:"12" doc:"How long a webmail session lasts, in hours"`
	DESKey       string         `json:"desKey" doc:"The key Roundcube encrypts the passwords it keeps in sessions with: 24 letters, digits or base64's other characters"`
	Colors       *WebmailColors `json:"colors,omitempty" doc:"The panel's colors, when webmail looks like the panel; colors that aren't hex colors are left out"`
}

// Validate implements agent.Input.
func (in WebmailSettingsInput) Validate() error {
	switch {
	case !utf8.ValidString(in.ProductName) || utf8.RuneCountInString(in.ProductName) > 60 || strings.ContainsAny(in.ProductName, "'\\<>\r\n\x00"):
		return fmt.Errorf("webmail's name must be at most 60 characters, without quotes, backslashes or angle brackets: %w", system.ErrInvalid)
	case len(in.Plugins) > 20:
		return fmt.Errorf("webmail takes at most 20 plugins: %w", system.ErrInvalid)
	case in.UploadMB < 1 || in.UploadMB > 200:
		return fmt.Errorf("the largest attachment must be between 1 and 200 MB: %w", system.ErrInvalid)
	case in.SessionHours < 1 || in.SessionHours > 12:
		return fmt.Errorf("a webmail session must last between 1 and 12 hours: %w", system.ErrInvalid)
	case !desKeyPattern.MatchString(in.DESKey):
		return fmt.Errorf("webmail's key must be 24 letters, digits or base64's other characters: %w", system.ErrInvalid)
	}
	for _, p := range in.Plugins {
		if !slices.Contains(WebmailPlugins, p) {
			return fmt.Errorf("%q isn't one of webmail's plugins, %s: %w", p, strings.Join(WebmailPlugins, ", "), system.ErrInvalid)
		}
	}
	if c := in.Colors; c != nil && (len(c.Brand) > 64 || len(c.OnBrand) > 64 || len(c.Link) > 64) {
		return fmt.Errorf("a color must be at most 64 characters: %w", system.ErrInvalid)
	}
	return nil
}

// webmail is what config.inc.php depends on, as render takes it.
func (in WebmailSettingsInput) webmail() render.Webmail {
	w := render.Webmail{ProductName: in.ProductName, Plugins: in.Plugins, UploadMB: in.UploadMB, SessionHrs: in.SessionHours, DESKey: in.DESKey}
	if c := in.Colors; c != nil {
		w.Colors = &render.Colors{Brand: c.Brand, OnBrand: c.OnBrand, Link: c.Link}
	}
	return w
}

// webmailSettings is the operation's input for webmail as the module
// renders it.
func webmailSettings(w render.Webmail) WebmailSettingsInput {
	in := WebmailSettingsInput{ProductName: w.ProductName, Plugins: w.Plugins, UploadMB: w.UploadMB, SessionHours: w.SessionHrs, DESKey: w.DESKey}
	if c := w.Colors; c != nil {
		in.Colors = &WebmailColors{Brand: c.Brand, OnBrand: c.OnBrand, Link: c.Link}
	}
	return in
}

// ConfigureWebmail writes webmail's config.inc.php.
var ConfigureWebmail = agent.Register(agent.Def[WebmailSettingsInput, agent.Result]{
	Name:    "mail.ConfigureWebmail",
	Summary: "Configure webmail",
	Description: "Writes Roundcube's config.inc.php from webmail's settings, for root and webmail's user alone to read, then restarts " +
		"webmail's PHP when it runs. Nothing happens when the file is as it would be written.",
	Sensitive: true,
	Effects: func(in WebmailSettingsInput) []system.Effect {
		return []system.Effect{
			{Type: system.EffectFile, Action: "write", Target: render.RoundcubeConfig},
			{Type: system.EffectService, Action: "restart", Target: webmailUnit},
		}
	},
	Run: func(ctx context.Context, env *agent.Env, in WebmailSettingsInput) (agent.Result, error) {
		content := render.RoundcubeConfigFile(in.webmail())
		// No link below /etc is followed on the way to the file.
		files := env.System.Files.Beneath("/etc")
		same, err := writtenWith(ctx, files, render.RoundcubeConfig, content, 0o640, render.WebmailUser)
		if err != nil {
			return agent.Result{}, err
		}
		if same {
			env.RememberFile(ctx, render.RoundcubeConfig, content)
			return agent.Unchanged(), nil
		}
		res := agent.Changed(system.Effect{Type: system.EffectFile, Action: "write", Target: render.RoundcubeConfig, DiskBytes: int64(len(content))})
		if !env.Check {
			if err := ensureRootDir(ctx, files, roundcubeEtc); err != nil {
				return agent.Result{}, err
			}
			if err := files.WriteFile(ctx, render.RoundcubeConfig, content, 0o640, system.Owner{Group: render.WebmailUser}); err != nil {
				return agent.Result{}, err
			}
			env.RememberFile(ctx, render.RoundcubeConfig, content)
		}
		if st, err := env.System.Units.Status(ctx, webmailUnit); err != nil || !st.Active() {
			return res, nil
		}
		if env.Check {
			res.Effects = append(res.Effects, system.Effect{Type: system.EffectService, Action: "restart", Target: webmailUnit})
			return res, nil
		}
		r, err := invoke[agent.Result](ctx, env, agent.RestartUnit, agent.UnitInput{Name: webmailUnit})
		if err != nil {
			return res, err
		}
		res.Effects = append(res.Effects, r.Effects...)
		return res, nil
	},
})

// RemoveWebmailSettings removes webmail's config.inc.php.
var RemoveWebmailSettings = agent.Register(agent.Def[NoInput, agent.Result]{
	Name:        "mail.RemoveWebmailSettings",
	Summary:     "Remove webmail's settings",
	Description: "Removes the config.inc.php ConfigureWebmail wrote for Roundcube, which is no longer checked for changes afterwards.",
	Effects: func(NoInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "remove", Target: render.RoundcubeConfig}}
	},
	Run: func(ctx context.Context, env *agent.Env, _ NoInput) (agent.Result, error) {
		files := env.System.Files.Beneath("/etc")
		if _, err := files.Stat(ctx, render.RoundcubeConfig); missing(err) {
			env.Forget(ctx, render.RoundcubeConfig)
			return agent.Unchanged(), nil
		} else if err != nil {
			return agent.Result{}, err
		}
		if !env.Check {
			if err := files.Remove(ctx, render.RoundcubeConfig); err != nil {
				return agent.Result{}, err
			}
			env.Forget(ctx, render.RoundcubeConfig)
		}
		return agent.Changed(system.Effect{Type: system.EffectFile, Action: "remove", Target: render.RoundcubeConfig}), nil
	},
})
