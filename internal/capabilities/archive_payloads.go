package capabilities

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/crypto/ssh"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// What every typed field of an archive item may hold. The same shapes are
// in spec/schemas/archive.schema.json, which a test holds to them; the
// checks here go further where a schema can't, such as an item's volumes
// naming its own data.

// A plan's limits are by the name of the hosting.usage meter they cap,
// such as web.sites (meterPattern).
var (
	// featurePattern is what a plan turns on, such as hosting.shell.
	featurePattern = lazyregexp.New(`^[a-z][a-z0-9_-]*(\.[a-z][a-z0-9_-]*)*$`)
	// enginePattern names a database engine, such as mariadb.
	enginePattern = lazyregexp.New(`^[a-z][a-z0-9-]{0,31}$`)
	// versionPattern is a version, such as 8.2 or 11.4.3-1.
	versionPattern = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9.+_~-]{0,63}$`)
	// charsetPattern is a database's character set, such as utf8mb4.
	charsetPattern = lazyregexp.New(`^[A-Za-z0-9_-]{1,64}$`)
	// Database and database user names go to the engine's own programs,
	// so they never start with a dash.
	databaseNamePattern = lazyregexp.New(`^[A-Za-z0-9_][A-Za-z0-9_$-]{0,63}$`)
	databaseUserPattern = lazyregexp.New(`^[A-Za-z0-9_][A-Za-z0-9_.$-]{0,79}$`)
	// databaseHostPattern is where a user may connect from, as engines
	// write it: an address, a name, a network or a pattern with %.
	databaseHostPattern = lazyregexp.New(`^[A-Za-z0-9_.:%/*-]{1,255}$`)
	// privilegePattern is a privilege as engines name it, such as SELECT,
	// ALL PRIVILEGES or CREATE TEMPORARY TABLES.
	privilegePattern = lazyregexp.New(`^[A-Za-z][A-Za-z ]{0,63}$`)
	// schedulePattern is a schedule: five crontab fields, a shortcut such
	// as @daily, or a systemd calendar event.
	schedulePattern = lazyregexp.New(`^[A-Za-z0-9 @*/,.:~_+-]{1,128}$`)
	// sftpUserPattern is a user who reaches files, as panels name them,
	// such as acme-designer or designer@example.com.
	sftpUserPattern = lazyregexp.New(`^[A-Za-z0-9_][A-Za-z0-9_.@+-]{0,127}$`)
	// shareUserPattern is a user of file shares.
	shareUserPattern = lazyregexp.New(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,31}$`)
	// shareNamePattern is a share's name, which smb.conf writes as a
	// section's name and NFS as a path.
	shareNamePattern = lazyregexp.New(`^[A-Za-z0-9_]([A-Za-z0-9 _.+-]{0,78}[A-Za-z0-9_.+-])?$`)
	// appNamePattern is a container's name.
	appNamePattern = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
	// imagePattern is a container image reference: an optional registry
	// with its port, the repository, and a tag or a digest.
	imagePattern = lazyregexp.New(`^[a-z0-9]([a-z0-9._-]*[a-z0-9])?(:[0-9]{1,5})?(/[a-z0-9]([a-z0-9._-]*[a-z0-9])?)*(:[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?(@sha256:[0-9a-f]{64})?$`)
	// envNamePattern is an environment variable's name. Engines pass on more
	// than a shell can set, such as discovery.type.
	envNamePattern = lazyregexp.New(`^[A-Za-z_][A-Za-z0-9_.-]{0,255}$`)
	// networkNamePattern is a container network's name.
	networkNamePattern = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
)

// Limits of items' lists and texts.
const (
	maxPlanEntries   = 128
	maxFeature       = 100
	maxZoneRecords   = 100_000
	maxCertHosts     = 100
	maxDatabaseHosts = 100
	maxGrants        = 1000
	maxPrivileges    = 64
	maxDestinations  = 1000
	maxSubject       = 255
	maxBody          = 64 << 10
	maxAliases       = 100
	maxSiteDatabases = 50
	maxRoot          = 1024
	maxCommand       = 4096
	maxSSHKeys       = 100
	maxSSHKey        = 16 << 10
	maxShareUsers    = 1000
	maxPorts         = 256
	maxVolumes       = 256
	maxEnv           = 512
	maxEnvValue      = 32 << 10
	maxVMName        = 128
	maxVMCPUs        = 1024
	maxVMMemoryMB    = 16 << 20
	maxVMDisks       = 64
	maxVMNetworks    = 32
	maxDefinition    = 1 << 20
	maxDNSTTL        = 1<<31 - 1
	maxCheckName     = 80
	maxCheckTarget   = 2048
	maxCheckExpect   = 253
	maxCheckText     = 256
	maxNote          = 4096
	maxRuleEvents    = 20
	maxIgnored       = 50
)

// cleanRelative reports whether p is a clean path relative to the item's
// own files, or empty for all of them.
func cleanRelative(p string, max int) bool {
	clean, err := CleanRelativePath(p)
	return err == nil && clean == p && len(p) <= max && textOf(p, max)
}

// Validate checks a plan: its name, its limits by meter and what it turns
// on.
func (p *PlanItem) Validate() error {
	switch {
	case !lineOf(p.Name, maxName):
		return fmt.Errorf("the plan needs a name of one line, up to %d characters", maxName)
	case len(p.Limits) > maxPlanEntries || len(p.Features) > maxPlanEntries:
		return fmt.Errorf("the plan %s has more than %d limits or features", p.Name, maxPlanEntries)
	}
	for meter, v := range p.Limits {
		if !meterPattern.MatchString(meter) || len(meter) > 64 || v < 0 {
			return fmt.Errorf("the plan %s limits %q to %d: limits are by a meter's name, such as web.sites, and can't be negative", p.Name, meter, v)
		}
	}
	for _, f := range p.Features {
		if !featurePattern.MatchString(f) || len(f) > maxFeature {
			return fmt.Errorf("the plan %s turns on %q, which isn't the name of a feature", p.Name, f)
		}
	}
	return nil
}

// Validate checks a zone: its name, its default TTL, and records that are
// valid, in the zone and kept for nothing, since only the server that
// imports them knows what it keeps records for.
func (z *DNSZoneItem) Validate() error {
	switch {
	case !ValidDNSName(z.Name) || strings.HasPrefix(z.Name, "*."):
		return fmt.Errorf("%q isn't a zone's name", z.Name)
	case z.TTL > maxDNSTTL:
		return fmt.Errorf("the zone %s has a default TTL of %d seconds, more than DNS allows", z.Name, z.TTL)
	case len(z.Records) > maxZoneRecords:
		return fmt.Errorf("the zone %s has more than %d records", z.Name, maxZoneRecords)
	}
	for _, r := range z.Records {
		switch err := r.Validate(); {
		case err != nil:
			return fmt.Errorf("the zone %s: %w", z.Name, err)
		case r.Name != z.Name && !strings.HasSuffix(r.Name, "."+z.Name):
			return fmt.Errorf("the zone %s has a record of %s, which isn't in it", z.Name, r.Name)
		case r.Owner != "":
			return fmt.Errorf("the zone %s has a record of %s kept for %s, which only the server that keeps it knows", z.Name, r.Name, r.Owner)
		case r.TTL > maxDNSTTL:
			return fmt.Errorf("the record of %s has a TTL of %d seconds, more than DNS allows", r.Name, r.TTL)
		}
	}
	return nil
}

// Validate checks that a certificate is for names or addresses, each
// once.
func (c *CertificateItem) Validate() error {
	if len(c.Hosts) == 0 || len(c.Hosts) > maxCertHosts {
		return fmt.Errorf("a certificate is for 1 to %d names", maxCertHosts)
	}
	seen := map[string]bool{}
	for _, h := range c.Hosts {
		if _, err := netip.ParseAddr(h); err != nil && !ValidDNSName(h) {
			return fmt.Errorf("the certificate is for %q, which isn't a name or an address", h)
		}
		if seen[h] {
			return fmt.Errorf("the certificate is for %s twice", h)
		}
		seen[h] = true
	}
	return nil
}

// Validate checks a database's engine, version, name and character set.
func (d *DatabaseItem) Validate() error {
	switch {
	case !enginePattern.MatchString(d.Engine):
		return fmt.Errorf("the database %s is of the engine %q, which isn't an engine's name such as mariadb", d.Name, d.Engine)
	case d.Version != "" && !versionPattern.MatchString(d.Version):
		return fmt.Errorf("the database %s ran on the version %q, which isn't a version", d.Name, d.Version)
	case !databaseNamePattern.MatchString(d.Name):
		return fmt.Errorf("%q isn't a database's name: use letters, digits, _, $ and -, starting with a letter, digit or _, up to 64", d.Name)
	case d.Charset != "" && !charsetPattern.MatchString(d.Charset):
		return fmt.Errorf("the database %s has the character set %q", d.Name, d.Charset)
	}
	return nil
}

// Validate checks a database user's engine, name, the hosts it may connect
// from, and its grants.
func (u *DatabaseUserItem) Validate() error {
	switch {
	case !enginePattern.MatchString(u.Engine):
		return fmt.Errorf("the database user %s is of the engine %q, which isn't an engine's name such as mariadb", u.Username, u.Engine)
	case !databaseUserPattern.MatchString(u.Username):
		return fmt.Errorf("%q isn't a database user's name: use letters, digits, _, ., $ and -, starting with a letter, digit or _, up to 80", u.Username)
	case len(u.Hosts) > maxDatabaseHosts:
		return fmt.Errorf("the database user %s may connect from more than %d places", u.Username, maxDatabaseHosts)
	case len(u.Grants) > maxGrants:
		return fmt.Errorf("the database user %s has more than %d grants", u.Username, maxGrants)
	}
	for _, h := range u.Hosts {
		if !databaseHostPattern.MatchString(h) {
			return fmt.Errorf("the database user %s may connect from %q, which isn't an address, a name or a pattern", u.Username, h)
		}
	}
	for _, g := range u.Grants {
		if !ValidItemKey(g.Database) {
			return fmt.Errorf("the database user %s has a grant on %q, which isn't an item's key", u.Username, g.Database)
		}
		if len(g.Privileges) == 0 || len(g.Privileges) > maxPrivileges {
			return fmt.Errorf("the database user %s has a grant on %s with 0 or more than %d privileges", u.Username, g.Database, maxPrivileges)
		}
		for _, p := range g.Privileges {
			if !privilegePattern.MatchString(p) {
				return fmt.Errorf("the database user %s has the privilege %q, which isn't one an engine names", u.Username, p)
			}
		}
	}
	return nil
}

// Validate checks a mail domain and where its catch-all goes.
func (d *MailDomainItem) Validate() error {
	switch {
	case !validDomain(d.Domain):
		return fmt.Errorf("%q isn't a domain that receives mail", d.Domain)
	case d.CatchAll != "" && !ValidEmail(d.CatchAll):
		return fmt.Errorf("the mail domain %s sends what nobody receives to %q, which isn't an email address", d.Domain, d.CatchAll)
	}
	return nil
}

// Validate checks a mailbox's address, its owner's name and its quota.
func (m *MailboxItem) Validate() error {
	switch {
	case !ValidEmail(m.Address):
		return fmt.Errorf("%q isn't a mailbox's address", m.Address)
	case !textOf(m.Name, maxName):
		return fmt.Errorf("the mailbox %s has an owner's name that isn't one line of up to %d characters", m.Address, maxName)
	case m.QuotaBytes < 0:
		return fmt.Errorf("the mailbox %s has a negative quota", m.Address)
	}
	return nil
}

// Validate checks an alias's address and that it goes on to email
// addresses only, never to a program.
func (a *MailAliasItem) Validate() error {
	if !ValidEmail(a.Address) {
		return fmt.Errorf("%q isn't an alias's address", a.Address)
	}
	if len(a.Destinations) == 0 || len(a.Destinations) > maxDestinations {
		return fmt.Errorf("the alias %s goes on to 0 or more than %d addresses", a.Address, maxDestinations)
	}
	for _, d := range a.Destinations {
		if !ValidEmail(d) {
			return fmt.Errorf("the alias %s goes on to %q, which isn't an email address", a.Address, d)
		}
	}
	return nil
}

// Validate checks an automatic reply: its address, a subject of one line,
// since it becomes a header, its text and its dates.
func (a *AutoresponderItem) Validate() error {
	switch {
	case !ValidEmail(a.Address):
		return fmt.Errorf("%q isn't the address of an automatic reply", a.Address)
	case !textOf(a.Subject, maxSubject):
		return fmt.Errorf("the automatic reply of %s has a subject that isn't one line of up to %d characters", a.Address, maxSubject)
	case !proseOf(a.Body, maxBody):
		return fmt.Errorf("the automatic reply of %s has a text of more than 64 KiB, or with control characters", a.Address)
	case !a.Start.IsZero() && !a.End.IsZero() && a.End.Before(a.Start):
		return fmt.Errorf("the automatic reply of %s stops before it starts", a.Address)
	}
	return nil
}

// SiteRuntimes are what runs an imported site.
var SiteRuntimes = []string{"static", "php", "node", "python", "ruby"}

// Validate checks a site's names, document root, runtime and the keys of
// the items it uses.
func (s *SiteItem) Validate() error {
	name := cmp.Or(s.Domain, "without a domain")
	switch {
	case s.Domain != "" && !ValidDNSName(s.Domain):
		return fmt.Errorf("%q isn't a site's domain", s.Domain)
	case s.Domain == "" && len(s.Aliases) > 0:
		return fmt.Errorf("the site %s answers on other names", name)
	case len(s.Aliases) > maxAliases:
		return fmt.Errorf("the site %s answers on more than %d other names", name, maxAliases)
	case !cleanRelative(s.Root, maxRoot):
		return fmt.Errorf("the site %s has the document root %q, which isn't a clean path within its files", name, s.Root)
	case !slices.Contains(SiteRuntimes, s.Runtime):
		return fmt.Errorf("the site %s runs on %q; sites run on %s", name, s.Runtime, strings.Join(SiteRuntimes, ", "))
	case s.RuntimeVersion != "" && !versionPattern.MatchString(s.RuntimeVersion):
		return fmt.Errorf("the site %s runs on the version %q, which isn't a version", name, s.RuntimeVersion)
	case len(s.Databases) > maxSiteDatabases:
		return fmt.Errorf("the site %s uses more than %d databases", name, maxSiteDatabases)
	case s.Certificate != "" && !ValidItemKey(s.Certificate):
		return fmt.Errorf("the site %s uses the certificate %q, which isn't an item's key", name, s.Certificate)
	}
	seen := map[string]bool{s.Domain: true}
	for _, a := range s.Aliases {
		if !ValidDNSName(a) || seen[a] {
			return fmt.Errorf("the site %s answers on %q, which isn't a name of its own", name, a)
		}
		seen[a] = true
	}
	for _, d := range s.Databases {
		if !ValidItemKey(d) {
			return fmt.Errorf("the site %s uses the database %q, which isn't an item's key", name, d)
		}
	}
	return nil
}

// Validate checks a scheduled job: a schedule, a command of one line,
// which runs as the account's user in its sandbox, and its site's key.
func (j *CronJobItem) Validate() error {
	switch {
	case !schedulePattern.MatchString(j.Schedule):
		return fmt.Errorf("%q isn't a schedule: use five crontab fields, a shortcut such as @daily, or a calendar event", j.Schedule)
	case !lineOf(j.Command, maxCommand):
		return fmt.Errorf("the job at %s needs a command of one line, up to %d characters", j.Schedule, maxCommand)
	case j.Site != "" && !ValidItemKey(j.Site):
		return fmt.Errorf("the job at %s belongs to %q, which isn't an item's key", j.Schedule, j.Site)
	}
	return nil
}

// Validate checks a user who reaches files: its name, its directory within
// the account's, and SSH public keys that are one key each, without
// options.
func (u *SFTPUserItem) Validate() error {
	switch {
	case !sftpUserPattern.MatchString(u.Username):
		return fmt.Errorf("%q isn't a user's name: use letters, digits, _, ., @, + and -, starting with a letter, digit or _", u.Username)
	case !cleanRelative(u.Home, maxRoot):
		return fmt.Errorf("the user %s is kept to %q, which isn't a clean path within the account's files", u.Username, u.Home)
	case len(u.SSHKeys) > maxSSHKeys:
		return fmt.Errorf("the user %s has more than %d SSH keys", u.Username, maxSSHKeys)
	}
	for _, k := range u.SSHKeys {
		if err := checkPublicKey(k); err != nil {
			return fmt.Errorf("the user %s: %w", u.Username, err)
		}
	}
	return nil
}

// checkPublicKey checks an SSH public key as an authorized_keys line has
// it: one key, without the options that would decide what it may do.
func checkPublicKey(line string) error {
	if len(line) > maxSSHKey || strings.ContainsAny(line, "\r\n\x00") {
		return errors.New("an SSH key is one line")
	}
	_, _, options, rest, err := ssh.ParseAuthorizedKey([]byte(line))
	switch {
	case err != nil:
		return errors.New("an SSH key isn't one")
	case len(options) > 0:
		return errors.New("an SSH key has options in front of it")
	case strings.TrimSpace(string(rest)) != "":
		return errors.New("an SSH key is followed by another")
	}
	return nil
}

// Validate checks a share user's name.
func (u *ShareUserItem) Validate() error {
	if !shareUserPattern.MatchString(u.Username) {
		return fmt.Errorf("%q isn't a share user's name: use letters, digits, _, . and -, starting with a letter, digit or _, up to 32", u.Username)
	}
	return nil
}

// Validate checks a share group's name and its members' keys.
func (g *ShareGroupItem) Validate() error {
	if !shareUserPattern.MatchString(g.Name) {
		return fmt.Errorf("%q isn't a share group's name: use letters, digits, _, . and -, starting with a letter, digit or _, up to 32", g.Name)
	}
	if len(g.Members) > maxShareUsers {
		return fmt.Errorf("the share group %s has more than %d members", g.Name, maxShareUsers)
	}
	for i, m := range g.Members {
		if !ValidItemKey(m) || slices.Contains(g.Members[:i], m) {
			return fmt.Errorf("the share group %s has the member %q, which isn't an item's key or is listed twice", g.Name, m)
		}
	}
	return nil
}

// ShareProtocols are how a share is shared.
var ShareProtocols = []string{"smb", "nfs", "webdav"}

// Validate checks a share's name, its protocols and who may reach it.
func (s *ShareItem) Validate() error {
	if !shareNamePattern.MatchString(s.Name) {
		return fmt.Errorf("%q isn't a share's name: use letters, digits, spaces, _, ., + and -, up to 80", s.Name)
	}
	for i, p := range s.Protocols {
		if !slices.Contains(ShareProtocols, p) || slices.Contains(s.Protocols[:i], p) {
			return fmt.Errorf("the share %s is shared over %q; shares use smb, nfs and webdav, each once", s.Name, p)
		}
	}
	if len(s.Users) > maxShareUsers {
		return fmt.Errorf("the share %s has more than %d users", s.Name, maxShareUsers)
	}
	for user, access := range s.Users {
		if !ValidItemKey(user) || access != "read" && access != "write" {
			return fmt.Errorf("the share %s gives %q the access %q: users are by their item's key, with read or write", s.Name, user, access)
		}
	}
	if len(s.Groups) > maxShareUsers {
		return fmt.Errorf("the share %s has more than %d groups", s.Name, maxShareUsers)
	}
	for group, access := range s.Groups {
		if !ValidItemKey(group) || access != "read" && access != "write" {
			return fmt.Errorf("the share %s gives %q the access %q: groups are by their item's key, with read or write", s.Name, group, access)
		}
	}
	return nil
}

// ValidImage reports whether ref names a container image as an app's item
// does.
func ValidImage(ref string) bool { return len(ref) <= 512 && imagePattern.MatchString(ref) }

// validate checks a container app against the item it is the typed field
// of: its name, image, ports, the data and shares it mounts, its
// environment and network.
func (a *AppItem) validate(it ArchiveItem) error {
	switch {
	case !appNamePattern.MatchString(a.Name):
		return fmt.Errorf("%q isn't an app's name: use letters, digits, _, . and -, starting with a letter or digit", a.Name)
	case a.Image != "" && !ValidImage(a.Image):
		return fmt.Errorf("the app %s runs %q, which isn't a container image", a.Name, a.Image)
	case len(a.Ports) > maxPorts || len(a.Volumes) > maxVolumes || len(a.Env) > maxEnv:
		return fmt.Errorf("the app %s has more than %d ports, %d volumes or %d variables", a.Name, maxPorts, maxVolumes, maxEnv)
	case a.Network != "" && !networkNamePattern.MatchString(a.Network):
		return fmt.Errorf("the app %s attaches to %q, which isn't a network's name", a.Name, a.Network)
	case !proseOf(a.Template, maxDefinition):
		return fmt.Errorf("the app %s has a template of more than 1 MiB, or with control characters", a.Name)
	}
	published := map[string]bool{}
	for _, p := range a.Ports {
		protocol := p.Protocol
		if protocol == "" {
			protocol = "tcp"
		}
		switch {
		case p.Container == 0:
			return fmt.Errorf("the app %s publishes a port without its port in the container", a.Name)
		case protocol != "tcp" && protocol != "udp":
			return fmt.Errorf("the app %s publishes a port over %q; ports are tcp or udp", a.Name, p.Protocol)
		case p.Host != 0 && published[fmt.Sprint(p.Host, protocol)]:
			return fmt.Errorf("the app %s publishes %d/%s twice", a.Name, p.Host, protocol)
		}
		published[fmt.Sprint(p.Host, protocol)] = p.Host != 0
	}
	for _, v := range a.Volumes {
		switch {
		case (v.Data == "") == (v.Share == ""):
			return fmt.Errorf("the app %s mounts at %s either some of its data or a share", a.Name, v.Path)
		case v.Share != "" && !ValidItemKey(v.Share):
			return fmt.Errorf("the app %s mounts the share %q, which isn't an item's key", a.Name, v.Share)
		case v.Folder != "" && (v.Share == "" || !cleanRelative(v.Folder, maxRoot)):
			return fmt.Errorf("the app %s mounts the folder %q at %s, which isn't a clean path in a share", a.Name, v.Folder, v.Path)
		case !path.IsAbs(v.Path) || path.Clean(v.Path) != v.Path || v.Path == "/" || !textOf(v.Path, maxRoot):
			return fmt.Errorf("the app %s mounts at %q, which isn't a clean absolute path in the container", a.Name, v.Path)
		}
		if v.Data != "" {
			if _, ok := it.DataNamed(v.Data); !ok {
				return fmt.Errorf("the app %s mounts its data %q, which the item doesn't have", a.Name, v.Data)
			}
		}
	}
	for name, value := range a.Env {
		if !envNamePattern.MatchString(name) || !proseOf(value, maxEnvValue) {
			return fmt.Errorf("the app %s has the variable %q, whose name or value can't be passed to a container", a.Name, name)
		}
	}
	return nil
}

// VMFirmwares, VMBuses and VMNetworks are what a virtual machine boots
// with, how its disks are attached and how its network cards reach the
// network.
var (
	VMFirmwares = []string{"bios", "uefi"}
	VMBuses     = []string{"virtio", "sata", "scsi"}
	VMNetworks  = []string{"lan", "nat", "isolated"}
)

// validate checks a virtual machine against the item it is the typed field
// of: its name, size, firmware, disks that are its own disk images, its
// networks and its definition.
func (v *VMItem) validate(it ArchiveItem) error {
	switch {
	case !lineOf(v.Name, maxVMName):
		return fmt.Errorf("a virtual machine needs a name of one line, up to %d characters", maxVMName)
	case v.CPUs < 1 || v.CPUs > maxVMCPUs:
		return fmt.Errorf("the virtual machine %s has %d virtual CPUs", v.Name, v.CPUs)
	case v.MemoryMB < 1 || v.MemoryMB > maxVMMemoryMB:
		return fmt.Errorf("the virtual machine %s has %d MB of memory", v.Name, v.MemoryMB)
	case v.Container:
		return v.validateContainer(it)
	case !slices.Contains(VMFirmwares, v.Firmware):
		return fmt.Errorf("the virtual machine %s boots with %q; it boots with bios or uefi", v.Name, v.Firmware)
	case len(v.Disks) > maxVMDisks || len(v.Networks) > maxVMNetworks:
		return fmt.Errorf("the virtual machine %s has more than %d disks or %d network cards", v.Name, maxVMDisks, maxVMNetworks)
	case !proseOf(v.Definition, maxDefinition):
		return fmt.Errorf("the virtual machine %s has a definition of more than 1 MiB, or with control characters", v.Name)
	}
	seen := map[string]bool{}
	for _, d := range v.Disks {
		data, ok := it.DataNamed(d.Data)
		switch {
		case !ok || data.Type != ContentVMDisk:
			return fmt.Errorf("the virtual machine %s has the disk %q, which isn't one of the item's disk images", v.Name, d.Data)
		case seen[d.Data]:
			return fmt.Errorf("the virtual machine %s has the disk %s twice", v.Name, d.Data)
		case d.SizeBytes <= 0:
			return fmt.Errorf("the virtual machine %s has the disk %s of no size", v.Name, d.Data)
		case d.Bus != "" && !slices.Contains(VMBuses, d.Bus):
			return fmt.Errorf("the virtual machine %s attaches the disk %s over %q", v.Name, d.Data, d.Bus)
		}
		seen[d.Data] = true
	}
	return v.validateNetworks()
}

// validateContainer holds a system container to its shape: no firmware and
// no disk images, but its backup.
func (v *VMItem) validateContainer(it ArchiveItem) error {
	switch data, ok := it.DataNamed(VMContainerBackup); {
	case v.Firmware != "" || v.SecureBoot || v.TPM || len(v.Disks) > 0:
		return fmt.Errorf("the system container %s has firmware or disk images, which only virtual machines have", v.Name)
	case !ok || data.Type != ContentAppData || data.Format != FormatTar:
		return fmt.Errorf("the system container %s has no backup among its data", v.Name)
	case len(v.Networks) > maxVMNetworks || !proseOf(v.Definition, maxDefinition):
		return fmt.Errorf("the system container %s has more than %d network cards, or a definition of more than 1 MiB", v.Name, maxVMNetworks)
	}
	return v.validateNetworks()
}

func (v *VMItem) validateNetworks() error {
	for _, n := range v.Networks {
		if !slices.Contains(VMNetworks, n) {
			return fmt.Errorf("the virtual machine %s has a network card on %q; cards are on lan, nat or isolated", v.Name, n)
		}
	}
	return nil
}

// Validate checks a check: its name, a type an account's checks have, a
// target of that type's shape, what passes, and its timings within what
// the monitoring module takes.
func (c *CheckItem) Validate() error {
	switch {
	case !lineOf(c.Name, maxCheckName):
		return fmt.Errorf("the check needs a name of one line, up to %d characters", maxCheckName)
	case !slices.Contains(CheckTypes, c.Type):
		return fmt.Errorf("the check %s is of the type %q; checks are http, tcp, tls or dns", c.Name, c.Type)
	case !lineOf(c.Target, maxCheckTarget) || strings.ContainsFunc(c.Target, unicode.IsSpace):
		return fmt.Errorf("the check %s needs a target of one word, up to %d characters", c.Name, maxCheckTarget)
	case !textOf(c.Expect, maxCheckExpect) || strings.ContainsFunc(c.Expect, unicode.IsSpace):
		return fmt.Errorf("the check %s expects %q, which isn't one word of up to %d characters", c.Name, c.Expect, maxCheckExpect)
	case !textOf(c.Contains, maxCheckText):
		return fmt.Errorf("the check %s looks for text that isn't one line of up to %d characters", c.Name, maxCheckText)
	case c.Contains != "" && c.Type != "http":
		return fmt.Errorf("the check %s looks for text on a page, which only http checks read", c.Name)
	case c.IntervalSeconds < 0 || c.IntervalSeconds > 86400 || c.TimeoutSeconds < 0 || c.TimeoutSeconds > 60 ||
		c.Failures < 0 || c.Failures > 20 || c.CertificateDays < 0 || c.CertificateDays > 365:
		return fmt.Errorf("the check %s runs at most daily, waits up to a minute, counts up to 20 failures and looks up to a year ahead", c.Name)
	case c.Resource != "" && !ValidItemKey(c.Resource):
		return fmt.Errorf("the check %s watches %q, which isn't an item's key", c.Name, c.Resource)
	case !proseOf(c.Note, maxNote):
		return fmt.Errorf("the check %s has a note of more than %d bytes, or with control characters", c.Name, maxNote)
	}
	switch c.Type {
	case "http":
		u, err := url.Parse(c.Target)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
			return fmt.Errorf("the check %s needs an http or https address without a password, not %q", c.Name, c.Target)
		}
	case "tcp", "tls":
		host, port, err := net.SplitHostPort(c.Target)
		if n, perr := strconv.Atoi(port); err != nil || host == "" || perr != nil || n < 1 || n > 65535 {
			return fmt.Errorf("the check %s needs host:port, not %q", c.Name, c.Target)
		}
	case "dns":
		if !ValidDNSName(strings.TrimSuffix(c.Target, ".")) {
			return fmt.Errorf("the check %s needs a name to resolve, not %q", c.Name, c.Target)
		}
	}
	return nil
}

// CheckTypes are the types of check an account's archive holds.
var CheckTypes = []string{"http", "tcp", "tls", "dns"}

var (
	ruleMetricPattern   = lazyregexp.New(`^[a-z][a-z0-9_]*(\.[a-z0-9_]+)*$`)
	eventPatternPattern = lazyregexp.New(`^[a-z0-9_*?-]+(\.[a-z0-9_*?-]+)*$`)
)

// Validate checks an alert rule: its name, a condition an account's rules
// have, with the fields that condition takes, and the check or resource it
// watches by its item's key.
func (r *AlertRuleItem) Validate() error {
	conditions := []string{"metric", "check", "service", "warning", "event"}
	switch {
	case !lineOf(r.Name, maxCheckName):
		return fmt.Errorf("the alert rule needs a name of one line, up to %d characters", maxCheckName)
	case !slices.Contains(conditions, r.Condition):
		return fmt.Errorf("the alert rule %s fires on %q; rules fire on a metric, a check, a service, a warning or events", r.Name, r.Condition)
	case r.Metric != "" && (len(r.Metric) > 128 || !ruleMetricPattern.MatchString(r.Metric)):
		return fmt.Errorf("the alert rule %s compares %q, which isn't a metric's name", r.Name, r.Metric)
	case r.Condition == "metric" && (r.Metric == "" || (r.Check == "") == (r.Resource == "")):
		return fmt.Errorf("the alert rule %s compares a metric, and needs the metric and either the check or the resource it is about", r.Name)
	case r.Check != "" && r.Condition != "metric" && r.Condition != "check":
		return fmt.Errorf("the alert rule %s watches a check, which only metric and check conditions do", r.Name)
	case r.Resource != "" && r.Condition != "metric" && r.Condition != "service":
		return fmt.Errorf("the alert rule %s watches a resource, which only metric and service conditions do", r.Name)
	case r.Resource != "" && !ValidItemKey(r.Resource):
		return fmt.Errorf("the alert rule %s watches %q, which isn't an item's key", r.Name, r.Resource)
	case r.Aggregate != "" && !slices.Contains([]string{"avg", "max", "min", "last"}, r.Aggregate):
		return fmt.Errorf("the alert rule %s sums its window up as %q", r.Name, r.Aggregate)
	case r.Operator != "" && r.Operator != "above" && r.Operator != "below":
		return fmt.Errorf("the alert rule %s compares with %q; use above or below", r.Name, r.Operator)
	case math.IsNaN(r.Threshold) || math.IsInf(r.Threshold, 0):
		return fmt.Errorf("the alert rule %s has a threshold that isn't a number", r.Name)
	case r.WindowMinutes < 0 || r.WindowMinutes > 1440 || r.ForMinutes < 0 || r.ForMinutes > 1440 || r.Count < 0 || r.Count > 100000:
		return fmt.Errorf("the alert rule %s looks at most a day back and counts up to 100000 events", r.Name)
	case r.Check != "" && !ValidItemKey(r.Check):
		return fmt.Errorf("the alert rule %s watches %q, which isn't an item's key", r.Name, r.Check)
	case r.Warning != "" && !slices.Contains([]string{"disk_full", "memory_creep", "restart_loop", "error_spike", "login_attack", "mail_volume", "kernel_error"}, r.Warning):
		return fmt.Errorf("the alert rule %s fires on the early warning %q", r.Name, r.Warning)
	case r.Condition == "event" && len(r.Events) == 0, len(r.Events) > maxRuleEvents:
		return fmt.Errorf("the alert rule %s counts events, and needs up to %d of their types", r.Name, maxRuleEvents)
	case r.MinSeverity != "" && !slices.Contains([]string{"info", "notice", "warning", "error", "critical"}, r.MinSeverity):
		return fmt.Errorf("the alert rule %s counts events at least %q", r.Name, r.MinSeverity)
	case r.Severity != "" && !slices.Contains([]string{"notice", "warning", "error", "critical"}, r.Severity):
		return fmt.Errorf("the alert rule %s is %q; use notice, warning, error or critical", r.Name, r.Severity)
	case !proseOf(r.Note, maxNote):
		return fmt.Errorf("the alert rule %s has a note of more than %d bytes, or with control characters", r.Name, maxNote)
	}
	for _, p := range r.Events {
		if len(p) > 128 || !eventPatternPattern.MatchString(p) {
			return fmt.Errorf("the alert rule %s counts events of %q, which isn't an event type or a pattern of them", r.Name, p)
		}
	}
	return nil
}

// validate checks a site's analytics: the site's key, whose visits aren't
// counted, as addresses or networks, and data that are only what was
// counted and the site's access logs, each a tar.
func (a *SiteAnalyticsItem) validate(it ArchiveItem) error {
	switch {
	case !ValidItemKey(a.Site):
		return fmt.Errorf("the analytics are of %q, which isn't an item's key", a.Site)
	case len(a.Ignore) > maxIgnored:
		return fmt.Errorf("the analytics of %s leave out more than %d addresses or networks", a.Site, maxIgnored)
	}
	for _, n := range a.Ignore {
		_, perr := netip.ParsePrefix(n)
		addr, aerr := netip.ParseAddr(n)
		if perr != nil && (aerr != nil || addr.Zone() != "") {
			return fmt.Errorf("the analytics of %s leave out %q, which isn't an address or a network", a.Site, n)
		}
	}
	for _, d := range it.Data {
		if (d.Name != SiteAnalyticsFigures && d.Name != SiteAnalyticsAccessLogs) || d.Type != ContentAppData || d.Format != FormatTar {
			return fmt.Errorf("the analytics of %s have the data %s, where they have only %s and %s, each a tar", a.Site, d.Name, SiteAnalyticsFigures, SiteAnalyticsAccessLogs)
		}
	}
	return nil
}
