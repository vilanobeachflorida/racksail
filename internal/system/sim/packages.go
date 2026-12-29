package sim

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/url"
	"path"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/debian"
)

// PackageInfo describes a simulated Debian package.
type PackageInfo struct {
	Version string
	// Origin is the host of the repository the package comes from. Packages
	// from a host other than deb.debian.org need a matching apt source.
	Origin         string
	DownloadBytes  int64
	InstalledBytes int64
	// Units are the systemd units the package ships.
	Units []string
	// Depends lists packages installed along with it.
	Depends []string
	// Users are the system users the package creates when it is installed,
	// as Debian's maintainer scripts do, with their groups. Purging the
	// package removes them again unless another installed package names
	// them too.
	Users []PackageUser
	// Dirs are directories the package ships, such as its configuration
	// directory, made with their parents when it is installed. Purging it
	// removes those that are empty and that no other installed package
	// ships.
	Dirs []string
	// Files are files the package ships that software set up for it reads,
	// such as a schema to load, by path, made with their directories when
	// it is installed and removed with it.
	Files map[string]string
	// State are directories the package keeps its data in, such as a
	// database, made like Dirs when it is installed. Purging the package
	// removes them with what they hold, as its maintainer scripts do.
	State []string
	// Component is the component of Debian's archive the package is in:
	// main when empty, or contrib, which a server's apt sources have to
	// turn on. Source is the source package it is built from, which apt's
	// pins may name.
	Component, Source string
}

// PackageUser is a system user a simulated package creates.
type PackageUser struct {
	Name string
	// Group is the user's primary group, which is created when missing; a
	// group of the user's own name when empty.
	Group string
	// Groups are supplementary groups, created when missing.
	Groups []string
	Home   string
}

type catalogItem struct {
	version   string
	origin    string
	download  int64
	installed int64
	units     []string
	depends   []string
	users     []PackageUser
	dirs      []string
	files     map[string]string
	state     []string
	// component and source are those of PackageInfo.
	component, source string
	// madeUp marks an entry for a name the archive was never told of.
	madeUp bool
}

func (c catalogItem) pkg(name, arch string) system.Package {
	return system.Package{Name: name, Version: c.version, Arch: arch, DownloadBytes: c.download, InstalledBytes: c.installed, Origin: c.origin}
}

const debianOrigin = "deb.debian.org"

var (
	catalogMu sync.RWMutex
	// The simulated archive: versions and sizes resemble Debian 13 and the
	// vendor repositories Racksail uses.
	catalog = map[string]catalogItem{
		"base-files":             {version: "13.8", download: 70 << 10, installed: 400 << 10},
		"linux-image-amd64":      {version: "6.12.48-1", download: 1 << 20, installed: 4 << 20},
		"linux-image-arm64":      {version: "6.12.48-1", download: 1 << 20, installed: 4 << 20},
		"systemd-zram-generator": {version: "1.2.1-2", download: 400 << 10, installed: 1 << 20, units: []string{"systemd-zram-setup@.service"}},
		"unattended-upgrades":    {version: "2.12", download: 80 << 10, installed: 400 << 10, units: []string{"unattended-upgrades.service"}},
		"systemd-timesyncd":      {version: "257.8-1", download: 60 << 10, installed: 200 << 10, units: []string{"systemd-timesyncd.service"}},
		"systemd":                {version: "257.8-1", download: 3 << 20, installed: 11 << 20},
		"systemd-sysv":           {version: "257.8-1", download: 60 << 10, installed: 100 << 10},
		"systemd-resolved":       {version: "257.8-1", download: 300 << 10, installed: 800 << 10, units: []string{resolvedUnit}},
		"openssh-server":         {version: "1:10.0p1-7", download: 600 << 10, installed: 2 << 20, units: []string{"ssh.service", "ssh.socket"}},
		"openssh-client":         {version: "1:10.0p1-7", download: 1 << 20, installed: 5 << 20},
		"btrfs-progs":            {version: "6.14-1", download: 1 << 20, installed: 6 << 20},
		"ca-certificates":        {version: "20250419", download: 160 << 10, installed: 400 << 10},
		"sudo":                   {version: "1.9.16p2-3", download: 2 << 20, installed: 6 << 20},
		"cron":                   {version: "3.0pl1-197", download: 80 << 10, installed: 300 << 10, units: []string{"cron.service"}},
		"nftables":               {version: "1.1.3-1", download: 80 << 10, installed: 300 << 10, units: []string{"nftables.service"}},
		"apache2":                {version: "2.4.65-2", download: 1 << 20, installed: 6 << 20, units: []string{"apache2.service", "apache2@.service"}},
		"mariadb-server":         {version: "1:11.8.3-0+deb13u1", download: 9 << 20, installed: 120 << 20, units: []string{"mariadb.service"}, depends: []string{"mariadb-client"}},
		"mariadb-client":         {version: "1:11.8.3-0+deb13u1", download: 3 << 20, installed: 30 << 20},
		"postgresql-17":          {version: "17.6-0+deb13u1", download: 18 << 20, installed: 60 << 20, units: []string{"postgresql@17-main.service", "postgresql.service"}},
		"valkey-server":          {version: "8.1.1+dfsg1-3", download: 60 << 10, installed: 190 << 10, units: []string{"valkey-server.service"}, depends: []string{"valkey-tools"}},
		"valkey-tools":           {version: "8.1.1+dfsg1-3", download: 1 << 20, installed: 5 << 20},
		"memcached":              {version: "1.6.38-1", download: 200 << 10, installed: 500 << 10, units: []string{"memcached.service"}},
		"knot":                   {version: "3.4.7-1", download: 1 << 20, installed: 4 << 20, units: []string{"knot.service"}},
		"unbound":                {version: "1.22.0-2", download: 1 << 20, installed: 3 << 20, units: []string{"unbound.service"}},
		"postfix":                {version: "3.10.3-1", download: 2 << 20, installed: 5 << 20, units: []string{"postfix.service"}},
		"cyrus-imapd":            {version: "3.10.1-1", download: 4 << 20, installed: 14 << 20, units: []string{"cyrus-imapd.service"}},
		"cyrus-pop3d":            {version: "3.10.1-1", download: 100 << 10, installed: 300 << 10},
		"cyrus-caldav":           {version: "3.10.1-1", download: 700 << 10, installed: 2 << 20},
		"rspamd":                 {version: "3.12.1-1", download: 4 << 20, installed: 16 << 20, units: []string{"rspamd.service"}},
		"docker.io":              {version: "26.1.5+dfsg1-9", download: 30 << 20, installed: 110 << 20, units: []string{"docker.service", "docker.socket"}},
		"podman":                 {version: "5.4.2+ds1-2", download: 14 << 20, installed: 50 << 20},
		"incus":                  {version: "6.0.4-2", download: 30 << 20, installed: 100 << 20, units: []string{"incus.service", "incus.socket", "incus-startup.service"}},
		"qemu-system-x86":        {version: "1:10.0.3+ds-1", download: 12 << 20, installed: 50 << 20},
		"qemu-system-arm":        {version: "1:10.0.3+ds-1", download: 12 << 20, installed: 50 << 20},
		"ovmf":                   {version: "2025.02-8", download: 7 << 20, installed: 20 << 20},
		"qemu-efi-aarch64":       {version: "2025.02-8", download: 4 << 20, installed: 12 << 20},
		"swtpm":                  {version: "0.7.3-2", download: 150 << 10, installed: 500 << 10},
		"mdadm":                  {version: "4.4-11", download: 500 << 10, installed: 1 << 20, units: []string{"mdmonitor.service"}},
		"snapraid":               {version: "12.4-1", download: 300 << 10, installed: 900 << 10},
		"mergerfs":               {version: "2.40.2-5", download: 300 << 10, installed: 900 << 10},
		"cryptsetup-bin":         {version: "2:2.7.5-2", download: 220 << 10, installed: 700 << 10},
		"smartmontools":          {version: "7.4-3", download: 600 << 10, installed: 2 << 20, units: []string{"smartmontools.service"}},
		"hd-idle":                {version: "1.21+ds-3", download: 1 << 20, installed: 3 << 20, units: []string{"hd-idle.service"}},
		"zfs-dkms":               {version: "2.3.2-2", origin: debianOrigin, download: 3 << 20, installed: 20 << 20, component: debian.Contrib, source: system.ZFSSourcePackage},
		"zfsutils-linux":         {version: "2.3.2-2", download: 600 << 10, installed: 2 << 20, units: []string{"zfs-import-cache.service", "zfs-mount.service"}, component: debian.Contrib, source: system.ZFSSourcePackage},
		"linux-headers-amd64":    {version: "6.12.48-1", download: 1 << 20, installed: 4 << 20},
		"linux-headers-arm64":    {version: "6.12.48-1", download: 1 << 20, installed: 4 << 20},
		"samba":                  {version: "2:4.22.4+dfsg-1", download: 4 << 20, installed: 20 << 20, units: []string{"smbd.service", "nmbd.service"}},
		"nfs-kernel-server":      {version: "1:2.8.3-1", download: 200 << 10, installed: 600 << 10, units: []string{"nfs-server.service"}},
		"nut":                    {version: "2.8.1-5", download: 300 << 10, installed: 1 << 20, units: []string{"nut-server.service", "nut-monitor.service"}},
		"wireguard-tools":        {version: "1.0.20210914-1.1", download: 100 << 10, installed: 300 << 10, units: []string{"wg-quick@.service"}},
		"lm-sensors":             {version: "1:3.6.2-2", download: 100 << 10, installed: 400 << 10},
		"restic":                 {version: "0.18.0-1", download: 9 << 20, installed: 26 << 20},
		"rsync":                  {version: "3.4.1+ds1-5", download: 400 << 10, installed: 800 << 10},
		"mmdebstrap":             {version: "1.5.7-1", download: 200 << 10, installed: 700 << 10},
		"clamav":                 {version: "1.4.3+dfsg-1", download: 300 << 10, installed: 1 << 20, depends: []string{"clamav-base", "libclamav12"}},
		"clamav-base":            {version: "1.4.3+dfsg-1", download: 200 << 10, installed: 600 << 10},
		"libclamav12":            {version: "1.4.3+dfsg-1", download: 6 << 20, installed: 20 << 20},
		"clamav-daemon":          {version: "1.4.3+dfsg-1", download: 300 << 10, installed: 1 << 20, units: []string{"clamav-daemon.service"}, depends: []string{"clamav"}},
		"clamav-freshclam":       {version: "1.4.3+dfsg-1", download: 100 << 10, installed: 300 << 10, units: []string{"clamav-freshclam.service"}},
		"php8.4-fpm":             {version: "8.4.13-1+0~20251002", origin: "packages.sury.org", download: 2 << 20, installed: 7 << 20, units: []string{"php8.4-fpm.service"}, depends: []string{"php8.4-cli", "php8.4-common"}},
		"php8.4-cli":             {version: "8.4.13-1+0~20251002", origin: "packages.sury.org", download: 2 << 20, installed: 6 << 20},
		"php8.4-common":          {version: "8.4.13-1+0~20251002", origin: "packages.sury.org", download: 800 << 10, installed: 3 << 20},
		"php8.3-fpm":             {version: "8.3.26-1+0~20251002", origin: "packages.sury.org", download: 2 << 20, installed: 7 << 20, units: []string{"php8.3-fpm.service"}},
		"php8.2-fpm":             {version: "8.2.29-1+0~20250707", origin: "packages.sury.org", download: 2 << 20, installed: 7 << 20, units: []string{"php8.2-fpm.service"}},
		"php7.4-fpm":             {version: "7.4.33-24+0~20250707", origin: "packages.sury.org", download: 2 << 20, installed: 6 << 20, units: []string{"php7.4-fpm.service"}},
	}

	// packageUsers are the system users packages of the archive create,
	// as their maintainer scripts do on Debian.
	packageUsers = map[string][]PackageUser{
		"valkey-server": {{Name: "valkey", Home: "/var/lib/valkey"}},
		"postfix":       {{Name: "postfix", Groups: []string{"postdrop"}, Home: "/var/spool/postfix"}},
		"cyrus-imapd":   {{Name: "cyrus", Group: "mail", Home: "/var/spool/cyrus"}},
		"rspamd":        {{Name: "_rspamd", Home: "/var/lib/rspamd"}},
	}

	// packageDirs are the directories packages of the archive ship that
	// software set up for them writes into.
	packageDirs = map[string][]string{
		"valkey-server": {"/etc/valkey", "/var/lib/valkey"},
		"postfix":       {"/etc/postfix", "/var/spool/postfix"},
		"cyrus-imapd":   {"/var/lib/cyrus", "/var/spool/cyrus", "/var/spool/cyrus/mail", "/var/spool/sieve"},
		"rspamd":        {"/etc/rspamd", "/etc/rspamd/local.d", "/var/lib/rspamd"},
	}
)

// RegisterPackage adds or replaces a package in the simulated archive.
// Modules call it from init functions in their simulation code.
func RegisterPackage(name string, info PackageInfo) {
	catalogMu.Lock()
	defer catalogMu.Unlock()
	if info.Origin == "" {
		info.Origin = debianOrigin
	}
	catalog[name] = catalogItem{
		version: info.Version, origin: info.Origin, download: info.DownloadBytes,
		installed: info.InstalledBytes, units: slices.Clone(info.Units), depends: slices.Clone(info.Depends),
		users: slices.Clone(info.Users), dirs: slices.Clone(info.Dirs), files: maps.Clone(info.Files),
		state: slices.Clone(info.State), component: info.Component, source: info.Source,
	}
}

// Archive lists the packages the simulated archive was told of, the ones
// RegisterPackage added among them, with the host of the repository each
// comes from. packaging/debcheck holds them to the real repositories.
func Archive() map[string]string {
	catalogMu.RLock()
	defer catalogMu.RUnlock()
	out := make(map[string]string, len(catalog))
	for name, c := range catalog {
		out[name] = c.origin
		if c.origin == "" {
			out[name] = debianOrigin
		}
	}
	return out
}

// catalogEntry returns the archive entry for a package. Unknown names get a
// generated entry, so modules can install what Debian ships without teaching
// the simulation about it first; resolve refuses the ones Debian doesn't
// have.
func catalogEntry(name string) catalogItem {
	catalogMu.RLock()
	defer catalogMu.RUnlock()
	if c, ok := catalog[name]; ok {
		if c.origin == "" {
			c.origin = debianOrigin
		}
		if c.users == nil {
			c.users = packageUsers[name]
		}
		if c.dirs == nil {
			c.dirs = packageDirs[name]
		}
		return c
	}
	h := hash(name)
	return catalogItem{
		version:   fmt.Sprintf("%d.%d.%d-1", 1+h%4, h%10, h%7),
		origin:    debianOrigin,
		download:  int64(64<<10 + h%(4<<20)),
		installed: int64(256<<10 + h%(16<<20)),
		madeUp:    true,
	}
}

type simPackages struct{ m *Machine }

// ownSources are the entries of the files apt reads its sources from. The
// caller holds m.mu.
func (m *Machine) ownSources() []system.AptEntry {
	var out []system.AptEntry
	for _, f := range m.aptFiles(system.AptSourcesList, system.AptSourceDir, ".list", ".sources") {
		for _, e := range system.ParseAptSources(f, m.files[f].data) {
			if !e.Disabled {
				out = append(out, e)
			}
		}
	}
	return out
}

// readable says why apt can't read its sources, as it can't once two of
// them name one repository with different keys. One that names no key goes
// with any other. The caller holds m.mu.
func (m *Machine) readable() error {
	entries := m.ownSources()
	for i, e := range entries {
		for _, other := range entries[i+1:] {
			for _, u := range other.URIs {
				if e.SignedBy != "" && other.SignedBy != "" && e.SignedBy != other.SignedBy && system.SameRepository(e, u, other.Suites...) {
					return &system.ExitError{Program: "apt-get", ExitCode: 100, Stderr: fmt.Sprintf(
						"E: Conflicting values set for option Signed-By regarding source %s %s: %s != %s\nE: The list of sources could not be read.",
						u, strings.Join(other.Suites, " "), e.SignedBy, other.SignedBy)}
				}
			}
		}
	}
	return nil
}

// resolve expands names to the packages Install would add. The caller holds
// m.mu.
func (m *Machine) resolve(names []string) ([]system.Package, error) {
	if err := m.readable(); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []system.Package
	var visit func(name string) error
	visit = func(name string) error {
		if seen[name] {
			return nil
		}
		seen[name] = true
		if _, installed := m.packages[name]; installed {
			return nil
		}
		if m.noLists {
			return fmt.Errorf("unable to locate package %s, as the package lists were never downloaded: %w", name, system.ErrNotFound)
		}
		if release, ok := headersOf(name); ok {
			if release != m.availableKernel() {
				return fmt.Errorf("package %s has no installation candidate; Debian's archive has the headers of the kernel %s alone: %w", name, m.availableKernel(), system.ErrNotFound)
			}
			out = append(out, system.Package{Name: name, Version: m.newestVersion(name), Arch: m.facts.Arch, DownloadBytes: 12 << 20, InstalledBytes: 70 << 20, Origin: debianOrigin})
			return nil
		}
		e := catalogEntry(name)
		if e.origin != debianOrigin && !m.hasSourceFor(e.origin, name) {
			return fmt.Errorf("package %s has no installation candidate; it comes from %s: %w", name, e.origin, system.ErrNotFound)
		}
		if e.component == debian.Contrib && m.facts.Stick == nil && !m.contribFor(name, e.source) {
			return fmt.Errorf("package %s has no installation candidate; Debian keeps it in contrib, which the server's apt sources don't have or its pins keep out: %w", name, system.ErrNotFound)
		}
		if name == headersPackage[m.facts.Arch] {
			// It brings the headers of the newest kernel there is.
			if err := visit("linux-headers-" + m.availableKernel()); err != nil {
				return err
			}
		}
		if e.madeUp && !debian.Has(m.facts.Arch, name) && !m.hasSourceFor("", name) {
			return fmt.Errorf("package %s has no installation candidate; Debian %s has none for %s, as internal/system/debian records: %w",
				name, debian.Release, m.facts.Arch, system.ErrNotFound)
		}
		out = append(out, e.pkg(name, m.facts.Arch))
		for _, d := range e.depends {
			if err := visit(d); err != nil {
				return err
			}
		}
		return nil
	}
	for _, n := range names {
		if err := visit(n); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// hasSourceFor reports whether one of the vendor repositories the machine
// has may provide a package: the one at origin, or any when it is empty.
// The caller holds m.mu.
func (m *Machine) hasSourceFor(origin, pkg string) bool {
	for _, src := range m.sources {
		for _, u := range src.URIs {
			parsed, err := url.Parse(u)
			if err != nil || origin != "" && parsed.Hostname() != origin {
				continue
			}
			for _, pattern := range src.Packages {
				if ok, _ := path.Match(pattern, pkg); ok {
					return true
				}
			}
		}
	}
	// One the server's admin added has whatever is there.
	return origin != "" && slices.ContainsFunc(m.ownSources(), func(e system.AptEntry) bool {
		return !strings.HasPrefix(path.Base(e.File), "racksail-") && slices.ContainsFunc(e.URIs, func(u string) bool {
			parsed, err := url.Parse(u)
			return err == nil && parsed.Hostname() == origin
		})
	})
}

func (p simPackages) Installed(ctx context.Context, names ...string) ([]system.Package, error) {
	m := p.m
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	var out []system.Package
	for _, n := range names {
		if pkg, ok := m.packages[n]; ok {
			out = append(out, pkg)
		} else if pkg, ok := m.compiledZFS(); ok && n == pkg.Name {
			out = append(out, pkg)
		}
	}
	return out, nil
}

func (p simPackages) Candidates(ctx context.Context, names ...string) ([]system.Package, error) {
	m := p.m
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	return m.resolve(names)
}

func (p simPackages) UpdateIndex(ctx context.Context) error {
	m := p.m
	m.delay(ctx, opUpdateIndex, 0)
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("packages", "update_index", ""); err != nil {
		return err
	}
	if err := m.readable(); err != nil {
		return err
	}
	m.noLists = false
	return nil
}

func (p simPackages) Install(ctx context.Context, pkgs ...system.PackageRequest) error {
	m := p.m
	var bytes int64
	for _, r := range pkgs {
		e := catalogEntry(r.Name)
		bytes += e.download + e.installed/4
	}
	// About 40 MB/s for downloading and unpacking together.
	m.delay(ctx, opInstall, time.Duration(bytes/(40<<10))*time.Millisecond)
	if err := m.lockPackages(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	names := make([]string, len(pkgs))
	for i, r := range pkgs {
		names[i] = r.Name
		if err := m.record("packages", "install", r.Name); err != nil {
			return err
		}
	}
	add, err := m.resolve(names)
	if err != nil {
		return err
	}
	for _, r := range pkgs {
		if v := m.newestVersion(r.Name); r.Version != "" && r.Version != v {
			return fmt.Errorf("version %s of %s is not available (candidate %s): %w", r.Version, r.Name, v, system.ErrNotFound)
		}
	}
	for _, r := range pkgs {
		if cur, ok := m.packages[r.Name]; ok {
			cur.Version = m.newestVersion(r.Name)
			m.packages[r.Name] = cur
		}
	}
	for _, pkg := range add {
		pkg.Version = m.newestVersion(pkg.Name)
		m.packages[pkg.Name] = pkg
		m.addPackageUsers(catalogEntry(pkg.Name).users)
		m.addPackageDirs(catalogEntry(pkg.Name).dirs)
		m.addPackageDirs(catalogEntry(pkg.Name).state)
		for name, content := range catalogEntry(pkg.Name).files {
			m.addPackageDirs([]string{path.Dir(name)})
			m.files[name] = &node{mode: 0o644, modTime: m.now(), data: []byte(content)}
		}
	}
	if err := m.dkmsInstalled(add); err != nil {
		return err
	}
	// Debian starts and enables the services a package ships once all the
	// packages are unpacked. One that doesn't start doesn't keep its package
	// from being installed.
	for _, pkg := range add {
		for _, u := range catalogEntry(pkg.Name).units {
			if strings.Contains(u, "@.") {
				continue
			}
			m.enabled[u] = true
			if path.Ext(u) == ".service" || path.Ext(u) == ".socket" {
				_ = m.startUnit(u)
			}
		}
	}
	return nil
}

func (p simPackages) Remove(ctx context.Context, purge bool, names ...string) error {
	m := p.m
	m.delay(ctx, opRemove, 0)
	if err := m.lockPackages(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.readable(); err != nil {
		return err
	}
	for _, n := range names {
		if err := m.record("packages", "remove", n); err != nil {
			return err
		}
		if _, ok := m.packages[n]; !ok {
			continue
		}
		for _, u := range catalogEntry(n).units {
			m.stopUnit(u)
			delete(m.units, u)
			delete(m.enabled, u)
		}
		delete(m.packages, n)
		for name := range catalogEntry(n).files {
			delete(m.files, name)
		}
		if purge {
			m.removePackageState(catalogEntry(n).state)
			m.removePackageUsers(catalogEntry(n).users)
			m.removePackageDirs(catalogEntry(n).dirs)
		}
	}
	return nil
}

// addPackageDirs makes the directories a package ships, with their
// parents, owned by root. The caller holds m.mu.
func (m *Machine) addPackageDirs(dirs []string) {
	for _, d := range dirs {
		for p := path.Clean(d); p != "/"; p = path.Dir(p) {
			if _, ok := m.files[p]; ok {
				break
			}
			m.files[p] = &node{mode: fs.ModeDir | 0o755, modTime: m.now()}
		}
	}
}

// removePackageState removes the directories a purged package keeps its
// data in, with what they hold. The caller holds m.mu.
func (m *Machine) removePackageState(dirs []string) {
	for _, d := range dirs {
		d = path.Clean(d)
		for p := range m.files {
			if p == d || strings.HasPrefix(p, d+"/") {
				delete(m.files, p)
			}
		}
	}
}

// removePackageDirs removes the directories of a purged package that are
// empty and that no installed package ships, deepest first. The caller
// holds m.mu.
func (m *Machine) removePackageDirs(dirs []string) {
	kept := map[string]bool{}
	for name := range m.packages {
		for _, d := range catalogEntry(name).dirs {
			kept[d] = true
		}
	}
	sorted := slices.Clone(dirs)
	slices.SortFunc(sorted, func(a, b string) int { return len(b) - len(a) })
	for _, d := range sorted {
		n, ok := m.files[d]
		if !ok || kept[d] || !n.mode.IsDir() {
			continue
		}
		empty := true
		for p := range m.files {
			if strings.HasPrefix(p, d+"/") {
				empty = false
				break
			}
		}
		if empty {
			delete(m.files, d)
		}
	}
}

// addPackageUsers creates the system users a package's maintainer scripts
// would, with their groups, leaving alone any that exist. The caller holds
// m.mu.
func (m *Machine) addPackageUsers(users []PackageUser) {
	for _, pu := range users {
		group := pu.Group
		if group == "" {
			group = pu.Name
		}
		for _, g := range append([]string{group}, pu.Groups...) {
			if _, ok := m.groups[g]; !ok {
				m.groups[g] = &system.Group{Name: g, GID: m.freeID(true, 999), System: true}
			}
		}
		if _, ok := m.users[pu.Name]; ok {
			continue
		}
		home := pu.Home
		if home == "" {
			home = "/nonexistent"
		}
		m.users[pu.Name] = &system.User{Name: pu.Name, UID: m.freeID(true, 999), GID: m.groups[group].GID, Groups: slices.Clone(pu.Groups),
			Home: home, Shell: "/usr/sbin/nologin", System: true, Locked: true}
		for _, g := range pu.Groups {
			if grp := m.groups[g]; !slices.Contains(grp.Members, pu.Name) {
				grp.Members = append(grp.Members, pu.Name)
			}
		}
	}
}

// removePackageUsers removes what addPackageUsers created for a package
// that was purged, keeping the users and groups another installed package
// names. The caller holds m.mu.
func (m *Machine) removePackageUsers(users []PackageUser) {
	kept := map[string]bool{}
	for name := range m.packages {
		for _, pu := range catalogEntry(name).users {
			kept[pu.Name], kept[pu.Group] = true, true
			for _, g := range pu.Groups {
				kept[g] = true
			}
		}
	}
	for _, pu := range users {
		if !kept[pu.Name] {
			delete(m.users, pu.Name)
			for _, g := range m.groups {
				g.Members = slices.DeleteFunc(g.Members, func(n string) bool { return n == pu.Name })
			}
		}
		group := pu.Group
		if group == "" {
			group = pu.Name
		}
		for _, g := range append([]string{group}, pu.Groups...) {
			if grp, ok := m.groups[g]; ok && !kept[g] && len(grp.Members) == 0 && !m.primaryGroup(grp.GID) {
				delete(m.groups, g)
			}
		}
	}
}

// primaryGroup reports whether a user has the group as its primary group.
// The caller holds m.mu.
func (m *Machine) primaryGroup(gid int) bool {
	for _, u := range m.users {
		if u.GID == gid {
			return true
		}
	}
	return false
}

func (p simPackages) Upgradable(ctx context.Context, full bool) ([]system.Package, error) {
	m := p.m
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	if err := m.readable(); err != nil {
		return nil, err
	}
	var out []system.Package
	image := m.ofImage()
	for name, pkg := range m.packages {
		// A new kernel brings new packages, so a plain upgrade keeps it back,
		// and its headers with it.
		if (name == kernelPackage[m.facts.Arch] || name == headersPackage[m.facts.Arch]) && !full || image[name] != nil {
			continue
		}
		if v := m.newestVersion(name); v != pkg.Version {
			up := catalogEntry(name).pkg(name, m.facts.Arch)
			up.Version = v
			if origin := m.offerOrigins[name]; origin != "" {
				up.Origin = origin
			}
			out = append(out, up)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// kernelPackage is the package whose upgrades install a new kernel, and
// headersPackage the one whose upgrades install its headers.
var (
	kernelPackage  = map[string]string{"amd64": "linux-image-amd64", "arm64": "linux-image-arm64"}
	headersPackage = map[string]string{"amd64": "linux-headers-amd64", "arm64": "linux-headers-arm64"}
)

// headersOf returns the kernel whose headers a package has, for the
// packages of one kernel's headers, such as linux-headers-6.12.48+deb13-amd64.
func headersOf(name string) (string, bool) {
	release, ok := strings.CutPrefix(name, "linux-headers-")
	return release, ok && system.ValidKernel(release)
}

// availableKernel is the kernel Debian's archive has now, whose headers
// alone it has too. The caller holds m.mu.
func (m *Machine) availableKernel() string {
	return kernelRelease(m.newestVersion(kernelPackage[m.facts.Arch]), m.facts.Arch)
}

// kernelRelease turns a kernel package version such as 6.12.57-1 into the
// release the kernel reports, 6.12.57+deb13-amd64.
func kernelRelease(version, arch string) string {
	upstream, _, _ := strings.Cut(version, "-")
	return upstream + "+deb13-" + arch
}

func (p simPackages) Upgrade(ctx context.Context, full bool) error {
	m := p.m
	m.delay(ctx, opUpgrade, 0)
	if err := m.lockPackages(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("packages", "upgrade", fmt.Sprint(full)); err != nil {
		return err
	}
	if err := m.readable(); err != nil {
		return err
	}
	image := m.ofImage()
	for name, pkg := range m.packages {
		v := m.newestVersion(name)
		if v == pkg.Version || m.holds[name] || image[name] != nil {
			continue
		}
		// A new kernel brings new packages, which only a full upgrade
		// installs.
		if name == kernelPackage[m.facts.Arch] {
			if !full {
				continue
			}
			release := kernelRelease(v, m.facts.Arch)
			if err := m.writeFile("/boot/vmlinuz-"+release, []byte("simulated kernel "+release), 0o644, system.Owner{}); err != nil {
				return err
			}
		}
		if name == headersPackage[m.facts.Arch] {
			if !full {
				continue
			}
			headers := "linux-headers-" + kernelRelease(v, m.facts.Arch)
			m.packages[headers] = system.Package{Name: headers, Version: m.newestVersion(headers), Arch: m.facts.Arch, Origin: debianOrigin}
			// DKMS compiles what it has for a kernel whose headers come.
			if err := m.dkmsInstalled([]system.Package{m.packages[headers]}); err != nil {
				return err
			}
		}
		pkg.Version = v
		m.packages[name] = pkg
		for _, u := range catalogEntry(name).units {
			if rt, ok := m.units[u]; ok && rt.active == "active" {
				m.stopUnit(u)
				if err := m.startUnit(u); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (p simPackages) Held(ctx context.Context) ([]string, error) {
	m := p.m
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.holds))
	for n := range m.holds {
		out = append(out, n)
	}
	sort.Strings(out)
	return out, nil
}

// Changing implements system.PackageWatcher.
func (p simPackages) Changing(ctx context.Context) (bool, error) {
	m := p.m
	if err := m.lock(ctx); err != nil {
		return false, err
	}
	defer m.mu.Unlock()
	return m.changing, nil
}

// Hold implements system.PackageWatcher. The lock goes with the program that
// has it when the server restarts.
func (p simPackages) Hold(ctx context.Context) (func(), error) {
	m := p.m
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	if m.changing {
		return nil, system.ErrChanging
	}
	if m.freed == nil {
		m.freed = make(chan struct{})
	}
	m.keepers++
	freed := m.freed
	return sync.OnceFunc(func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.freed != freed {
			return
		}
		if m.keepers--; m.keepers == 0 {
			m.freePackages()
		}
	}), nil
}

// freePackages lets go of the lock Hold took, for all who did. The caller
// holds m.mu.
func (m *Machine) freePackages() {
	if m.freed != nil {
		close(m.freed)
	}
	m.freed, m.keepers = nil, 0
}

// lockPackages takes m.mu for apt once nobody holds the lock packages are
// changed with, which apt waits for. A restart of the server ends that apt.
func (m *Machine) lockPackages(ctx context.Context) error {
	m.mu.Lock()
	boots := m.boots
	m.mu.Unlock()
	for {
		if err := m.lock(ctx); err != nil {
			return err
		}
		freed := m.freed
		if m.boots != boots {
			m.mu.Unlock()
			return &system.ExitError{Program: "apt-get", ExitCode: -1, Signal: syscall.SIGTERM}
		}
		if freed == nil {
			return nil
		}
		m.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-freed:
		}
	}
}

// SetPackagesChanging has something change packages, as an upgrade someone
// started in a terminal does, until it is set back.
func (m *Machine) SetPackagesChanging(changing bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.changing = changing
}

// InstalledBefore puts a file on the server that was there before it started,
// such as a kernel it doesn't run all the same.
func (m *Machine) InstalledBefore(p string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.files[p] = &node{mode: 0o644, modTime: m.facts.BootTime.Add(-time.Hour), data: []byte("simulated " + path.Base(p))}
	m.changed()
}

// Reboot restarts the simulated server: the newest installed kernel runs,
// processes are gone, and units enabled at boot start again.
func (m *Machine) Reboot() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rebootLocked()
	m.changed()
}

// rebootLocked does the reboot. The caller holds m.mu.
func (m *Machine) rebootLocked() {
	for name := range m.units {
		m.stopUnit(name)
	}
	clear(m.transient)
	clear(m.timers)
	m.boots++
	m.freePackages()
	// Encrypted volumes stay closed until someone opens them again.
	for name := range m.crypts {
		m.mounts = slices.DeleteFunc(m.mounts, func(mt system.Mount) bool { return mt.Source == m.crypts[name].Volume.Path })
		m.closeVolume(name)
	}
	// /run is empty again, with the runtime drop-ins kept there, the pins
	// and what SFTP logins see.
	m.removeTree(system.RuntimeControlDir)
	m.pinsRebooted()
	if m.logins != nil {
		clear(m.logins.Binds)
	}
	m.removeTree(system.SFTPJailsDir)
	for pid := range m.procs {
		if pid != 1 {
			delete(m.procs, pid)
		}
	}
	now := m.now()
	m.containersRebooted(now)
	m.facts.BootTime = now
	m.facts.BootID = fmt.Sprintf("%016x%016x", hash(m.hostname+"boot"), hash(now.String()))
	if newest := m.newestKernel(); newest != "" {
		m.facts.Kernel = newest
	}
	// The firmware enrolls a key that waited for the boot once the person
	// confirms it, which the simulator takes as done.
	if m.mok != nil && m.mok.Pending {
		m.mok.Pending, m.mok.Enrolled = false, true
	}
	m.logSystemd("", system.PriorityInfo, "Booting %s %s.", m.facts.OS.PrettyName, m.facts.Kernel)
	if m.facts.Stick != nil {
		if err := errors.Join(m.becomeOther(), m.forgetMemory()); err != nil {
			m.logSystemd("", system.PriorityError, "Starting from the USB stick: %v", err)
		}
		m.startStick()
	}
	names := make([]string, 0, len(m.enabled))
	for name, on := range m.enabled {
		if on {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, slice := range []string{system.PlatformSlice, system.AccountsSlice} {
		m.startUnit(slice)
	}
	for _, name := range names {
		m.startUnit(name)
	}
	m.bootInstances(now)
}

// newestKernel is the newest kernel in /boot. The caller holds m.mu.
func (m *Machine) newestKernel() string {
	newest := ""
	for p := range m.files {
		if release, ok := strings.CutPrefix(p, "/boot/vmlinuz-"); ok && compareVersions(release, newest) > 0 {
			newest = release
		}
	}
	return newest
}

// compareVersions compares dotted version numbers, as kernel releases use.
func compareVersions(a, b string) int {
	pa, pb := strings.FieldsFunc(a, notDigit), strings.FieldsFunc(b, notDigit)
	for i := 0; i < max(len(pa), len(pb)); i++ {
		var x, y int
		if i < len(pa) {
			fmt.Sscan(pa[i], &x)
		}
		if i < len(pb) {
			fmt.Sscan(pb[i], &y)
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

func notDigit(r rune) bool { return r < '0' || r > '9' }

// newestVersion is the version an upgrade would install. The caller holds
// m.mu.
func (m *Machine) newestVersion(name string) string {
	if v, ok := m.offers[name]; ok {
		return v
	}
	if release, ok := headersOf(name); ok {
		upstream, _, _ := strings.Cut(release, "+")
		return upstream + "-1"
	}
	return catalogEntry(name).version
}

// HoldPackages holds installed packages at their versions, as someone
// running apt-mark hold on the server does, so upgrades leave them alone.
func (m *Machine) HoldPackages(names ...string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, n := range names {
		if err := m.record("packages", "hold", n); err != nil {
			return err
		}
		if _, ok := m.packages[n]; !ok {
			return notFound("package " + n)
		}
		m.holds[n] = true
	}
	return nil
}

// OfferUpgrade publishes a newer version of a package on this machine's
// mirror, so update flows can be tested.
func (m *Machine) OfferUpgrade(name, version string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.offers[name] = version
	delete(m.offerOrigins, name)
	m.changed()
}

// securityOrigin is how apt names Debian's security archive as the origin
// of an upgrade.
const securityOrigin = "Debian-Security:13/stable-security"

// OfferSecurityUpgrade publishes a newer version of a package in the
// simulated security archive, as a Debian security advisory does, so the
// upgrades listed say where they come from.
func (m *Machine) OfferSecurityUpgrade(name, version string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.offers[name] = version
	if m.offerOrigins == nil {
		m.offerOrigins = map[string]string{}
	}
	m.offerOrigins[name] = securityOrigin
	m.changed()
}

func (p simPackages) AddSource(ctx context.Context, src system.AptSource) error {
	files, err := src.Render()
	if err != nil {
		return err
	}
	m := p.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("packages", "add_source", src.Name); err != nil {
		return err
	}
	for _, f := range []struct {
		path string
		data []byte
	}{{files.KeyPath, files.Key}, {files.SourcesPath, files.Sources}, {files.PrefsPath, files.Prefs}} {
		if err := m.writeFile(f.path, f.data, 0o644, system.Owner{}); err != nil {
			return err
		}
	}
	m.sources[src.Name] = src
	return nil
}

func (p simPackages) RemoveSource(ctx context.Context, name string) error {
	m := p.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("packages", "remove_source", name); err != nil {
		return err
	}
	if _, ok := m.sources[name]; !ok {
		return notFound("apt source " + name)
	}
	stem := "racksail-" + name
	delete(m.files, path.Join(system.AptSourceDir, stem+".sources"))
	delete(m.files, path.Join(system.AptKeyDir, stem+".asc"))
	delete(m.files, path.Join(system.AptPrefsDir, stem+".pref"))
	delete(m.sources, name)
	return nil
}

func (p simPackages) Sources(ctx context.Context) ([]string, error) {
	m := p.m
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.sources))
	for name := range m.sources {
		out = append(out, name)
	}
	sort.Strings(out)
	return out, nil
}

var (
	downloadsMu sync.RWMutex
	downloads   = map[string]func() []byte{}
)

// RegisterDownload makes url downloadable on every simulated machine, so a
// module's vendor archives, signatures and checksum lists can be installed
// and verified for real.
func RegisterDownload(url string, data []byte) {
	data = slices.Clone(data)
	RegisterDownloadFunc(url, func() []byte { return data })
}

// RegisterDownloadFunc is RegisterDownload for contents made the first time
// a simulated machine downloads them, such as an image to install from:
// modules register downloads in every process the binary starts, and only
// a simulated server downloads them.
func RegisterDownloadFunc(url string, data func() []byte) {
	downloadsMu.Lock()
	defer downloadsMu.Unlock()
	downloads[url] = sync.OnceValue(data)
}

// SetDownload makes url downloadable on this machine only, taking
// precedence over RegisterDownload.
func (m *Machine) SetDownload(url string, data []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.downloads == nil {
		m.downloads = map[string][]byte{}
	}
	m.downloads[url] = slices.Clone(data)
}

// download returns the simulated contents of url. The caller holds m.mu.
func (m *Machine) download(url string) ([]byte, bool) {
	if data, ok := m.downloads[url]; ok {
		return data, true
	}
	downloadsMu.RLock()
	defer downloadsMu.RUnlock()
	data, ok := downloads[url]
	if !ok {
		return nil, false
	}
	return data(), true
}

// mkdirParents creates the missing directories above p. The caller holds
// m.mu.
func (m *Machine) mkdirParents(p string) error {
	var missing []string
	for dir := path.Dir(p); ; dir = path.Dir(dir) {
		if _, ok := m.files[dir]; ok {
			break
		}
		missing = append(missing, dir)
	}
	for i := len(missing) - 1; i >= 0; i-- {
		if err := m.mkdir(missing[i], 0o755, system.Owner{}); err != nil {
			return err
		}
	}
	return nil
}

// Fetch returns the simulated contents of a URL, as RegisterDownload and
// SetDownload give them. A simulated server has no network, so any other
// URL isn't found.
func (p simPackages) Fetch(ctx context.Context, url string) (io.ReadCloser, error) {
	if err := system.CheckFetchURL(url); err != nil {
		return nil, err
	}
	m := p.m
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	if err := m.record("packages", "fetch", url); err != nil {
		return nil, err
	}
	data, ok := m.download(url)
	if !ok {
		return nil, fmt.Errorf("downloading %s: %w", url, system.ErrNotFound)
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

// FetchSize implements system.FetchSizer: the size of what Fetch returns.
func (p simPackages) FetchSize(ctx context.Context, url string) (int64, error) {
	if err := system.CheckFetchURL(url); err != nil {
		return 0, err
	}
	m := p.m
	if err := m.lock(ctx); err != nil {
		return 0, err
	}
	defer m.mu.Unlock()
	if err := m.record("packages", "fetch_size", url); err != nil {
		return 0, err
	}
	data, ok := m.download(url)
	if !ok {
		return 0, fmt.Errorf("asking about %s: %w", url, system.ErrNotFound)
	}
	return int64(len(data)), nil
}

// archiveFile writes the file of an installed one-file download that has
// none, empty, as for a download the simulation has no contents for.
func (m *Machine) archiveFile(a system.Archive) error {
	if a.Format != system.FormatFile && a.Format != system.FormatFileBzip2 {
		return nil
	}
	name := path.Join(a.Dest, a.FileName())
	if _, ok := m.files[name]; ok {
		return nil
	}
	return m.writeFile(name, nil, a.FileMode(), system.Owner{})
}

// InstallArchive downloads a vendor archive. Archives whose URL has
// simulated contents (RegisterDownload) are verified and unpacked exactly
// as on a real server; any other archive is taken as verified and becomes
// an empty versioned directory, since a simulated server has no network,
// with an empty file for a one-file download, so what looks for the
// program finds it.
func (p simPackages) InstallArchive(ctx context.Context, a system.Archive) error {
	if err := a.Validate(); err != nil {
		return err
	}
	m := p.m
	m.delay(ctx, opArchive, time.Duration(a.Size/(50<<20))*time.Second)
	if err := m.lock(ctx); err != nil {
		return err
	}
	if err := m.record("packages", "install_archive", a.Dest); err != nil {
		m.mu.Unlock()
		return err
	}
	if _, ok := m.files[a.Dest]; ok {
		m.mu.Unlock()
		return nil
	}
	if err := m.mkdirParents(a.Dest); err != nil {
		m.mu.Unlock()
		return err
	}
	data, simulated := m.download(a.URL)
	if !simulated {
		defer m.mu.Unlock()
		if err := m.mkdir(a.Dest, 0o755, system.Owner{}); err != nil {
			return err
		}
		m.archives[a.Dest] = a
		if err := m.archiveFile(a); err != nil {
			return err
		}
		marker := fmt.Sprintf("url=%s\nsha256=%s\n", a.URL, a.SHA256)
		return m.writeFile(path.Join(a.Dest, ".racksail-archive"), []byte(marker), 0o644, system.Owner{})
	}
	var signature, checksums []byte
	var missing []string
	if s := a.Signature; s != nil {
		var ok bool
		if signature, ok = m.download(s.URL); !ok {
			missing = append(missing, s.URL)
		}
		if s.Checksums != "" {
			if checksums, ok = m.download(s.Checksums); !ok {
				missing = append(missing, s.Checksums)
			}
		}
	}
	parent := path.Dir(a.Dest)
	archiveName := system.TreeTempPrefix + "download-" + path.Base(a.Dest)
	stagingName := system.TreeTempPrefix + "unpack-" + path.Base(a.Dest)
	m.mu.Unlock()

	if len(missing) > 0 {
		return fmt.Errorf("downloading %s: %w", strings.Join(missing, ", "), system.ErrNotFound)
	}
	if int64(len(data)) > a.Size {
		return fmt.Errorf("%s is larger than the expected %d bytes: %w", a.URL, a.Size, system.ErrTooLarge)
	}
	sum := sha256.Sum256(data)
	open := func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil }
	if err := a.Verify(hex.EncodeToString(sum[:]), open, signature, checksums); err != nil {
		return err
	}
	if a.Format == system.FormatFile || a.Format == system.FormatFileBzip2 {
		var file bytes.Buffer
		if _, err := a.CopyFile(&file, bytes.NewReader(data)); err != nil {
			return err
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		if err := m.mkdir(a.Dest, 0o755, system.Owner{}); err != nil {
			return err
		}
		m.archives[a.Dest] = a
		return m.writeFile(path.Join(a.Dest, a.FileName()), file.Bytes(), a.FileMode(), system.Owner{})
	}
	if a.Format == "tar.xz" {
		return fmt.Errorf("simulated downloads can't be xz archives; register a tar.gz, tar.zst or zip: %w", system.ErrInvalid)
	}
	t, err := simFiles{m}.OpenTree(ctx, parent)
	if err != nil {
		return err
	}
	defer t.Close()
	defer t.Remove(archiveName)
	if _, err := t.Create(archiveName, bytes.NewReader(data), 0o600, system.Owner{}); err != nil {
		return err
	}
	if _, err := system.Unpack(ctx, t, system.UnpackSpec{
		Archive: archiveName, Dest: stagingName, Format: system.ArchiveFormat(a.Format), StripComponents: a.StripComponents,
	}); err != nil {
		simFiles{m}.RemoveAll(ctx, path.Join(parent, stagingName))
		return fmt.Errorf("unpacking %s: %w", a.URL, err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	staging := path.Join(parent, stagingName)
	m.files[staging].mode = fs.ModeDir | 0o755
	for p, n := range m.files {
		if isUnder(p, staging) {
			delete(m.files, p)
			m.files[a.Dest+p[len(staging):]] = n
		}
	}
	m.archives[a.Dest] = a
	return nil
}
