package web

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Where a site's things are on the server. Its files are in its account's
// directory, its generated configuration in Racksail's, which the account
// can't write, and its sockets under /run: the one the edge connects to in
// /run/racksail/sites, which systemd holds, and the application's own in a
// runtime directory of the site's.

const (
	// generatedDir holds the configuration rendered for sites.
	generatedDir = system.GeneratedDir + "/web"
	// edgeSocketDir is where systemd holds the sockets the edge reaches
	// sites through.
	edgeSocketDir = system.RunDir + "/sites"
	// buildsDir holds the builder's bundles, by recipe hash.
	buildsDir = system.RuntimesDir + "/builds"
	// edgeUser is the edge's own user, which reads static files.
	edgeUser = "racksail-edge"
	// edgeGroup may connect to the sockets of sites.
	edgeGroup = "racksail-edge"
	// spoolDir is the system's spool, which sites' sandboxes hide.
	spoolDir = "/var/spool"
)

// siteDirOf is a site's directory.
func siteDirOf(account, name string) string {
	return path.Join(system.AccountDir(account), "sites", name)
}

// unitBase names a site's units: racksail-site-<account>-<name>.
func unitBase(account, name string) string { return "racksail-site-" + account + "-" + name }

// baseOfDir names the units of the site or the preview a directory is of.
func baseOfDir(dir string) string {
	parts := strings.Split(strings.TrimPrefix(dir, system.AccountsDir+"/"), "/")
	switch {
	case len(parts) == 3:
		return unitBase(parts[0], parts[2])
	case len(parts) == 5:
		return previewUnitBase(unitBase(parts[0], parts[2]), parts[4])
	}
	return ""
}

// previewUnitBase names the units of a site's preview.
func previewUnitBase(site, slug string) string { return site + "-pv-" + slug }

// unitRole is what a unit of a site or a preview does.
type unitRole int

const (
	// roleWeb answers visitors: a copy of the web process, PHP, or an
	// account's Apache.
	roleWeb unitRole = iota
	// roleProxy wakes what answers visitors.
	roleProxy
	roleWorker
	roleJob
)

// roleOf says what a unit is for whose site or preview names its units
// base. Only what comes after that counts, since a site can be called
// job-board and a branch fix-worker-crash.
func roleOf(base, unit string) unitRole {
	name, _, _ := strings.Cut(strings.TrimPrefix(unit, base), ".")
	switch {
	case strings.HasPrefix(name, "-job-"):
		return roleJob
	case strings.HasPrefix(name, "-worker-"):
		return roleWorker
	case strings.HasSuffix(name, "-proxy"):
		return roleProxy
	}
	return roleWeb
}

// stem is a site's name within the server, which its sockets and runtime
// directory take.
func stem(account, name string) string { return account + "-" + name }

// configDirOf is where a site's generated configuration goes.
func configDirOf(id store.ID) string { return path.Join(generatedDir, string(id)) }

// apacheBase names an account's Apache units.
func apacheBase(account string) string { return "racksail-apache-" + account }

// previewSlug turns a branch into a name units and hosts can carry.
func previewSlug(branch string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(branch) {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		case !dash && b.Len() > 0:
			b.WriteByte('-')
			dash = true
		}
	}
	s := strings.TrimRight(b.String(), "-")
	if len(s) > 20 {
		s = strings.TrimRight(s[:20], "-")
	}
	if s == "" {
		s = "branch"
	}
	// Different branches can come out the same, so a hash of the branch
	// keeps them apart.
	sum := sha256.Sum256([]byte(branch))
	return s + "-" + hex.EncodeToString(sum[:])[:6]
}

// verificationToken is what proves control of a domain for a site: a TXT
// record at _racksail-verification.<domain> or a file the edge serves.
func verificationToken(site store.ID, domain string) string {
	sum := sha256.Sum256([]byte("racksail-verification:" + string(site) + ":" + domain))
	return "racksail-verification=" + hex.EncodeToString(sum[:16])
}

// verificationPath is where the edge serves a domain's token.
func verificationPath(token string) string {
	return "/.well-known/racksail-verification/" + strings.TrimPrefix(token, "racksail-verification=")
}

// verificationRecord is where the TXT record goes.
func verificationRecord(domain string) string { return "_racksail-verification." + domain }

var hostLabel = lazyregexp.New(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// shortID is the end of a resource's ID, for names that must be short.
func shortID(id store.ID) string {
	s := strings.ToLower(string(id))
	if i := strings.LastIndexByte(s, '_'); i >= 0 {
		s = s[i+1:]
	}
	if len(s) > 8 {
		s = s[len(s)-8:]
	}
	return s
}

// temporaryHost is a site's address before any domain points here: a name
// under the server's own when it has a fully qualified one, otherwise one
// that resolves to its address through sslip.io, otherwise one under
// localhost, which browsers send to this machine.
func temporaryHost(label, fqdn, address string) string {
	if !hostLabel.MatchString(label) {
		sum := sha256.Sum256([]byte(label))
		label = "site-" + hex.EncodeToString(sum[:])[:8]
	}
	if parent, ok := serverDomain(fqdn); ok {
		return label + "." + parent
	}
	if address != "" {
		return label + "." + strings.NewReplacer(".", "-", ":", "-").Replace(address) + ".sslip.io"
	}
	return label + ".localhost"
}

// serverDomain is the server's fully qualified name, which temporary
// addresses are made under, when it has one the world can know it by.
func serverDomain(fqdn string) (string, bool) {
	if !strings.Contains(fqdn, ".") || strings.HasSuffix(fqdn, ".localdomain") || strings.HasSuffix(fqdn, ".local") {
		return "", false
	}
	return strings.ToLower(strings.TrimSuffix(fqdn, ".")), true
}

// releaseDir is a release's directory.
func releaseDir(siteDir, release string) string { return path.Join(siteDir, "releases", release) }

// releaseNumber is a release's number, from its ID.
func releaseNumber(id string) int {
	var n int
	if _, err := fmt.Sscanf(id, "r%d", &n); err != nil {
		return 0
	}
	return n
}

// cleanRelative cleans a path within a site's files, refusing one that
// leaves them.
func cleanRelative(p string) (string, error) {
	if p == "" || p == "." {
		return "", nil
	}
	if strings.ContainsAny(p, "\x00\\") || path.IsAbs(p) {
		return "", fmt.Errorf("%q must be a path within the site's files", p)
	}
	clean := path.Clean(p)
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("%q leaves the site's files", p)
	}
	return clean, nil
}
