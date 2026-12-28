package web

import (
	"encoding/json"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// Framework presets: the settings a site of each framework starts from,
// and how its files give the framework away. A site's own settings always
// win over its preset's.

// Preset is a framework's settings.
type Preset struct {
	ID    string `json:"id" doc:"The preset's ID" example:"laravel"`
	Title string `json:"title" doc:"The framework's name" example:"Laravel"`
	Stack Stack  `json:"stack" doc:"The stack the framework runs on"`
	// Runtime is what builds and runs the site; for static sites, what
	// builds them.
	Runtime string `json:"runtime,omitempty" doc:"The runtime that builds and runs it"`
	Root    string `json:"root,omitempty" doc:"The directory served"`
	// Build lists the commands of a build, worked out from the release's
	// files when the site names none.
	Build  []string `json:"build,omitempty" doc:"The commands a release is built with"`
	Before []string `json:"before,omitempty" doc:"The commands run before a release goes live"`
	After  []string `json:"after,omitempty" doc:"The commands run once a release is live"`
	Shared []string `json:"shared,omitempty" doc:"The paths kept from one release to the next"`
	// Web is the web process's command; {socket} and {port} are where it
	// listens, and {wsgi}, {asgi} and {main} what the release's files
	// say its entry point is.
	Web       string            `json:"web,omitempty" doc:"The command of the web process"`
	Workers   []Process         `json:"workers,omitempty" doc:"Background processes"`
	Schedules []Schedule        `json:"schedules,omitempty" doc:"Scheduled jobs"`
	Env       map[string]string `json:"env,omitempty" doc:"Environment variables"`
	PHP       PHPSettings       `json:"php,omitzero" doc:"PHP's settings"`
	// CacheCookies mark signed-in visitors, whom the page cache leaves
	// alone, and CacheExclude are paths it never keeps.
	CacheCookies []string `json:"cacheCookies,omitempty" doc:"Cookies that mark signed-in visitors"`
	CacheExclude []string `json:"cacheExclude,omitempty" doc:"Paths the page cache never keeps"`
	// Deny are paths below the root no one may open, whatever the site's
	// own rules say, such as where the framework keeps files it hands only
	// to those allowed through its own pages.
	Deny []string `json:"deny,omitempty" doc:"Paths no one may open, whatever the site's own rules say, such as where the framework keeps files it hands only to those allowed through its own pages"`
	// Fronts are PHP scripts that take, in index.php's place, the paths
	// below their own that don't exist, such as Magento's get.php.
	Fronts []FrontScript `json:"fronts,omitempty" doc:"PHP scripts that take, in index.php's place, the paths below their own that don't exist"`
	// Static are directories of the release the edge serves itself.
	Static []StaticDir `json:"static,omitempty" doc:"Directories the edge serves itself"`
	// Copies are copied after the build when their source exists.
	Copies []CopyRule `json:"copies,omitempty" doc:"Files copied into place after the build"`
	// Tools are the tools the framework's commands need.
	Tools []string `json:"tools,omitempty" doc:"The tools its commands need"`

	detect func(f fileFacts) bool
	build  func(f fileFacts) []string
}

// FrontScript is a PHP script of the directory served that takes the
// paths below one that don't exist, in place of index.php.
type FrontScript struct {
	Path   string `json:"path" doc:"The path below which it takes what doesn't exist, ending with a slash" example:"/media/"`
	Script string `json:"script" doc:"The script, in the directory served" example:"get.php"`
}

// StaticDir is a directory of a release the edge serves at a path.
type StaticDir struct {
	Path string `json:"path" doc:"The path it is served at" example:"/_next/static"`
	Dir  string `json:"dir" doc:"The directory within the release" example:".next/static"`
}

// CopyRule copies a directory of a release after its build.
type CopyRule struct {
	From string `json:"from" doc:"What is copied"`
	To   string `json:"to" doc:"Where it goes"`
}

// fileFacts are what a release's files say about it: which marker files
// exist, and the manifests' contents.
type fileFacts struct {
	Exists   map[string]bool   `json:"exists"`
	Contents map[string]string `json:"contents"`
	// Any is whether there are files at all.
	Any bool `json:"any"`
}

func (f fileFacts) has(names ...string) bool {
	return slices.ContainsFunc(names, func(n string) bool { return f.Exists[n] })
}

func (f fileFacts) mentions(file string, words ...string) bool {
	c := strings.ToLower(f.Contents[file])
	return slices.ContainsFunc(words, func(w string) bool { return strings.Contains(c, strings.ToLower(w)) })
}

// dependsOn reports whether package.json lists a package.
func (f fileFacts) dependsOn(pkg string) bool {
	var p struct {
		Dependencies    map[string]string `json:"dependencies"`
		DevDependencies map[string]string `json:"devDependencies"`
	}
	if json.Unmarshal([]byte(f.Contents["package.json"]), &p) != nil {
		return false
	}
	_, a := p.Dependencies[pkg]
	_, b := p.DevDependencies[pkg]
	return a || b
}

// requires reports whether composer.json requires a package.
func (f fileFacts) requires(pkg string) bool {
	var c struct {
		Require map[string]string `json:"require"`
	}
	if json.Unmarshal([]byte(f.Contents["composer.json"]), &c) != nil {
		return false
	}
	_, ok := c.Require[pkg]
	return ok
}

func (f fileFacts) python(words ...string) bool {
	return f.mentions("requirements.txt", words...) || f.mentions("pyproject.toml", words...)
}

// markerFiles are the files detection looks for in a release.
var markerFiles = []string{
	"wp-config.php", "wp-config-sample.php", "wp-includes/version.php", "artisan", "composer.json", "symfony.lock",
	"core/lib/Drupal.php", "web/core/lib/Drupal.php", "administrator/manifests/files/joomla.xml", "bin/magento",
	"package.json", "package-lock.json", "manage.py", "requirements.txt", "pyproject.toml", "uv.lock", "Gemfile",
	"config/application.rb", "_config.yml", "hugo.toml", "hugo.yaml", "hugo.json", "config.toml", "archetypes",
	"content", ".eleventy.js", "eleventy.config.js", "eleventy.config.mjs", "eleventy.config.cjs", "index.php",
	"index.html", "go.mod", "deno.json", "deno.jsonc", "bun.lockb", "bun.lock", ".htaccess", "app.py", "wsgi.py",
	"main.py", "asgi.py", "server.js", "app.js", "index.js",
}

// manifestFiles are the marker files whose contents detection reads.
var manifestFiles = []string{"composer.json", "package.json", "requirements.txt", "pyproject.toml", "Gemfile", "deno.json", "manage.py"}

const composerInstall = "composer install --no-dev --optimize-autoloader --no-interaction --no-progress"

// pythonBuild installs a Python site's dependencies into .venv with uv.
func pythonBuild(f fileFacts) []string {
	switch {
	case f.has("uv.lock"):
		return []string{"uv sync --frozen --no-dev"}
	case f.has("pyproject.toml"):
		return []string{"uv sync --no-dev"}
	case f.has("requirements.txt"):
		return []string{"uv venv --allow-existing .venv", "uv pip install --python .venv -r requirements.txt"}
	}
	return []string{"uv venv --allow-existing .venv"}
}

// nodeInstall installs a Node site's dependencies.
func nodeInstall(f fileFacts, production bool) string {
	if !f.has("package-lock.json") {
		if production {
			return "npm install --omit=dev"
		}
		return "npm install"
	}
	if production {
		return "npm ci --omit=dev"
	}
	return "npm ci"
}

func nodeBuild(f fileFacts) []string { return []string{nodeInstall(f, false), "npm run build"} }

// magentoPrivate are the paths below pub/ that Magento's own nginx sample
// keeps everyone out of: cron's web entry point, which the site's schedule
// stands in for; customers' uploads, downloadable products, imports and
// custom options' files, which Magento hands only to those allowed through
// its own pages; and the XML of theme customizations. A * in a path takes
// in one folder, so the XML is matched to four folders down, deeper than
// Magento keeps it.
var magentoPrivate = []string{
	"/cron.php", "/media/customer", "/media/downloadable", "/media/import", "/media/custom_options",
	"/media/theme_customization/*.xml", "/media/theme_customization/*/*.xml",
	"/media/theme_customization/*/*/*.xml", "/media/theme_customization/*/*/*/*.xml",
}

var wordpressCookies = []string{"wordpress_logged_in_", "wp-postpass_", "comment_author_", "woocommerce_items_in_cart", "woocommerce_cart_hash", "wp_woocommerce_session_"}

// Presets lists every framework preset, in the order detection tries them.
var Presets = []Preset{
	{
		ID: "wordpress", Title: "WordPress", Stack: StackPHP, Runtime: RuntimePHP,
		Shared:       []string{"wp-content/uploads"},
		PHP:          PHPSettings{MemoryLimitMB: 256, UploadMaxMB: 128, MaxExecutionS: 120, MaxInputVars: 5000},
		Schedules:    []Schedule{{Name: "wp-cron", When: "*/5 * * * *", Command: "wp cron event run --due-now --quiet"}},
		CacheCookies: wordpressCookies,
		CacheExclude: []string{"/wp-admin", "/wp-login.php", "/xmlrpc.php", "/wp-json", "/cart", "/checkout", "/my-account"},
		Tools:        []string{RuntimeWPCLI},
		detect: func(f fileFacts) bool {
			return f.has("wp-config.php", "wp-config-sample.php", "wp-includes/version.php")
		},
	},
	{
		ID: "laravel", Title: "Laravel", Stack: StackPHP, Runtime: RuntimePHP, Root: "public",
		Before: []string{"php artisan migrate --force"}, After: []string{"php artisan optimize"},
		Shared:    []string{"storage"},
		Workers:   []Process{{Name: "queue", Type: ProcessWorker, Command: "php artisan queue:work --sleep=3 --tries=3 --max-time=3600"}},
		Schedules: []Schedule{{Name: "scheduler", When: "* * * * *", Command: "php artisan schedule:run"}},
		Env:       map[string]string{"APP_ENV": "production", "LOG_CHANNEL": "stderr"},
		Tools:     []string{RuntimeComposer},
		detect:    func(f fileFacts) bool { return f.has("artisan") && f.requires("laravel/framework") },
		build:     func(fileFacts) []string { return []string{composerInstall} },
	},
	{
		ID: "symfony", Title: "Symfony", Stack: StackPHP, Runtime: RuntimePHP, Root: "public",
		After:  []string{"php bin/console cache:clear"},
		Shared: []string{"var/log", "var/sessions"},
		Env:    map[string]string{"APP_ENV": "prod"},
		Tools:  []string{RuntimeComposer},
		detect: func(f fileFacts) bool { return f.requires("symfony/framework-bundle") || f.has("symfony.lock") },
		build:  func(fileFacts) []string { return []string{composerInstall} },
	},
	{
		ID: "drupal", Title: "Drupal", Stack: StackPHP, Runtime: RuntimePHP, Root: "web",
		Shared:    []string{"web/sites/default/files"},
		PHP:       PHPSettings{MemoryLimitMB: 256},
		Schedules: []Schedule{{Name: "cron", When: "@hourly", Command: "vendor/bin/drush cron"}},
		Tools:     []string{RuntimeComposer},
		detect: func(f fileFacts) bool {
			return f.has("core/lib/Drupal.php", "web/core/lib/Drupal.php") || f.requires("drupal/core") || f.requires("drupal/core-recommended")
		},
		build: func(f fileFacts) []string {
			if f.has("composer.json") {
				return []string{composerInstall}
			}
			return nil
		},
	},
	{
		ID: "joomla", Title: "Joomla", Stack: StackPHP, Runtime: RuntimePHP,
		Shared: []string{"images"},
		PHP:    PHPSettings{MemoryLimitMB: 256, UploadMaxMB: 64},
		detect: func(f fileFacts) bool { return f.has("administrator/manifests/files/joomla.xml") },
	},
	{
		ID: "magento", Title: "Magento", Stack: StackPHP, Runtime: RuntimePHP, Root: "pub",
		After:        []string{"php bin/magento setup:upgrade --keep-generated", "php bin/magento cache:flush"},
		Shared:       []string{"pub/media", "var/log"},
		PHP:          PHPSettings{MemoryLimitMB: 2048, MaxExecutionS: 300, MaxInputVars: 10000, Workers: 8},
		Schedules:    []Schedule{{Name: "cron", When: "* * * * *", Command: "php bin/magento cron:run"}},
		CacheExclude: []string{"/checkout", "/customer", "/admin"},
		Deny:         magentoPrivate,
		// A product image of a size not made yet goes to get.php, which
		// makes it, as Magento's own server settings send it.
		Fronts: []FrontScript{{Path: "/media/", Script: "get.php"}},
		Tools:  []string{RuntimeComposer},
		detect: func(f fileFacts) bool {
			return f.has("bin/magento") || f.requires("magento/product-community-edition") || f.requires("magento/magento2-base")
		},
		build: func(fileFacts) []string { return []string{"composer install --no-dev --no-interaction --no-progress"} },
	},
	{
		ID: "nextjs", Title: "Next.js", Stack: StackNode, Runtime: RuntimeNode,
		Web:    "node .next/standalone/server.js",
		Env:    map[string]string{"NODE_ENV": "production", "HOSTNAME": "127.0.0.1", "PORT": "{port}"},
		Static: []StaticDir{{Path: "/_next/static", Dir: ".next/static"}},
		Copies: []CopyRule{{From: "public", To: ".next/standalone/public"}},
		detect: func(f fileFacts) bool { return f.dependsOn("next") },
		build:  nodeBuild,
	},
	{
		ID: "nuxt", Title: "Nuxt", Stack: StackNode, Runtime: RuntimeNode,
		Web:    "node .output/server/index.mjs",
		Env:    map[string]string{"NODE_ENV": "production", "HOST": "127.0.0.1", "PORT": "{port}"},
		detect: func(f fileFacts) bool { return f.dependsOn("nuxt") },
		build:  nodeBuild,
	},
	{
		ID: "astro", Title: "Astro", Stack: StackStatic, Runtime: RuntimeNode, Root: "dist",
		detect: func(f fileFacts) bool { return f.dependsOn("astro") },
		build:  nodeBuild,
	},
	{
		ID: "sveltekit", Title: "SvelteKit", Stack: StackNode, Runtime: RuntimeNode,
		Web:    "node build",
		Env:    map[string]string{"NODE_ENV": "production", "SOCKET_PATH": "{socket}"},
		detect: func(f fileFacts) bool { return f.dependsOn("@sveltejs/kit") },
		build:  nodeBuild,
	},
	{
		ID: "nestjs", Title: "NestJS", Stack: StackNode, Runtime: RuntimeNode,
		Web:    "node dist/main.js",
		Env:    map[string]string{"NODE_ENV": "production", "PORT": "{port}"},
		detect: func(f fileFacts) bool { return f.dependsOn("@nestjs/core") },
		build:  nodeBuild,
	},
	{
		ID: "express", Title: "Express", Stack: StackNode, Runtime: RuntimeNode,
		Web:    "node {main}",
		Env:    map[string]string{"NODE_ENV": "production", "PORT": "{port}"},
		detect: func(f fileFacts) bool { return f.dependsOn("express") },
		build:  func(f fileFacts) []string { return []string{nodeInstall(f, true)} },
	},
	{
		ID: "django", Title: "Django", Stack: StackPython, Runtime: RuntimePython,
		Web:    ".venv/bin/gunicorn {wsgi} --bind unix:{socket} --workers 3 --access-logfile -",
		After:  []string{".venv/bin/python manage.py migrate --noinput", ".venv/bin/python manage.py collectstatic --noinput"},
		Static: []StaticDir{{Path: "/static", Dir: "staticfiles"}},
		Tools:  []string{RuntimeUV},
		detect: func(f fileFacts) bool { return f.has("manage.py") },
		build: func(f fileFacts) []string {
			return append(pythonBuild(f), "uv pip install --python .venv gunicorn")
		},
	},
	{
		ID: "fastapi", Title: "FastAPI", Stack: StackPython, Runtime: RuntimePython,
		Web:    ".venv/bin/uvicorn {asgi} --uds {socket} --workers 2 --proxy-headers --forwarded-allow-ips *",
		Tools:  []string{RuntimeUV},
		detect: func(f fileFacts) bool { return f.python("fastapi") },
		build: func(f fileFacts) []string {
			return append(pythonBuild(f), "uv pip install --python .venv uvicorn")
		},
	},
	{
		ID: "flask", Title: "Flask", Stack: StackPython, Runtime: RuntimePython,
		Web:    ".venv/bin/gunicorn {wsgi} --bind unix:{socket} --workers 3 --access-logfile -",
		Tools:  []string{RuntimeUV},
		detect: func(f fileFacts) bool { return f.python("flask") },
		build: func(f fileFacts) []string {
			return append(pythonBuild(f), "uv pip install --python .venv gunicorn")
		},
	},
	{
		ID: "rails", Title: "Ruby on Rails", Stack: StackRuby, Runtime: RuntimeRuby,
		Web:    "bundle exec puma -b unix://{socket} -e production",
		Before: []string{"bin/rails db:migrate"},
		Shared: []string{"storage", "log"},
		Env:    map[string]string{"RAILS_ENV": "production", "RAILS_LOG_TO_STDOUT": "1", "BUNDLE_DEPLOYMENT": "1", "BUNDLE_WITHOUT": "development:test"},
		Static: []StaticDir{{Path: "/assets", Dir: "public/assets"}},
		detect: func(f fileFacts) bool { return f.has("config/application.rb") && f.mentions("Gemfile", "rails") },
		build:  func(fileFacts) []string { return []string{"bundle install", "bin/rails assets:precompile"} },
	},
	{
		ID: "hugo", Title: "Hugo", Stack: StackStatic, Root: "public",
		Tools: []string{RuntimeHugo},
		detect: func(f fileFacts) bool {
			return f.has("hugo.toml", "hugo.yaml", "hugo.json") || (f.has("config.toml") && f.has("archetypes", "content"))
		},
		build: func(fileFacts) []string { return []string{"hugo --minify"} },
	},
	{
		ID: "jekyll", Title: "Jekyll", Stack: StackStatic, Runtime: RuntimeRuby, Root: "_site",
		Env:    map[string]string{"BUNDLE_PATH": "vendor/bundle"},
		detect: func(f fileFacts) bool { return f.mentions("Gemfile", "jekyll") },
		build:  func(fileFacts) []string { return []string{"bundle install", "bundle exec jekyll build"} },
	},
	{
		ID: "eleventy", Title: "Eleventy", Stack: StackStatic, Runtime: RuntimeNode, Root: "_site",
		detect: func(f fileFacts) bool {
			return f.dependsOn("@11ty/eleventy") || f.has(".eleventy.js", "eleventy.config.js", "eleventy.config.mjs", "eleventy.config.cjs")
		},
		build: func(f fileFacts) []string { return []string{nodeInstall(f, false), "npx @11ty/eleventy"} },
	},
}

// presetByID returns a preset.
func presetByID(id string) (Preset, bool) {
	i := slices.IndexFunc(Presets, func(p Preset) bool { return p.ID == id })
	if i < 0 {
		return Preset{}, false
	}
	return Presets[i], true
}

// Detection is what a site's files look like.
type Detection struct {
	// Framework is the preset the files match, if any.
	Framework string `json:"framework,omitempty" doc:"The framework preset the files match"`
	// Stack is the stack the files need.
	Stack Stack `json:"stack,omitempty" doc:"The stack the files need"`
	// Hints are what the files say about entry points, for the presets'
	// commands: wsgi, asgi and main.
	Hints map[string]string `json:"hints,omitempty" doc:"Entry points found in the files"`
}

// detect works out the framework and stack of a release from its files.
func detect(f fileFacts) Detection {
	d := Detection{Hints: hints(f)}
	for _, p := range Presets {
		if p.detect != nil && p.detect(f) {
			d.Framework, d.Stack = p.ID, p.Stack
			return d
		}
	}
	switch {
	case f.has(".htaccess") && f.has("index.php"):
		d.Stack = StackApache
	case f.has("index.php", "composer.json"):
		d.Stack = StackPHP
	case f.has("deno.json", "deno.jsonc"):
		d.Stack = StackDeno
	case f.has("bun.lockb", "bun.lock"):
		d.Stack = StackBun
	case f.has("package.json"):
		d.Stack = StackNode
	case f.has("requirements.txt", "pyproject.toml"):
		d.Stack = StackPython
	case f.has("Gemfile"):
		d.Stack = StackRuby
	case f.has("index.html"):
		d.Stack = StackStatic
	}
	return d
}

var (
	djangoSettings = lazyregexp.New(`DJANGO_SETTINGS_MODULE['"]?\s*,\s*['"]([A-Za-z_][A-Za-z0-9_.]*)\.settings['"]`)
	nodeMain       = lazyregexp.New(`^[A-Za-z0-9_./-]{1,200}$`)
)

// hints finds the entry points the presets' commands name.
func hints(f fileFacts) map[string]string {
	h := map[string]string{}
	if m := djangoSettings.FindStringSubmatch(f.Contents["manage.py"]); m != nil {
		h["wsgi"] = m[1] + ".wsgi"
		h["asgi"] = m[1] + ".asgi:application"
	}
	if h["wsgi"] == "" {
		switch {
		case f.has("wsgi.py"):
			h["wsgi"] = "wsgi:app"
		case f.has("app.py"):
			h["wsgi"] = "app:app"
		default:
			h["wsgi"] = "main:app"
		}
	}
	if h["asgi"] == "" {
		switch {
		case f.has("main.py"):
			h["asgi"] = "main:app"
		case f.has("asgi.py"):
			h["asgi"] = "asgi:app"
		default:
			h["asgi"] = "app:app"
		}
	}
	var pkg struct {
		Main string `json:"main"`
	}
	_ = json.Unmarshal([]byte(f.Contents["package.json"]), &pkg)
	switch main := path.Clean(pkg.Main); {
	case pkg.Main != "" && nodeMain.MatchString(pkg.Main) && !strings.HasPrefix(main, ".."):
		h["main"] = main
	case f.has("server.js"):
		h["main"] = "server.js"
	case f.has("app.js"):
		h["main"] = "app.js"
	default:
		h["main"] = "index.js"
	}
	return h
}
