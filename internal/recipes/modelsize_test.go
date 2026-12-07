package recipes

import "testing"

func TestModelSizeFor(t *testing.T) {
	for memory, want := range map[int64]string{
		0:       "",
		2 << 30: "",
		3 << 30: "",
		// What servers with 4, 8, 16 and 32 GiB report, without and with
		// room kept for a crash dump.
		3_850 << 20:  ModelSmall,
		3_600 << 20:  ModelSmall,
		7_800 << 20:  ModelSmall,
		12 << 30:     ModelSmall,
		15_700 << 20: ModelMedium,
		15_100 << 20: ModelMedium,
		24 << 30:     ModelMedium,
		31_400 << 20: ModelLarge,
		30_600 << 20: ModelLarge,
		512 << 30:    ModelLarge,
	} {
		if got := ModelSizeFor(memory); got != want {
			t.Errorf("ModelSizeFor(%d MiB) = %q, want %q", memory>>20, got, want)
		}
	}
}

// A medium or a large model leaves at least half the memory it is
// recommended from to the rest of the server.
func TestModelClassesLeaveRoom(t *testing.T) {
	if len(modelClasses) != len(ModelMemoryMB) {
		t.Fatalf("%d classes recommended by memory, %d with the memory they need", len(modelClasses), len(ModelMemoryMB))
	}
	for i, c := range modelClasses {
		need, ok := ModelMemoryMB[c.size]
		if !ok {
			t.Errorf("%s models need no memory", c.size)
		}
		if c.size != ModelSmall && 2*need > c.gb<<10 {
			t.Errorf("%s models need up to %d MB, more than half the %d GB they are recommended from", c.size, need, c.gb)
		}
		if i > 0 && c.gb >= modelClasses[i-1].gb {
			t.Errorf("%s models are recommended from %d GB, no less than %s ones", c.size, c.gb, modelClasses[i-1].size)
		}
	}
}
