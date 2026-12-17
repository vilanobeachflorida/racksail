package linux

import "testing"

// The numbers are a server's, of an XFS disk with 7847680 blocks in a
// mergerfs union that may not write to it.
func TestAvailableBlocks(t *testing.T) {
	for name, tt := range map[string]struct {
		free, available uint64
		readOnly        bool
		want            uint64
	}{
		"a union of disks it may not write to": {7568583, 0, true, 7568583},
		"one of those disks":                   {7568583, 7568583, true, 7568583},
		"a disk with only root's reserve left": {262144, 0, false, 0},
		"a full one, read-only":                {0, 0, true, 0},
	} {
		if got := availableBlocks(tt.free, tt.available, tt.readOnly); got != tt.want {
			t.Errorf("%s: %d blocks left, want %d", name, got, tt.want)
		}
	}
}
