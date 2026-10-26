package linux

import (
	"testing"
	"time"
)

// A set that merges intervals lists what isn't one network as a range,
// which reads back as an element that can be deleted and saved as it is.
func TestNftSetRanges(t *testing.T) {
	out := []byte(`{"nftables":[{"set":{"family":"inet","name":"block_countries_v4","table":"racksail","flags":["interval"],
		"elem":[{"prefix":{"addr":"198.19.0.0","len":22}},{"range":["198.18.0.0","198.18.0.9"]},{"range":["198.18.0.20"]},
		{"elem":{"val":{"range":["198.18.1.0","198.18.1.5"]},"expires":60}}]}}]}`)
	elems, err := parseNftSet(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(elems) != 3 || elems[0].Value != "198.18.0.0-198.18.0.9" || elems[1].Value != "198.18.1.0-198.18.1.5" || elems[1].Timeout != time.Minute || elems[2].Value != "198.19.0.0/22" {
		t.Errorf("elements = %+v", elems)
	}
	list, err := elementList(elems, false)
	if err != nil || list != "{ 198.18.0.0-198.18.0.9, 198.18.1.0-198.18.1.5, 198.19.0.0/22 }" {
		t.Errorf("element list = %q, %v", list, err)
	}
}
