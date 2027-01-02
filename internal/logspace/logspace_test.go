package logspace

import (
	"fmt"
	"slices"
	"testing"
)

func TestRoom(t *testing.T) {
	const gb = 1 << 30
	for _, c := range []struct {
		name             string
		size, free, used int64
		want             int64
	}{
		{"a twentieth of the disk", 100 * gb, 60 * gb, 0, 5 * gb},
		{"the same once they take it", 100 * gb, 55 * gb, 5 * gb, 5 * gb},
		{"no more than the most on a large one", 4000 * gb, 3000 * gb, 0, 16 * gb},
		{"the least on a small one", 3 * gb, 2 * gb, 0, Least},
		{"what keeps a twentieth free", 40 * gb, 2 * gb, 1 * gb, 1 * gb},
		{"less when others fill the disk", 100 * gb, 2 * gb, 4 * gb, 2 * gb},
		{"the least when it is full", 100 * gb, 0, 4 * gb, Least},
		{"of a large one only so much is kept free", 4000 * gb, 10 * gb, 2 * gb, 8 * gb},
	} {
		if got := room(c.size, c.free, c.used); got != c.want {
			t.Errorf("%s: %d MB, want %d", c.name, got>>20, c.want>>20)
		}
	}
	// Writing and removing logs changes nothing about it.
	for used := int64(0); used <= 6*gb; used += gb / 4 {
		if got := room(100*gb, 7*gb-used, used); got != 3*gb {
			t.Errorf("with %d MB of logs there is room for %d MB", used>>20, got>>20)
		}
	}
	if got := Room(t.TempDir(), 0); got < Least || got > most {
		t.Errorf("this disk has room for %d", got)
	}
	if got := Room("/no/such/directory", 0); got != Least {
		t.Errorf("without a disk there is room for %d", got)
	}
}

func TestExcess(t *testing.T) {
	log := func(name string, sizes ...int64) []File {
		var out []File
		for i, size := range sizes {
			out = append(out, File{Log: name, Name: fmt.Sprintf("%s%d", name, i+1), Size: size})
		}
		return out
	}
	files := slices.Concat(log("a", 10, 10, 10), log("b", 50, 40, 30, 20), log("c", 25), log("d", 0))
	for _, c := range []struct {
		bytes int64
		want  []string
	}{
		{195, nil},
		{194, []string{"b1"}},
		{145, []string{"b1"}},
		{144, []string{"b1", "b2"}},
		{80, []string{"b1", "b2", "b3"}},
		{65, []string{"b1", "b2", "b3", "a1"}},
		{30, []string{"b1", "b2", "b3", "a1", "c1", "a2"}},
		{0, []string{"b1", "b2", "b3", "a1", "c1", "a2", "b4", "a3"}},
	} {
		var got []string
		left := int64(195)
		for _, f := range Excess(files, c.bytes) {
			got = append(got, f.Name)
			left -= f.Size
		}
		if !slices.Equal(got, c.want) || left > c.bytes {
			t.Errorf("for %d bytes %v go, want %v", c.bytes, got, c.want)
		}
	}
	// Many small logs are quick to go through.
	var many []File
	for i := range 20_000 {
		many = append(many, log(fmt.Sprintf("site%d", i), 5, 5)...)
	}
	if got := Excess(many, 100_000); len(got) != 20_000 {
		t.Errorf("%d files go", len(got))
	}
}
