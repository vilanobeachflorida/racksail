package monitoring

import (
	"net/netip"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// Visitors' devices, browsers and systems come from their user agents, and
// bots' names from theirs. Nothing else of a user agent is kept.

// Devices.
const (
	DeviceDesktop = "desktop"
	DeviceMobile  = "mobile"
	DeviceTablet  = "tablet"
	DeviceOther   = "other"
)

// agentInfo is what a user agent says about a visitor.
type agentInfo struct {
	Device  string
	Browser string
	OS      string
}

// parseAgent reads a browser's user agent. The order of the checks
// matters: Edge and Opera say Chrome too, and Chrome says Safari.
func parseAgent(ua string) agentInfo {
	l := strings.ToLower(ua)
	info := agentInfo{Device: DeviceDesktop, Browser: "Other", OS: "Other"}
	switch {
	case strings.Contains(l, "ipad") || (strings.Contains(l, "android") && !strings.Contains(l, "mobile")) || strings.Contains(l, "tablet"):
		info.Device = DeviceTablet
	case strings.Contains(l, "mobile") || strings.Contains(l, "iphone") || strings.Contains(l, "ipod") || strings.Contains(l, "windows phone"):
		info.Device = DeviceMobile
	case !strings.Contains(l, "mozilla/") && !strings.Contains(l, "opera"):
		info.Device = DeviceOther
	}
	switch {
	case strings.Contains(l, "windows"):
		info.OS = "Windows"
	case strings.Contains(l, "iphone") || strings.Contains(l, "ipad") || strings.Contains(l, "ipod"):
		info.OS = "iOS"
	case strings.Contains(l, "android"):
		info.OS = "Android"
	case strings.Contains(l, "cros"):
		info.OS = "ChromeOS"
	case strings.Contains(l, "mac os x") || strings.Contains(l, "macintosh"):
		info.OS = "macOS"
	case strings.Contains(l, "linux"):
		info.OS = "Linux"
	}
	switch {
	case strings.Contains(l, "edg/") || strings.Contains(l, "edga/") || strings.Contains(l, "edgios/"):
		info.Browser = "Edge"
	case strings.Contains(l, "opr/") || strings.Contains(l, "opera"):
		info.Browser = "Opera"
	case strings.Contains(l, "samsungbrowser/"):
		info.Browser = "Samsung Internet"
	case strings.Contains(l, "firefox/") || strings.Contains(l, "fxios/"):
		info.Browser = "Firefox"
	case strings.Contains(l, "chrome/") || strings.Contains(l, "crios/") || strings.Contains(l, "chromium/"):
		info.Browser = "Chrome"
	case strings.Contains(l, "safari/") && strings.Contains(l, "version/"):
		info.Browser = "Safari"
	}
	return info
}

// knownBots are bots by the token their user agents carry, in lowercase,
// with the name the bots view shows. AI crawlers whose tokens contain a
// search engine's come first.
var knownBots = []struct{ token, name string }{
	{"gptbot", "GPTBot"}, {"oai-searchbot", "OAI-SearchBot"},
	{"ccbot", "CCBot"}, {"perplexitybot", "PerplexityBot"}, {"perplexity-user", "Perplexity-User"},
	{"bytespider", "Bytespider"}, {"amazonbot", "Amazonbot"}, {"applebot-extended", "Applebot-Extended"},
	{"meta-externalagent", "meta-externalagent"}, {"meta-externalfetcher", "meta-externalfetcher"}, {"facebookbot", "FacebookBot"},
	{"google-extended", "Google-Extended"}, {"google-cloudvertexbot", "Google-CloudVertexBot"}, {"cohere-ai", "cohere-ai"},
	{"diffbot", "Diffbot"}, {"youbot", "YouBot"}, {"mistralai-user", "MistralAI-User"}, {"duckassistbot", "DuckAssistBot"},
	{"imagesiftbot", "ImagesiftBot"}, {"timpibot", "Timpibot"}, {"ai2bot", "AI2Bot"}, {"omgili", "Omgilibot"},
	{"googlebot", "Googlebot"}, {"google-inspectiontool", "Google-InspectionTool"}, {"storebot-google", "Storebot-Google"},
	{"googleother", "GoogleOther"}, {"bingbot", "Bingbot"}, {"bingpreview", "BingPreview"}, {"msnbot", "msnbot"},
	{"duckduckbot", "DuckDuckBot"}, {"yandexbot", "YandexBot"}, {"baiduspider", "Baiduspider"}, {"applebot", "Applebot"},
	{"seznambot", "SeznamBot"}, {"qwantbot", "Qwantbot"}, {"petalbot", "PetalBot"}, {"mojeekbot", "MojeekBot"},
	{"ahrefsbot", "AhrefsBot"}, {"semrushbot", "SemrushBot"}, {"mj12bot", "MJ12bot"}, {"dotbot", "DotBot"},
	{"dataforseobot", "DataForSeoBot"}, {"facebookexternalhit", "facebookexternalhit"}, {"twitterbot", "Twitterbot"},
	{"linkedinbot", "LinkedInBot"}, {"slackbot", "Slackbot"}, {"discordbot", "Discordbot"}, {"telegrambot", "TelegramBot"},
	{"whatsapp", "WhatsApp"}, {"uptimerobot", "UptimeRobot"}, {"pingdom", "Pingdom"}, {"racksail-monitor", "Racksail-Monitor"},
	{"curl/", "curl"}, {"wget/", "Wget"}, {"python-requests", "python-requests"}, {"python-urllib", "Python-urllib"},
	{"go-http-client", "Go-http-client"}, {"okhttp", "OkHttp"}, {"headlesschrome", "HeadlessChrome"}, {"axios/", "axios"},
	{"node-fetch", "node-fetch"}, {"libwww-perl", "libwww-perl"}, {"java/", "Java"},
}

// botToken finds a product token of a user agent that names itself a bot.
var botToken = lazyregexp.New(`(?i)([a-z0-9][a-z0-9._-]*(?:bot|crawler|spider|scraper))\b`)

// Bot names that aren't a product's, which screens put in their own words.
const (
	// BotOther is a client whose user agent names no bot the view knows.
	BotOther = "Other"
	// BotNoAgent is a client that sent no user agent, as access logs write
	// a field that is missing.
	BotNoAgent = "-"
)

// botName is the name the bots view shows for a client's user agent.
func botName(ua string) string {
	l := strings.ToLower(ua)
	if strings.TrimSpace(l) == "" {
		return BotNoAgent
	}
	for _, b := range knownBots {
		if strings.Contains(l, b.token) {
			return b.name
		}
	}
	if m := botToken.FindStringSubmatch(ua); m != nil && len(m[1]) <= 40 {
		return m[1]
	}
	return BotOther
}

// staticExtensions are files that aren't pages, which don't count as page
// views.
var staticExtensions = map[string]bool{
	"css": true, "js": true, "mjs": true, "map": true, "json": true, "xml": true, "txt": true, "ico": true,
	"png": true, "jpg": true, "jpeg": true, "gif": true, "webp": true, "avif": true, "svg": true, "bmp": true,
	"woff": true, "woff2": true, "ttf": true, "otf": true, "eot": true, "mp4": true, "webm": true, "mp3": true,
	"ogg": true, "wav": true, "pdf": true, "zip": true, "gz": true, "tar": true, "wasm": true, "rss": true, "atom": true,
}

// pageView reports whether a request is someone looking at a page: a GET
// of something that isn't a file such as a style sheet or an image, that
// was answered with the page.
func pageView(method, path string, status int) bool {
	if method != "GET" || status < 200 || status >= 400 || (status >= 300 && status != 304) {
		return false
	}
	if strings.HasPrefix(path, "/.well-known/") || strings.HasPrefix(path, "/wp-json/") || strings.HasPrefix(path, "/api/") {
		return false
	}
	last := path[strings.LastIndex(path, "/")+1:]
	if dot := strings.LastIndex(last, "."); dot >= 0 {
		return !staticExtensions[strings.ToLower(last[dot+1:])]
	}
	return true
}

// referrerName matches the names a referrer is kept by: a host name as
// browsers send it, in ASCII, or an app's package name.
var referrerName = lazyregexp.New(`^[a-z0-9_](?:[a-z0-9_-]*[a-z0-9_])?(?:\.[a-z0-9_](?:[a-z0-9_-]*[a-z0-9_])?)*$`)

// referrerHost is the host a page was linked from, when it is another
// site's: lowercase, without www, or the package of the app it was opened
// from. Anything else a client sends as its referrer is left out, so what
// the analytics keep and show is a name.
func referrerHost(referer string, own func(host string) bool) string {
	if referer == "" {
		return ""
	}
	rest, ok := strings.CutPrefix(referer, "https://")
	if !ok {
		rest, ok = strings.CutPrefix(referer, "http://")
	}
	if !ok {
		if app, ok := strings.CutPrefix(referer, "android-app://"); ok {
			app = strings.ToLower(strings.TrimSuffix(app, "/"))
			if len(app) <= 253 && referrerName.MatchString(app) {
				return app
			}
		}
		return ""
	}
	host := rest
	if i := strings.IndexAny(host, "/?#"); i >= 0 {
		host = host[:i]
	}
	if i := strings.LastIndex(host, "@"); i >= 0 {
		host = host[i+1:]
	}
	if i := strings.LastIndex(host, ":"); i >= 0 && !strings.Contains(host[i:], "]") {
		host = host[:i]
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "" || len(host) > 253 || own(host) {
		return ""
	}
	if a, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		return a.String()
	}
	if !referrerName.MatchString(host) {
		return ""
	}
	return strings.TrimPrefix(host, "www.")
}
