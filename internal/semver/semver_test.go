package semver

import "testing"

func TestParseAndCompare(t *testing.T) {
	order := []string{"0.9.0", "1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-alpha.beta", "1.0.0-beta", "1.0.0-beta.2", "1.0.0-beta.11", "1.0.0-rc.1", "1.0.0", "1.0.1", "1.2.0", "v2.0.0"}
	for i := 0; i < len(order)-1; i++ {
		a, err := Parse(order[i])
		if err != nil {
			t.Fatal(err)
		}
		b, err := Parse(order[i+1])
		if err != nil {
			t.Fatal(err)
		}
		if a.Compare(b) != -1 || b.Compare(a) != 1 {
			t.Errorf("%s should come before %s", a, b)
		}
	}
	v, _ := Parse("1.2.3-beta.1+20261015")
	if v.String() != "1.2.3-beta.1+20261015" {
		t.Errorf("String() = %q", v)
	}
	same, _ := Parse("1.2.3-beta.1+other")
	if v.Compare(same) != 0 {
		t.Error("build metadata doesn't affect precedence")
	}
	for _, bad := range []string{"1.2", "1.2.x", "01.2.3", "", "1.2.3.4"} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("Parse(%q) should fail", bad)
		}
	}
}
