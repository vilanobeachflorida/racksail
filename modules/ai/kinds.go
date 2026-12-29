package ai

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Provider types. An OpenAI-compatible provider is any API that speaks
// OpenAI's chat completions: OpenAI itself, OpenRouter, Mistral, Groq,
// Ollama, LM Studio and vLLM among them. An add-on's provider is one an
// add-on provides at provide.ai, which the assistant asks through it.
const (
	TypeOpenAI    = "openai"
	TypeAnthropic = "anthropic"
	TypeGemini    = "gemini"
	TypeAddon     = "addon"
)

// The addresses providers answer on when a provider leaves its own out.
var defaultBaseURLs = map[string]string{
	TypeOpenAI:    "https://api.openai.com/v1",
	TypeAnthropic: "https://api.anthropic.com",
	TypeGemini:    "https://generativelanguage.googleapis.com",
}

// ProviderSpec is a model provider the assistant may use.
type ProviderSpec struct {
	Name        string            `json:"name" doc:"A short name models are chosen by, such as openai in openai/gpt-4o-mini" pattern:"^[a-z0-9][a-z0-9-]{0,39}$"`
	Type        string            `json:"type" enum:"openai,anthropic,gemini,addon" doc:"The API it speaks: OpenAI-compatible (OpenAI, OpenRouter, Mistral, Groq, Ollama, LM Studio, vLLM), Anthropic, Google Gemini, or an add-on's, which listAiProviderTypes lists"`
	BaseURL     string            `json:"baseUrl,omitempty" maxLength:"500" doc:"Where the API answers, such as https://openrouter.ai/api/v1 or http://127.0.0.1:11434/v1 for Ollama; the provider's own address when left out. An add-on's provider takes none"`
	APIKey      string            `json:"apiKey,omitempty" doc:"A reference to the API key, set through the change's secrets; local servers such as Ollama need none. An add-on's provider gets it as its apiKey setting"`
	Addon       string            `json:"addon,omitempty" pattern:"^[a-z0-9][a-z0-9-]{0,62}$" doc:"For an add-on's provider, the add-on's name for it, as listAiProviderTypes gives it"`
	Settings    map[string]string `json:"settings,omitempty" maxProperties:"20" doc:"For an add-on's provider, what the add-on is sent with each question besides the API key, such as a region"`
	Models      []string          `json:"models" minItems:"1" maxItems:"50" doc:"The models it offers, by the names the provider gives them, such as gpt-4o-mini"`
	Description string            `json:"description,omitempty" maxLength:"500" doc:"What it is for"`
	Disabled    bool              `json:"disabled,omitempty" doc:"Whether the assistant leaves it alone for now"`
}

// ProviderStatus is how a provider was last found.
type ProviderStatus struct {
	store.Status
	Endpoint string `json:"endpoint,omitempty" doc:"The address requests go to"`
}

// ModelSpec is a local model's file, downloaded from where the catalog
// says and checked against its checksum.
type ModelSpec struct {
	Name          string `json:"name" doc:"The model's name in the catalog, such as qwen3-4b" pattern:"^[a-z0-9][a-z0-9.-]{0,63}$"`
	Title         string `json:"title,omitempty" maxLength:"100" doc:"What people call it, such as Qwen3 4B"`
	URL           string `json:"url" maxLength:"1000" doc:"Where its GGUF file downloads from, over HTTPS"`
	SHA256        string `json:"sha256" pattern:"^[0-9a-f]{64}$" doc:"The SHA-256 of the file, which the download is checked against"`
	SizeBytes     int64  `json:"sizeBytes" minimum:"1" doc:"The file's size, in bytes"`
	License       string `json:"license,omitempty" maxLength:"100" doc:"The license the model is published under, as an SPDX identifier where it has one"`
	Parameters    string `json:"parameters,omitempty" maxLength:"20" doc:"How many parameters it has, such as 4B"`
	Quantization  string `json:"quantization,omitempty" maxLength:"20" doc:"How its weights are stored, such as Q4_K_M"`
	ContextLength int    `json:"contextLength,omitempty" minimum:"0" maximum:"1048576" doc:"The longest context it was trained for, in tokens"`
	Size          string `json:"size" enum:"small,medium,large" doc:"Its size class, which the memory a server needs goes by"`
}

// ModelStatus is how far a model's download got and how fast it answers.
type ModelStatus struct {
	store.Status
	Path            string    `json:"path,omitempty" doc:"Where the file is on the server"`
	DownloadedBytes int64     `json:"downloadedBytes,omitempty" doc:"How much of the file is on the server"`
	Verified        bool      `json:"verified,omitempty" doc:"Whether the file matched its checksum"`
	TokensPerSecond float64   `json:"tokensPerSecond,omitempty" doc:"How many tokens a second it wrote in the last speed test"`
	PromptPerSecond float64   `json:"promptPerSecond,omitempty" doc:"How many tokens a second it read in the last speed test"`
	TestedAt        time.Time `json:"testedAt,omitzero" doc:"When it was last speed tested"`
}

// LocalSpec is the local model service: llama.cpp answering with one of
// the downloaded models, woken by its socket, capped and at the lowest
// priority.
type LocalSpec struct {
	Model         store.ID `json:"model,omitempty" doc:"The downloaded model it answers with; the service is stopped and removed without one"`
	MemoryMaxMB   int      `json:"memoryMaxMB,omitempty" minimum:"0" maximum:"1048576" doc:"The most memory it may take, in MB; when left out, the model's size, 512 MB and 160 KB for each token of context"`
	CPUPercent    int      `json:"cpuPercent,omitempty" minimum:"0" maximum:"409600" doc:"The CPU it may take, as a share of one core: 200 is two cores; half the server's cores when left out"`
	Threads       int      `json:"threads,omitempty" minimum:"0" maximum:"256" doc:"How many threads it computes with; as many as its CPU share allows when left out"`
	ContextLength int      `json:"contextLength,omitempty" minimum:"0" maximum:"262144" doc:"How many tokens of context it keeps; 8192 or the model's own when shorter, when left out"`
	IdleMinutes   int      `json:"idleMinutes,omitempty" minimum:"0" maximum:"1440" doc:"How long it stays up after its last answer before it stops, in minutes; 10 when left out"`
}

// LocalStatus is what the local model service runs.
type LocalStatus struct {
	store.Status
	Version string `json:"version,omitempty" doc:"The llama.cpp release installed"`
	Model   string `json:"model,omitempty" doc:"The name of the model it answers with"`
	Socket  string `json:"socket,omitempty" doc:"The socket the panel reaches it on"`
}

// AccessSpec is what an account's people may do with the assistant: the
// providers they may use, whether only local models, and a monthly budget.
type AccessSpec struct {
	Account       store.ID `json:"account" doc:"The account it is for"`
	Providers     []string `json:"providers,omitempty" maxItems:"50" doc:"The names of the providers its people may use; every provider when empty"`
	LocalOnly     bool     `json:"localOnly,omitempty" doc:"Whether its people may only use local models"`
	MonthlyTokens int64    `json:"monthlyTokens,omitempty" minimum:"0" doc:"How many tokens its people may use each month; only the plan's budget, if any, when 0"`
	Disabled      bool     `json:"disabled,omitempty" doc:"Whether its people can't use the assistant at all"`
}

// AccessStatus is what the account used this month.
type AccessStatus struct {
	store.Status
	UsedTokens int64 `json:"usedTokens,omitempty" doc:"The tokens its people used this month, when last counted"`
}

// SpeedResult is what a speed test measured.
type SpeedResult struct {
	TokensPerSecond float64 `json:"tokensPerSecond" doc:"How many tokens a second the model wrote"`
	PromptPerSecond float64 `json:"promptPerSecond" doc:"How many tokens a second it read"`
	Threads         int     `json:"threads" doc:"How many threads it ran with"`
}

var (
	providerNamePattern = lazyregexp.New(`^[a-z0-9][a-z0-9-]{0,39}$`)
	modelIDPattern      = lazyregexp.New(`^[A-Za-z0-9._:/@+-]{1,128}$`)
)

// Provider is the ai.provider kind.
var Provider = store.Define[ProviderSpec, ProviderStatus](store.KindInfo{
	Name: "ai.provider", Prefix: "aiprov", Scope: store.ScopeServer,
	Title: "Model provider", Plural: "providers",
	Description: "An API the assistant sends questions to: any OpenAI-compatible API (OpenAI, OpenRouter, Mistral, Groq, Ollama, LM Studio, vLLM), " +
		"Anthropic, Google Gemini, or a provider an add-on adds, with the models it offers. Its API key is kept encrypted and never reaches the browser. " +
		"Which providers each account may use is set by the account's assistant access.",
	Indexes: []store.Index{
		{Name: "name", Path: "name", Unique: true, Conflict: ErrProviderTaken},
		{Name: "type", Path: "type"},
	},
	Risks: store.Risks{Create: store.RiskMedium, Update: store.RiskMedium, Delete: store.RiskMedium},
	UI: store.UIHints{
		Icon: "plug", TitleField: "name", SubtitleField: "description",
		Columns: []store.Column{{Field: "spec.name"}, {Field: "spec.type", Format: "badge"}, {Field: "spec.models"}, {Field: "status.phase", Format: "status"}},
		Fields: map[string]store.FieldHint{
			"name":    {CreateOnly: true, Placeholder: "openai"},
			"type":    {Widget: "select"},
			"baseUrl": {Placeholder: "https://api.openai.com/v1"},
			"apiKey":  {Sensitive: true},
			// Each model is typed into a field of its own, which shows the example.
			"models[]": {Placeholder: "gpt-4o-mini"},
		},
	},
	Backup: store.Backup{SettingsOnly: true},
}).WithValidator(func(ctx context.Context, obj, old *store.Object[ProviderSpec, ProviderStatus]) error {
	return validateProvider(obj.Spec)
})

// Model is the ai.model kind.
var Model = store.Define[ModelSpec, ModelStatus](store.KindInfo{
	Name: "ai.model", Prefix: "aimodel", Scope: store.ScopeServer,
	Title: "Local model", Plural: "models",
	Description: "A model file the local model service can answer with, downloaded in the background from where the catalog says, picking up where " +
		"it stopped, and checked against its checksum before it can be used. Deleting it removes the file.",
	Indexes: []store.Index{{Name: "name", Path: "name", Unique: true, Conflict: ErrModelTaken}},
	Risks:   store.Risks{Create: store.RiskLow, Update: store.RiskLow, Delete: store.RiskMedium},
	Actions: []store.Action{{
		Name: "speed_test", Title: "Test speed", ChangeTitle: "Test a local model's speed", Summary: "Measure how fast the model answers on this server",
		Description: "Has llama.cpp's benchmark read a prompt and write an answer with the model on this server, as the local service's user and with its threads, " +
			"and keeps how many tokens a second it read and wrote.",
		Risk: store.RiskLow, Output: SpeedResult{}, Long: true, Past: "speed_tested",
	}},
	UI: store.UIHints{
		Icon: "cpu", TitleField: "title", SubtitleField: "name",
		Columns: []store.Column{{Field: "spec.title"}, {Field: "spec.size", Format: "badge"}, {Field: "spec.sizeBytes", Format: "bytes"}, {Field: "status.tokensPerSecond"}, {Field: "status.phase", Format: "status"}},
		Fields: map[string]store.FieldHint{
			"name":      {CreateOnly: true},
			"url":       {CreateOnly: true},
			"sha256":    {CreateOnly: true},
			"sizeBytes": {CreateOnly: true, Widget: "size"},
			"size":      {Widget: "select"},
		},
	},
	// The model file is downloaded again from where the catalog says.
	Backup: store.Backup{SettingsOnly: true},
}).WithValidator(func(ctx context.Context, obj, old *store.Object[ModelSpec, ModelStatus]) error {
	return validateModel(obj.Spec)
})

// Local is the ai.local kind.
var Local = store.Define[LocalSpec, LocalStatus](store.KindInfo{
	Name: "ai.local", Prefix: "ailocal", Scope: store.ScopeServer, Singleton: true,
	Title: "Local model service", Plural: "local-services",
	Description: "llama.cpp answering with one of the downloaded models, installed from its official release the first time. It starts when the " +
		"assistant asks something and stops when idle, within a memory and CPU cap and at the lowest CPU and disk priority, so sites and mail " +
		"always come first. Switching models restarts it with the new one.",
	Risks: store.Risks{Create: store.RiskMedium, Update: store.RiskMedium, Delete: store.RiskMedium},
	UI: store.UIHints{
		Icon: "server-cog", TitleField: "model",
		Fields: map[string]store.FieldHint{
			"model": {Widget: "resource", Kind: "ai.model"},
		},
	},
	// The service is installed again from its release.
	Backup: store.Backup{SettingsOnly: true},
}).WithValidator(func(ctx context.Context, obj, old *store.Object[LocalSpec, LocalStatus]) error {
	return validateLocal(obj.Spec)
})

// minContext is the shortest context the local model service may keep.
// The assistant's instructions and its own tools come with every question,
// and a quarter of the context is kept for the answer.
const minContext = 2048

func validateLocal(s LocalSpec) error {
	if s.ContextLength > 0 && s.ContextLength < minContext {
		return ErrContextShort.New("tokens", s.ContextLength)
	}
	return nil
}

// Access is the ai.access kind.
var Access = store.Define[AccessSpec, AccessStatus](store.KindInfo{
	Name: "ai.access", Prefix: "aiacc", Scope: store.ScopeServer,
	Title: "Assistant access", Plural: "access-rules",
	Description: "What one account's people may do with the assistant: which providers they may use, whether only local models, and how many " +
		"tokens a month, beside what the account's hosting plan allows. Accounts without one may use every provider the server has.",
	Indexes: []store.Index{{Name: "account", Path: "account", Unique: true, Conflict: ErrAccessTaken}},
	Risks:   store.Risks{Create: store.RiskMedium, Update: store.RiskMedium, Delete: store.RiskMedium},
	UI: store.UIHints{
		Icon: "shield-check", TitleField: "account",
		Columns: []store.Column{{Field: "spec.account"}, {Field: "spec.providers"}, {Field: "spec.monthlyTokens"}, {Field: "status.usedTokens"}},
		Fields: map[string]store.FieldHint{
			"account": {CreateOnly: true, Widget: "resource", Kind: "core.account"},
		},
	},
	Backup: store.Backup{SettingsOnly: true},
}).WithValidator(func(ctx context.Context, obj, old *store.Object[AccessSpec, AccessStatus]) error {
	for _, p := range obj.Spec.Providers {
		if !providerNamePattern.MatchString(p) {
			return ErrBadProviderName.New("value", p)
		}
	}
	if obj.Spec.Account == "" {
		return ErrNoAccount.New()
	}
	return nil
})

var kinds = []store.Kind{Provider, Model, Local, Access, Terminal}

func validateProvider(s ProviderSpec) error {
	if s.Type == TypeAddon {
		if err := validateAddonProvider(s); err != nil {
			return err
		}
	} else if _, ok := defaultBaseURLs[s.Type]; !ok {
		return ErrProviderType.New("type", s.Type)
	} else if s.Addon != "" || len(s.Settings) > 0 {
		return ErrAddonOnly.New()
	}
	if s.BaseURL != "" {
		u, err := url.Parse(s.BaseURL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return ErrBaseURL.New("url", s.BaseURL)
		}
	}
	seen := map[string]bool{}
	for _, m := range s.Models {
		if !modelIDPattern.MatchString(m) {
			return ErrModelID.New("model", m)
		}
		if seen[m] {
			return ErrModelID.New("model", m)
		}
		seen[m] = true
	}
	return nil
}

// settingNamePattern is what an add-on provider's settings may be called.
var settingNamePattern = lazyregexp.New(`^[A-Za-z][A-Za-z0-9_.-]{0,63}$`)

// maxSetting bounds an add-on provider's setting.
const maxSetting = 1000

// validateAddonProvider checks the provider of an add-on: it names the
// add-on's provider, has no address of its own, as the add-on reaches its
// API, and settings with names the add-on can read.
func validateAddonProvider(s ProviderSpec) error {
	var fields []i18n.FieldError
	if s.Addon == "" {
		fields = append(fields, i18n.Field("spec.addon", ErrAddonMissing))
	}
	if s.BaseURL != "" {
		fields = append(fields, i18n.Field("spec.baseUrl", ErrAddonBaseURL))
	}
	names := slices.Sorted(maps.Keys(s.Settings))
	for _, k := range names {
		v := s.Settings[k]
		if !settingNamePattern.MatchString(k) || k == addonKeySetting || len(v) > maxSetting || strings.IndexFunc(v, unicode.IsControl) >= 0 {
			fields = append(fields, i18n.Field("spec.settings."+k, ErrAddonSetting, "name", k))
		}
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	return nil
}

func validateModel(s ModelSpec) error {
	var fields []i18n.FieldError
	u, err := url.Parse(s.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		fields = append(fields, i18n.Field("spec.url", ErrModelURL, "url", s.URL))
	}
	if s.SizeBytes <= 0 {
		fields = append(fields, i18n.Field("spec.sizeBytes", ErrModelSize))
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	return nil
}

// endpoint is the address a provider's requests go to: none for an
// add-on's, which reaches its API itself.
func (s ProviderSpec) endpoint() string {
	if s.Type == TypeAddon {
		return ""
	}
	if s.BaseURL != "" {
		return s.BaseURL
	}
	return defaultBaseURLs[s.Type]
}

// modelDir holds the downloaded models.
const modelDir = "/var/lib/racksail/ai/models"

// modelPath is where a model's file goes.
func modelPath(name string) string { return fmt.Sprintf("%s/%s.gguf", modelDir, name) }
