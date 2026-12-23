package system

import (
	"math"
	"strconv"
	"testing"
)

// A number stands for an ID only when nobody here has it, which is how a
// FileInfo shows one, and is never another way to name a user there is.
func TestNamelessID(t *testing.T) {
	names := map[int]string{0: "root", 100: "users"}
	nameOf := func(id int) string {
		if name, ok := names[id]; ok {
			return name
		}
		return strconv.Itoa(id)
	}
	for name, want := range map[string]int{
		"99": 99, "1000": 1000, "1065537": 1065537, "4294967294": math.MaxUint32 - 1,
	} {
		if id, ok := NamelessID(name, nameOf); !ok || id != want {
			t.Errorf("NamelessID(%q) = %d, %v", name, id, ok)
		}
	}
	for _, name := range []string{
		"", "root", "nobody", "0", "100", "099", "00", "+99", "-1", " 99", "99 ", "0x63", "9e1", "9_9", "99.0", "٩٩",
		"4294967295", "4294967296", "18446744073709551615",
	} {
		if id, ok := NamelessID(name, nameOf); ok {
			t.Errorf("NamelessID(%q) = %d", name, id)
		}
	}
}
