package migration

import (
	"embed"
	"io/fs"
)

//go:embed all:unraid
var unraidServer embed.FS

// Unraid is an Unraid server, as it is read live over SSH: its flash
// drive under /boot, with an array of three data disks and a parity disk,
// a Btrfs cache pool of two disks, shares of every kind of access, two
// users, the templates of two containers it runs and of one it no longer
// has, a plugin, and a boot loader that overrides ACS and binds a GPU to
// vfio-pci; emhttp's disks.ini; the containers Docker has, under
// /var/lib/docker; libvirt's definitions of two VMs, one given a GPU, a
// TPM and a console password; and the VMs' disk images under /mnt.
func Unraid() fs.FS {
	f, err := fs.Sub(unraidServer, "unraid")
	if err != nil {
		panic(err)
	}
	return f
}
