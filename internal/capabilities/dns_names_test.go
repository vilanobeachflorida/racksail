package capabilities

import "testing"

// A zone holds the names at and below its own, and a wildcard serves the
// names one label below it, so a zone of one of those holds it too.
func TestNameUnder(t *testing.T) {
	for _, c := range []struct {
		name, domain string
		want         bool
	}{
		{"shop.example", "shop.example", true},
		{"Shop.Example.", "shop.example", true},
		{"www.shop.example", "shop.example", true},
		{"shop.example", "www.shop.example", false},
		{"shop.example", "example", true},
		{"myshop.example", "shop.example", false},
		{"shop.example", "", false},
		{"*.apps.shop.example", "apps.shop.example", true},
		{"*.apps.shop.example", "shop.example", true},
		{"*.apps.shop.example", "x.apps.shop.example", true},
		{"*.Apps.Shop.Example", "X.apps.shop.example.", true},
		{"*.apps.shop.example", "y.x.apps.shop.example", false},
		{"*.apps.shop.example", "x.apps.shop.example.net", false},
		{"*.apps.shop.example", "other.example", false},
	} {
		if got := NameUnder(c.name, c.domain); got != c.want {
			t.Errorf("NameUnder(%q, %q) = %v, want %v", c.name, c.domain, got, c.want)
		}
	}
}
