package debian

import (
	"path"
	"slices"
	"strings"
)

// Programs are the programs Racksail runs that Debian doesn't put on every
// server, each with the packages whose installation brings it: the one it
// is in, or one that depends on that. A package's name may be a pattern.
// The simulated server has a program once one of them is installed, and
// packaging/debcheck holds each module to installing one.
var Programs = map[string][]string{
	"/usr/bin/btrfs":              {"btrfs-progs"},
	"/usr/bin/clamdscan":          {"clamdscan"},
	"/usr/bin/clamscan":           {"clamav"},
	"/usr/bin/curl":               {"curl"},
	"/usr/bin/cwebp":              {"webp"},
	"/usr/bin/distrobuilder":      {"distrobuilder"},
	"/usr/bin/git":                {"git"},
	"/usr/bin/git-shell":          {"git"},
	"/usr/bin/incus":              {"incus"},
	"/usr/bin/jpegoptim":          {"jpegoptim"},
	"/usr/bin/kzonecheck":         {"knot-dnssecutils"},
	"/usr/bin/mariadb":            {"mariadb-client"},
	"/usr/bin/mariadb-admin":      {"mariadb-client"},
	"/usr/bin/mariadb-dump":       {"mariadb-client"},
	"/usr/bin/mariadb-install-db": {"mariadb-server"},
	"/usr/bin/mbsync":             {"isync"},
	"/usr/bin/memcached":          {"memcached"},
	"/usr/bin/mksquashfs":         {"squashfs-tools"},
	"/usr/bin/mmdebstrap":         {"mmdebstrap"},
	"/usr/bin/optipng":            {"optipng"},
	"/usr/bin/pdbedit":            {"samba"},
	"/usr/bin/pg_dump":            {"postgresql-*"},
	"/usr/bin/php":                {"php*-cli"},
	"/usr/bin/php-cgi8.4":         {"php8.4-cgi"},
	"/usr/bin/php8.4":             {"php8.4-cli"},
	"/usr/bin/podman":             {"podman"},
	"/usr/bin/psql":               {"postgresql-*"},
	"/usr/bin/python3":            {"python3"},
	"/usr/bin/qemu-img":           {"qemu-utils"},
	"/usr/bin/rspamadm":           {"rspamd"},
	"/usr/bin/rspamc":             {"rspamd"},
	"/usr/bin/rsync":              {"rsync"},
	"/usr/bin/ruby3.3":            {"ruby3.3"},
	"/usr/bin/sensors":            {"lm-sensors"},
	"/usr/bin/setfacl":            {"acl"},
	"/usr/bin/smbcontrol":         {"samba"},
	"/usr/bin/smbpasswd":          {"samba"},
	"/usr/bin/snapraid":           {"snapraid"},
	"/usr/bin/sqlite3":            {"sqlite3"},
	"/usr/bin/sshpass":            {"sshpass"},
	"/usr/bin/testparm":           {"samba"},
	"/usr/bin/upsc":               {"nut"},
	"/usr/bin/valkey-cli":         {"valkey-tools", "valkey-server"},
	"/usr/bin/valkey-server":      {"valkey-server"},
	"/usr/bin/wg":                 {"wireguard-tools"},
	"/usr/sbin/apache2":           {"apache2"},
	"/usr/sbin/cryptsetup":        {"cryptsetup-bin"},
	"/usr/sbin/dkms":              {"zfs-dkms"},
	"/usr/sbin/dockerd":           {"docker.io"},
	"/usr/sbin/exportfs":          {"nfs-kernel-server"},
	"/usr/sbin/hd-idle":           {"hd-idle"},
	"/usr/sbin/keymgr":            {"knot"},
	"/usr/sbin/knotc":             {"knot"},
	"/usr/sbin/mariadbd":          {"mariadb-server"},
	"/usr/sbin/mdadm":             {"mdadm"},
	"/usr/sbin/mkfs.btrfs":        {"btrfs-progs"},
	"/usr/sbin/mkfs.xfs":          {"xfsprogs"},
	"/usr/sbin/postcat":           {"postfix"},
	"/usr/sbin/postqueue":         {"postfix"},
	"/usr/sbin/postsuper":         {"postfix"},
	"/usr/sbin/posttls-finger":    {"postfix"},
	"/usr/sbin/sendmail":          {"postfix"},
	"/usr/sbin/sgdisk":            {"gdisk"},
	"/usr/sbin/smartctl":          {"smartmontools"},
	"/usr/sbin/unbound-checkconf": {"unbound"},
	"/usr/sbin/upsdrvsvcctl":      {"nut"},
	"/usr/sbin/upsmon":            {"nut"},
	"/usr/sbin/upssched":          {"nut"},
	"/usr/sbin/xfs_growfs":        {"xfsprogs"},
	"/usr/sbin/xfs_info":          {"xfsprogs"},
	"/usr/sbin/xfs_logprint":      {"xfsprogs"},
	"/usr/sbin/zfs":               {"zfsutils-linux"},
	"/usr/sbin/zpool":             {"zfsutils-linux"},
}

// Brings reports whether the installed packages bring a program. One that
// Programs doesn't have needs none: every server has it.
func Brings(program string, installed func(yield func(string) bool)) bool {
	want, ok := Programs[program]
	if !ok {
		return true
	}
	for name := range installed {
		if slices.ContainsFunc(want, func(p string) bool {
			if !strings.Contains(p, "*") {
				return p == name
			}
			ok, _ := path.Match(p, name)
			return ok
		}) {
			return true
		}
	}
	return false
}
