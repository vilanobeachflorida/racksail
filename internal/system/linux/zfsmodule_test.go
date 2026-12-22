package linux

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The kernels are those GRUB starts and the one that runs, the newest
// last, each with whether DKMS installed the ZFS module for it, wherever
// its version puts it.
func TestZFSKernels(t *testing.T) {
	root := t.TempDir()
	put := func(name string) {
		t.Helper()
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{
		"/boot/vmlinuz-6.12.9+deb13-amd64", "/boot/vmlinuz-6.12.48+deb13-amd64", "/boot/vmlinuz-6.12.57+deb13-amd64", "/boot/config-6.12.57+deb13-amd64",
		"/usr/lib/modules/6.12.48+deb13-amd64/updates/dkms/zfs.ko.xz",
		"/usr/lib/modules/6.12.9+deb13-amd64/extra/zfs.ko",
		"/usr/lib/modules/6.12.57+deb13-amd64/updates/dkms/spl.ko.xz",
	} {
		put(name)
	}
	z := &zfsAdapter{h: &host{root: root}}
	got := z.kernels("6.12.48+deb13-amd64")
	want := []system.ZFSKernel{
		{Release: "6.12.9+deb13-amd64", Module: true},
		{Release: "6.12.48+deb13-amd64", Module: true},
		{Release: "6.12.57+deb13-amd64"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("%+v", got)
	}
	st := system.ZFSStatus{Kernel: "6.12.48+deb13-amd64", Kernels: got}
	if st.NextKernel() != "6.12.57+deb13-amd64" || !st.ModuleFor("6.12.48+deb13-amd64") || st.ModuleFor(st.NextKernel()) {
		t.Errorf("%+v", st)
	}
	// One that runs from somewhere else, as from a disc, is counted too.
	if got := z.kernels("6.13.1+deb13-amd64"); len(got) != 4 || got[3].Release != "6.13.1+deb13-amd64" {
		t.Errorf("%+v", got)
	}
}
