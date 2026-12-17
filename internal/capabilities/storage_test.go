package capabilities

import "testing"

// A directory is in a pool by the mount of all its disks, or of one of
// them, and stays the same directory of the pool.
func TestPoolHolds(t *testing.T) {
	pool := StoragePool{Name: "media", Mount: "/mnt/racksail/media", DiskMounts: []string{"/mnt/racksail/media.disk1", "/mnt/racksail/media.disk2"}}
	for dir, want := range map[string]string{
		"/mnt/racksail/media/films":        "/mnt/racksail/media/films",
		"/mnt/racksail/media.disk2/films":  "/mnt/racksail/media/films",
		"/mnt/racksail/media.disk1/a/b":    "/mnt/racksail/media/a/b",
		"/mnt/racksail/media.disk3/films":  "",
		"/mnt/racksail/media2/films":       "",
		"/mnt/racksail/media":              "",
		"/srv/elsewhere":                   "",
		"/mnt/racksail/other.disk1/photos": "",
	} {
		if got, ok := pool.Holds(dir); got != want || ok != (want != "") {
			t.Errorf("%s is %q in the pool, %v; want %q", dir, got, ok, want)
		}
	}
	if got, ok := (StoragePool{Name: "unmounted"}).Holds("/srv/elsewhere"); ok {
		t.Errorf("a pool mounted nowhere holds %q", got)
	}
}
