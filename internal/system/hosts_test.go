package system

import "testing"

func TestRenderHosts(t *testing.T) {
	debian := "127.0.0.1\tlocalhost\n127.0.1.1\tdebian.lan\tdebian\n\n::1     localhost ip6-localhost ip6-loopback\n"
	got := string(RenderHosts([]byte(debian), "web1", "web1.example.com"))
	want := "127.0.0.1\tlocalhost\n127.0.1.1\tweb1.example.com web1\t# racksail\n\n::1     localhost ip6-localhost ip6-loopback\n"
	if got != want {
		t.Errorf("hosts = %q, want %q", got, want)
	}
	if again := string(RenderHosts([]byte(got), "web1", "web1.example.com")); again != got {
		t.Errorf("rendering twice changed it: %q", again)
	}
	if fresh := string(RenderHosts(nil, "box", "")); fresh != "127.0.1.1\tbox\t# racksail\n" {
		t.Errorf("an empty file = %q", fresh)
	}
	if two := string(RenderHosts([]byte("127.0.1.1 a\n127.0.1.1 b\n10.0.0.1 db\n"), "c", "")); two != "127.0.1.1\tc\t# racksail\n10.0.0.1 db\n" {
		t.Errorf("two lines for the address = %q", two)
	}
}
