package web

import (
	"bytes"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// phpConfig is a PHP site's settings with the defaults filled in.
type phpConfig struct {
	Version           string
	MemoryLimitMB     int
	UploadMaxMB       int
	PostMaxMB         int
	MaxExecutionS     int
	MaxInputVars      int
	Workers           int
	OPcache           bool
	OPcacheMB         int
	CheckFiles        bool
	RevalidateSeconds int
	MaxFiles          int
	JIT               bool
	Timezone          string
	DisplayErrors     bool
	INI               string
}

// phpOf fills in a site's PHP settings from its preset and the defaults.
func phpOf(s PHPSettings, preset *Preset, rt *resolvedRuntime) *phpConfig {
	pick := func(site, fromPreset, fallback int) int {
		switch {
		case site > 0:
			return site
		case fromPreset > 0:
			return fromPreset
		}
		return fallback
	}
	var p PHPSettings
	if preset != nil {
		p = preset.PHP
	}
	c := &phpConfig{
		MemoryLimitMB: pick(s.MemoryLimitMB, p.MemoryLimitMB, 256),
		UploadMaxMB:   pick(s.UploadMaxMB, p.UploadMaxMB, 64),
		MaxExecutionS: pick(s.MaxExecutionS, p.MaxExecutionS, 60),
		MaxInputVars:  pick(s.MaxInputVars, p.MaxInputVars, 3000),
		Workers:       pick(s.Workers, p.Workers, 5),
		OPcache:       !s.OPcache.Disabled,
		OPcacheMB:     pick(s.OPcache.MemoryMB, 0, 128),
		CheckFiles:    s.OPcache.CheckFiles,
		MaxFiles:      pick(s.OPcache.MaxFiles, 0, 20000),
		// PHP runs without its JIT compiler too, so a version past its end
		// of life doesn't get the memory that needs.
		JIT:           s.OPcache.JIT && (rt == nil || !rt.Legacy),
		Timezone:      s.Timezone,
		DisplayErrors: s.DisplayErrors,
		INI:           s.INI,
	}
	c.PostMaxMB = pick(s.PostMaxMB, 0, c.UploadMaxMB)
	c.RevalidateSeconds = pick(s.OPcache.RevalidateSeconds, 0, 2)
	if c.Timezone == "" {
		c.Timezone = "UTC"
	}
	if rt != nil {
		c.Version = rt.Version
	}
	return c
}

// before reports whether the site's PHP is older than a release line, such
// as 7.3. A build a site names by its hash alone has no version to go by,
// and counts as a current one; one the builder makes for the site has the
// site's.
func (p *phpConfig) before(line string) bool {
	return p.Version != "" && newerVersion(line, p.Version)
}

// jitMode is how PHP's JIT compiler works where a site turns it on.
const jitMode = "tracing"

// packagedPHP reports whether the site's PHP comes from packages, which
// share the directories of the system's programs, rather than from a build,
// which has its own.
func (c *siteConfig) packagedPHP() bool {
	return c.Runtime != nil && c.Runtime.Name == RuntimePHP && c.Runtime.Build == ""
}

// phpProgram is the PHP a site's commands run with: its own, or the
// server's for a site of another kind.
func (c *siteConfig) phpProgram() string {
	switch {
	case c.packagedPHP():
		return "/usr/bin/php" + c.Runtime.Version
	case c.Runtime != nil && c.Runtime.Name == RuntimePHP:
		return path.Join(c.Runtime.Dir, "bin", "php")
	}
	return "/usr/bin/php"
}

// binDir is in the path of every site, ahead of the system's programs. Its
// sendmail is Racksail's, which sends from inside the site's sandbox, where
// Postfix's can't. For a site whose PHP comes from packages, the php in it
// is the site's: the system's is the newest version installed, whichever
// the site uses, and it's what a program with PHP in its first line runs
// with, such as those Composer puts in vendor/bin.
func (c *siteConfig) binDir() string { return path.Join(c.ConfigDir, "bin") }

// renderPHPCommand renders the php in binDir.
func renderPHPCommand(c *siteConfig) []byte {
	return []byte("#!/bin/sh\n" + system.GeneratedHeader + "\nexec " + c.phpProgram() + " \"$@\"\n")
}

// renderSendmailCommand renders the sendmail in binDir.
func renderSendmailCommand(c *siteConfig) []byte {
	return []byte("#!/bin/sh\n" + system.GeneratedHeader + "\nexec " + c.racksail() + " sendmail \"$@\"\n")
}

// racksail is the racksail executable the site's server has.
func (c *siteConfig) racksail() string {
	if c.Binary != "" {
		return c.Binary
	}
	return system.PackagedRacksail
}

// sendmailPath is PHP's sendmail_path for a site: the one its own settings
// name, or Racksail's sendmail, which mail() and the libraries that read
// the setting, such as PHPMailer and Symfony's native transport, then send
// with. Postfix's own sendmail can't run in the site's sandbox.
func (c *siteConfig) sendmailPath() string {
	if v, ok := iniSetting(c.PHP.INI, "sendmail_path"); ok {
		return v
	}
	return c.racksail() + " sendmail -t -i"
}

// iniSetting is the value the last line of php.ini text gives a setting,
// unquoted.
func iniSetting(ini, name string) (string, bool) {
	var value string
	found := false
	for line := range strings.Lines(ini) {
		k, v, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(k) != name {
			continue
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' && v[len(v)-1] == '"' || v[0] == '\'' && v[len(v)-1] == '\'') {
			v = v[1 : len(v)-1]
		}
		value, found = v, true
	}
	return value, found
}

// phpScanVar names the directories PHP reads ini files from after its
// php.ini.
const phpScanVar = "PHP_INI_SCAN_DIR"

// phpIniDir is where a site keeps the settings its sandbox asks of every
// PHP process it runs, not of PHP-FPM alone, which is all php.ini reaches:
// its workers and jobs, its builds, and the PHP that any of them starts, as
// Composer does for a package's scripts. PHP reads them after php.ini.
func (c *siteConfig) phpIniDir() string { return path.Join(c.ConfigDir, "php.d") }

// phpScanDirs is PHP_INI_SCAN_DIR for a site: the directory its PHP has
// built in, which the empty name before the colon stands for, then the
// site's.
func (c *siteConfig) phpScanDirs() string { return ":" + c.phpIniDir() }

// noRegexCompiler turns off the compiler PHP has for regular expressions,
// from 7.0. It needs memory that is both writable and executable, which a
// site's sandbox refuses; PHP would say so in a warning, at the first
// regular expression of every process, and Composer and many frameworks
// take any warning for a failure.
const noRegexCompiler = "pcre.jit = 0\n"

// sandboxINI is the file in phpIniDir with what renderSandboxINI renders.
const sandboxINI = "sandbox.ini"

// renderSandboxINI renders the settings a site's sandbox asks of PHP: the
// sendmail that sends from inside it, and no compiler for regular
// expressions where the sandbox denies the memory one needs.
func renderSandboxINI(c *siteConfig) []byte {
	var b strings.Builder
	b.WriteString("; " + system.GeneratedHeader + "\n; What the site's sandbox asks of PHP.\n[PHP]\n")
	b.WriteString("sendmail_path = " + iniValue(c.sendmailPath()) + "\n")
	if !c.allowsWriteExecute() {
		b.WriteString(noRegexCompiler)
	}
	return []byte(b.String())
}

// forceStderrSince is the first PHP whose PHP-FPM logs to its error output
// when asked with --force-stderr, along with what its workers print. A
// service's error output leads to the journal, but not by a path PHP-FPM
// could open: neither /proc/self/fd/2 nor /dev/stderr can be its log file.
// It opens the log file all the same, so it gets /dev/null for one. Older
// ones reach the journal through syslog, which newer ones would keep what
// their workers print from.
const forceStderrSince = "5.6"

// phpGrace is how long the requests PHP-FPM is answering have to finish
// when it reloads, as after a deploy, or stops; new ones wait meanwhile.
// Without it PHP-FPM ends them at once.
const phpGrace = 10 * time.Second

// iniValue quotes a php.ini value when it needs it.
func iniValue(v string) string {
	if v == "" || strings.ContainsAny(v, " ;\"'=") {
		return `"` + strings.ReplaceAll(v, `"`, "") + `"`
	}
	return v
}

// renderPHP renders a site's PHP-FPM configuration and php.ini.
func renderPHP(c *siteConfig) (fpm, ini []byte) {
	p := c.PHP
	var f bytes.Buffer
	fmt.Fprintf(&f, "; %s\n", system.GeneratedHeader)
	fmt.Fprintf(&f, "[global]\npid = %s\n", c.appSocket(0, "php-fpm.pid"))
	if p.before(forceStderrSince) {
		fmt.Fprintf(&f, "error_log = syslog\nsyslog.facility = daemon\nsyslog.ident = %s\n", c.Stem)
	} else {
		f.WriteString("error_log = /dev/null\n")
	}
	fmt.Fprintf(&f, "log_level = notice\ndaemonize = no\nprocess_control_timeout = %s\n\n", system.Seconds(phpGrace))
	fmt.Fprintf(&f, "[%s]\n", c.Stem)
	pool := c.Pool
	if pool == nil {
		pool = poolSettings(c)
	}
	writePool(&f, pool)

	var b bytes.Buffer
	fmt.Fprintf(&b, "; %s\n", system.GeneratedHeader)
	b.WriteString("[PHP]\n")
	line := func(k, v string) { fmt.Fprintf(&b, "%s = %s\n", k, v) }
	line("engine", "On")
	line("short_open_tag", "Off")
	line("precision", "14")
	line("output_buffering", "4096")
	line("zlib.output_compression", "Off")
	line("implicit_flush", "Off")
	line("serialize_precision", "-1")
	line("zend.enable_gc", "On")
	line("expose_php", "Off")
	line("max_execution_time", fmt.Sprint(p.MaxExecutionS))
	line("max_input_time", "60")
	line("max_input_vars", fmt.Sprint(p.MaxInputVars))
	line("memory_limit", fmt.Sprintf("%dM", p.MemoryLimitMB))
	line("error_reporting", "E_ALL & ~E_DEPRECATED & ~E_STRICT")
	if p.DisplayErrors {
		line("display_errors", "On")
		line("display_startup_errors", "On")
	} else {
		line("display_errors", "Off")
		line("display_startup_errors", "Off")
	}
	line("log_errors", "On")
	line("ignore_repeated_errors", "Off")
	line("html_errors", "On")
	line("variables_order", "\"GPCS\"")
	line("request_order", "\"GP\"")
	line("register_argc_argv", "Off")
	line("auto_globals_jit", "On")
	line("post_max_size", fmt.Sprintf("%dM", p.PostMaxMB))
	line("default_mimetype", "\"text/html\"")
	line("default_charset", "\"UTF-8\"")
	line("file_uploads", "On")
	line("upload_max_filesize", fmt.Sprintf("%dM", p.UploadMaxMB))
	line("max_file_uploads", "20")
	line("allow_url_fopen", "On")
	line("allow_url_include", "Off")
	line("default_socket_timeout", "60")
	line("cgi.fix_pathinfo", "0")
	line("sendmail_path", iniValue(c.racksail()+" sendmail -t -i"))
	if !c.allowsWriteExecute() {
		// PHP-FPM reads this again as it reloads, unlike its environment,
		// which names the directory of the site's other PHP settings.
		b.WriteString(noRegexCompiler)
	}
	b.WriteString("\n[Date]\n")
	line("date.timezone", iniValue(p.Timezone))
	b.WriteString("\n[Session]\n")
	line("session.save_handler", "files")
	line("session.use_strict_mode", "1")
	line("session.use_cookies", "1")
	line("session.cookie_secure", "1")
	line("session.cookie_httponly", "1")
	line("session.cookie_samesite", "Lax")
	line("session.use_only_cookies", "1")
	line("session.gc_probability", "1")
	line("session.gc_divisor", "1000")
	line("session.gc_maxlifetime", "1440")
	b.WriteString("\n[opcache]\n")
	if p.OPcache {
		line("opcache.enable", "1")
		line("opcache.enable_cli", "0")
		line("opcache.memory_consumption", fmt.Sprint(p.OPcacheMB))
		line("opcache.interned_strings_buffer", "16")
		line("opcache.max_accelerated_files", fmt.Sprint(p.MaxFiles))
		if p.CheckFiles {
			line("opcache.validate_timestamps", "1")
			line("opcache.revalidate_freq", fmt.Sprint(p.RevalidateSeconds))
		} else {
			// Deploys reload PHP, which empties the cache.
			line("opcache.validate_timestamps", "0")
		}
		if p.JIT {
			line("opcache.jit", jitMode)
			line("opcache.jit_buffer_size", "64M")
		} else {
			// Debian's package of OPcache says off instead, after these. That
			// lets a script turn the compiler on, so PHP sets its memory aside
			// all the same, and complains in the site's log that the sandbox
			// keeps it from being executable. Without any, it's off for good.
			line("opcache.jit", "disable")
			line("opcache.jit_buffer_size", "0")
		}
	} else {
		line("opcache.enable", "0")
	}
	if ini := strings.TrimSpace(p.INI); ini != "" {
		b.WriteString("\n; The site's own settings.\n[PHP]\n")
		b.WriteString(ini)
		b.WriteString("\n")
	}
	return f.Bytes(), b.Bytes()
}
