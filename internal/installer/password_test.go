package installer

import (
	"context"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/auth"
)

func TestHashPasswordIsDebiansYescrypt(t *testing.T) {
	h, err := HashPassword("correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, yescryptParams) || strings.Count(h, "$") != 4 {
		t.Errorf("hash %q isn't in yescrypt's $y$j9T$salt$hash form", h)
	}
	ok, _, err := auth.VerifyPassword(context.Background(), h, "correct horse battery staple")
	if !ok || err != nil {
		t.Errorf("the panel doesn't verify the hash: %v, %v", ok, err)
	}
	if ok, _, _ := auth.VerifyPassword(context.Background(), h, "correct horse battery stapler"); ok {
		t.Error("another password verifies")
	}
	other, _ := HashPassword("correct horse battery staple")
	if other == h {
		t.Error("two hashes of a password share their salt")
	}
	if _, err := HashPassword(""); err == nil {
		t.Error("an empty password was hashed")
	}
}

func TestStrengthFollowsThePanel(t *testing.T) {
	for _, tc := range []struct {
		password, user string
		score          int
	}{
		{"short", "", 0},
		{"admin-is-my-name", "admin", 0},
		{"password123", "", 0},
		{"plainlonger", "", 1},
		{"twelve chars", "", 2},
		{"Sixteen-Chars-42", "", 3},
		{"correct horse battery staple", "", 3},
	} {
		score, problem := Strength(Words{}, tc.password, tc.user)
		if score != tc.score {
			t.Errorf("Strength(%q) = %d, want %d", tc.password, score, tc.score)
		}
		if (score == 0) != (problem != "") {
			t.Errorf("Strength(%q) problem = %q", tc.password, problem)
		}
	}
}
