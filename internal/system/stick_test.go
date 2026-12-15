package system

import "testing"

func TestStickFromCmdline(t *testing.T) {
	const from = "BOOT_IMAGE=/images/1.2.3+20261215/vmlinuz boot=racksail racksail.stick=4A1B-22C3 racksail.image=1.2.3+20261215 panic=30 quiet"
	s, ok := StickFromCmdline(from)
	if !ok || s != (StickFact{UUID: "4A1B-22C3", Image: "1.2.3+20261215"}) {
		t.Errorf("started from %+v, %v", s, ok)
	}
	// An installed server's command line, and ones no stick of ours has.
	for _, cmdline := range []string{
		"BOOT_IMAGE=/@/boot/vmlinuz-6.12.57+deb13-amd64 root=UUID=0c3f5a6e-1111-4222-8333-444455556666 ro rootflags=subvol=@ quiet",
		"",
		"racksail.stick=4A1B-22C3",
		"racksail.stick=../../etc racksail.image=1.2.3+20261215",
		"racksail.stick=4A1B-22C3 racksail.image=../1.2.3",
		"racksail.stick=4a1b-22c3 racksail.image=1.2.3+20261215",
	} {
		if s, ok := StickFromCmdline(cmdline); ok {
			t.Errorf("%q was taken for a start from the stick %+v", cmdline, s)
		}
	}
	for v, ok := range map[string]bool{"1.2.3": true, "1.2.3+20261215": true, "1.2.3-rc.1+20261215": true, "0.0.0-dev": true, "1.2": false, "1.2.3+1": false, "1.2.3/x": false, "": false} {
		if ValidImageVersion(v) != ok {
			t.Errorf("image version %q is valid: %v", v, !ok)
		}
	}
}

func TestUsableMemory(t *testing.T) {
	installed := MachineFacts{MemoryBytes: 4 << 30}
	if got := installed.UsableMemory(); got != 4<<30 {
		t.Errorf("an installed server can use %d of its 4 GiB", got)
	}
	stick := MachineFacts{MemoryBytes: 4 << 30, Stick: &StickFact{MemoryBytes: 450 << 20}}
	if got := stick.UsableMemory(); got != 4<<30-450<<20 {
		t.Errorf("a server that runs from a stick can use %d", got)
	}
}
