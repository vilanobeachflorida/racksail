package docs

import (
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/recipes"
)

// recommendedRow is a row of the assistant's table of recommended model
// sizes, such as | 16 GB or more | Medium |.
var recommendedRow = regexp.MustCompile(`^\| (\d+) GB or more \| (\w+) \|$`)

// TestModelSizesAreAsDocumented holds the table of the model sizes the
// assistant's model picker recommends, which the setup wizard suggests too,
// to what they go by: each size from the memory its row gives, and none of
// them a quarter below it.
func TestModelSizesAreAsDocumented(t *testing.T) {
	page, ok := pages(t)["modules/ai"]
	if !ok {
		t.Fatal("the site has no page for the assistant")
	}
	_, table, ok := strings.Cut(page.body, "| Server memory | Recommended size |\n|---|---|\n")
	if !ok {
		t.Fatalf("%s has no table of recommended model sizes", page.file)
	}
	table, _, _ = strings.Cut(table, "\n\n")
	rows := 0
	for _, line := range strings.Split(table, "\n") {
		m := recommendedRow.FindStringSubmatch(line)
		if m == nil {
			t.Errorf("%s: %q isn't a row of memory and a size", page.file, line)
			continue
		}
		rows++
		gb, _ := strconv.ParseInt(m[1], 10, 64)
		size := strings.ToLower(m[2])
		if got := recipes.ModelSizeFor(gb << 30); got != size {
			t.Errorf("%s says %d GB is recommended a %s model, but it is a %q one", page.file, gb, size, got)
		}
		if got := recipes.ModelSizeFor((gb << 30) / 4 * 3); got == size {
			t.Errorf("%s says a %s model is recommended from %d GB, but it is from %d GB already", page.file, size, gb, gb/4*3)
		}
	}
	if rows != len(recipes.ModelMemoryMB) {
		t.Errorf("%s gives %d sizes, not the %d there are", page.file, rows, len(recipes.ModelMemoryMB))
	}
}
