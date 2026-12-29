package ai

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/shellhost"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/vendorkey"
)

// An assistant terminal runs an assistant a vendor makes for the command
// line, as the vendor publishes it, for one person: it is installed from
// the vendor's own package repository, runs in a sandbox of the person's
// own and shows in a terminal of the panel. They sign in to it there with
// their own account at the vendor, as they would on their own computer,
// so it works with a subscription, and what it keeps, that sign-in
// included, stays in its directory on the server, where the panel can't
// read it. The panel hands it nothing but its tools, on a channel that is
// open as long as the terminal is, with the permissions of whoever opened
// it.

// programClaudeCode is Claude Code, Anthropic's.
const programClaudeCode = "claude-code"

// terminalProgram is a program assistant terminals run.
type terminalProgram struct {
	// Title is what its vendor calls it, and Vendor the vendor.
	Title, Vendor string
	// Package is its Debian package, Source the vendor's repository
	// without its key, and Key what that is signed with. The source is
	// named after the software's id in the manifest, which removing the
	// module takes away.
	Package string
	Source  system.AptSource
	Key     vendorkey.Key
}

// terminalPrograms are the programs assistant terminals run, by the names
// their settings give them.
var terminalPrograms = map[string]terminalProgram{
	programClaudeCode: {
		Title: "Claude Code", Vendor: "Anthropic", Package: "claude-code",
		// Its stable channel, which is about a week behind the latest and
		// leaves out versions with serious problems.
		Source: system.AptSource{
			Name: programClaudeCode, URIs: []string{"https://downloads.claude.ai/claude-code/apt/stable"},
			Suites: []string{"stable"}, Components: []string{"main"}, Packages: []string{"claude-code"},
		},
		Key: vendorkey.Key{
			Title: "Anthropic Claude Code", URL: "https://downloads.claude.ai/keys/claude-code.asc",
			Fingerprint: "31DDDE24DDFAB679F42D7BD2BAA929FF1A7ECACE",
		},
	},
}

// signed is the program's repository with the key it is signed with.
func (p terminalProgram) signed(key []byte) system.AptSource {
	s := p.Source
	s.Key = key
	return s
}

// AptSources are the repositories beside Debian's that assistant
// terminals' programs come from, without their keys. packaging/debcheck
// checks that what servers take from them can be installed.
func AptSources() []system.AptSource {
	return []system.AptSource{terminalPrograms[programClaudeCode].Source}
}

func init() {
	shellhost.RegisterProgram(shellhost.Program{
		Name: programClaudeCode, Path: "claude", Dir: terminalFolder, Args: claudeArgs, Left: claudeLeft,
		// It can't tell that the panel's terminal opens links, such as the
		// address it signs in at, which wraps over several lines.
		Env: []string{"FORCE_HYPERLINK=1"},
	})
}

// terminalFolder is the folder programs work in, in the person's
// directory.
const terminalFolder = "workspace"

// claudeArgs are what Claude Code starts with: the panel's tools beside
// the person's own, those that only look allowed ahead so it doesn't ask
// about each, and, when the person goes on where they were, their last
// conversation. Which account it uses is between the person and the
// program: nothing here signs it in, or keeps it from any way of doing so.
func claudeArgs(s shellhost.ProgramSession) []string {
	type server struct {
		Type    string   `json:"type"`
		Command string   `json:"command"`
		Args    []string `json:"args"`
	}
	var tools struct {
		Servers map[string]server `json:"mcpServers"`
	}
	tools.Servers = map[string]server{toolServer: {Type: "stdio", Command: s.Tools[0], Args: s.Tools[1:]}}
	var settings struct {
		Permissions struct {
			Allow []string `json:"allow"`
		} `json:"permissions"`
	}
	for _, name := range toolsThatLook {
		settings.Permissions.Allow = append(settings.Permissions.Allow, "mcp__"+toolServer+"__"+name)
	}
	args := []string{"--mcp-config", argument(tools), "--settings", argument(settings)}
	if s.Continue {
		args = append(args, "--continue")
	}
	return args
}

// toolServer is the name programs know the panel's tools by.
const toolServer = "racksail"

// toolsThatLook are the tools that change nothing, by the starts of their
// names: a test holds every operation named so to only reading.
var toolsThatLook = []string{"get*", "list*", toolSearchDocs, toolDiagnose}

// argument writes a value as one argument of a command line.
func argument(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		// Only strings go in.
		panic(err)
	}
	return string(raw)
}

// claudeLeft reports whether Claude Code has a conversation to go on
// with, which it keeps in a folder of each folder it worked in.
func claudeLeft(home string) bool {
	found, err := filepath.Glob(filepath.Join(home, ".claude", "projects", "*", "*.jsonl"))
	return err == nil && len(found) > 0
}

// TerminalSpec is a person's assistant terminal.
type TerminalSpec struct {
	User        store.ID `json:"user,omitempty" doc:"Whose terminal it is: whoever sets it up, which people do for themselves alone"`
	Program     string   `json:"program,omitempty" enum:"claude-code" doc:"The program it runs: claude-code, which is Claude Code by Anthropic, installed from Anthropic's own repository; claude-code when left out"`
	AcceptTerms bool     `json:"acceptTerms" doc:"Accept the terms the program's vendor has for it, as it isn't open source: for Claude Code, Anthropic's Consumer Terms with a Claude subscription, and its Commercial Terms with an API key or a Team or Enterprise plan"`
}

// TerminalStatus is how a person's assistant terminal was last found.
type TerminalStatus struct {
	store.Status
	Version string `json:"version,omitempty" doc:"The version of the program on the server"`
}

// Terminal is the ai.terminal kind.
var Terminal = store.Define[TerminalSpec, TerminalStatus](store.KindInfo{
	Name: "ai.terminal", Prefix: "aiterm", Scope: store.ScopeServer,
	Title: "Assistant terminal", Plural: "terminals",
	Description: "An assistant a vendor makes for the command line, such as Claude Code, in a terminal of the panel for one person, who signs in to it " +
		"with their own account or subscription there. The unmodified program is installed from its vendor's own package repository and runs in a " +
		"sandbox of the person's own, where it reaches the server through the panel's tools, with their permissions. Deleting it removes what " +
		"the program kept, the sign-in included, and with the last one the program.",
	Indexes: []store.Index{{Name: "user", Path: "user", Unique: true, Conflict: ErrTerminalTaken}},
	Risks:   store.Risks{Create: store.RiskMedium, Update: store.RiskMedium, Delete: store.RiskMedium},
	UI: store.UIHints{
		Icon: "square-terminal", TitleField: "program",
		Columns: []store.Column{{Field: "spec.user"}, {Field: "spec.program"}, {Field: "status.version"}, {Field: "status.phase", Format: "status"}},
		Fields: map[string]store.FieldHint{
			"user":    {CreateOnly: true, Widget: "resource", Kind: "core.user"},
			"program": {CreateOnly: true, Widget: "select"},
		},
	},
	// What the program keeps stays out of backups: it holds the person's
	// sign-in, which a restored server's terminal asks for again.
	Backup: store.Backup{SettingsOnly: true},
}).WithDefaults(func(ctx context.Context, obj *store.Object[TerminalSpec, TerminalStatus]) error {
	if obj.Spec.Program == "" {
		obj.Spec.Program = programClaudeCode
	}
	if actor, ok := auth.ActorFrom(ctx); ok && obj.Spec.User == "" && obj.Revision == 0 {
		obj.Spec.User = actor.Person()
	}
	return nil
}).WithValidator(func(ctx context.Context, obj, old *store.Object[TerminalSpec, TerminalStatus]) error {
	var fields []i18n.FieldError
	program, known := terminalPrograms[obj.Spec.Program]
	switch {
	case !known:
		fields = append(fields, i18n.Field("spec.program", ErrTerminalProgram, "program", obj.Spec.Program))
	case !obj.Spec.AcceptTerms:
		fields = append(fields, i18n.Field("spec.acceptTerms", ErrTerminalTerms, "program", program.Title, "vendor", program.Vendor))
	}
	if _, err := store.ParseID(string(obj.Spec.User)); err != nil {
		fields = append(fields, i18n.Field("spec.user", i18n.ErrRequired))
	}
	if old != nil && old.Spec.User != obj.Spec.User {
		fields = append(fields, i18n.Field("spec.user", i18n.ErrImmutable))
	}
	if old != nil && old.Spec.Program != obj.Spec.Program {
		fields = append(fields, i18n.Field("spec.program", i18n.ErrImmutable))
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	return nil
})

// terminalUser is the system user an assistant terminal's program runs as.
func terminalUser(id store.ID) string {
	sum := sha256.Sum256([]byte(id))
	return system.ProgramUser(hex.EncodeToString(sum[:6]))
}
