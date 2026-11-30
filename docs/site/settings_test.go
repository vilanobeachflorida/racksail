package site

import (
	"fmt"
	"io/fs"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/config"
)

const settingsPage = "src/content/docs/install/settings.md"

// page reads a page of the site.
func page(t *testing.T, path string) string {
	t.Helper()
	data, err := fs.ReadFile(Pages, path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(data), "\r\n", "\n")
}

// sections splits a page at its second-level headings, by heading.
func sections(md string) map[string]string {
	out := map[string]string{}
	parts := strings.Split("\n"+md, "\n## ")
	for _, p := range parts[1:] {
		heading, body, _ := strings.Cut(p, "\n")
		out[strings.TrimSpace(heading)] = body
	}
	return out
}

// rows returns a section's table rows by their first cell, without the
// backticks around it, each as its trimmed cells.
func rows(section string) map[string][]string {
	out := map[string][]string{}
	for _, line := range strings.Split(section, "\n") {
		if !strings.HasPrefix(line, "| `") {
			continue
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		out[strings.Trim(cells[0], "`")] = cells
	}
	return out
}

// cell writes a default the way the settings page shows it.
func cell(v reflect.Value) string {
	switch x := v.Interface().(type) {
	case string:
		if x == "" {
			return "none"
		}
		return fmt.Sprintf("`%q`", x)
	case int:
		return fmt.Sprintf("`%d`", x)
	case config.Duration:
		return "`" + x.String() + "`"
	case []string:
		if len(x) == 0 {
			return "none"
		}
		return fmt.Sprintf("`%q`", x)
	}
	return fmt.Sprintf("unexpected %s", v.Type())
}

// settable reports whether a table of the file has a setting the file may
// hold; [agent] has none, since its socket is fixed.
func settable(table reflect.Type) bool {
	for i := range table.NumField() {
		if key := table.Field(i).Tag.Get("toml"); key != "" && key != "-" {
			return true
		}
	}
	return false
}

var tableHeading = regexp.MustCompile("^`\\[([a-z_]+)\\]`$")

// TestSettingsPageMatchesTheConfig holds the settings page to racksail.toml
// as the services read it: every table and setting the file may hold has a
// row under its table's heading with the default it gets when left out,
// and every row names a setting the file may hold.
func TestSettingsPageMatchesTheConfig(t *testing.T) {
	secs := sections(page(t, settingsPage))
	def := reflect.ValueOf(config.Default())
	settings := map[string]bool{}
	for i := range def.NumField() {
		table := def.Type().Field(i).Tag.Get("toml")
		if table == "" || table == "-" {
			continue
		}
		fields := def.Field(i)
		if !settable(fields.Type()) {
			continue
		}
		sec, ok := secs["`["+table+"]`"]
		if !ok {
			t.Errorf("the settings page has no section for [%s]", table)
			continue
		}
		found := rows(sec)
		for j := range fields.NumField() {
			key := fields.Type().Field(j).Tag.Get("toml")
			if key == "" || key == "-" {
				continue
			}
			settings[table+"."+key] = true
			row, ok := found[key]
			if !ok {
				t.Errorf("[%s] on the settings page has no row for %s", table, key)
				continue
			}
			if want := cell(fields.Field(j)); len(row) < 3 || row[1] != want {
				t.Errorf("the settings page gives %s.%s the default %q; it is %s", table, key, row[1], want)
			}
		}
	}
	for heading, sec := range secs {
		m := tableHeading.FindStringSubmatch(heading)
		if m == nil {
			continue
		}
		for key := range rows(sec) {
			if !settings[m[1]+"."+key] {
				t.Errorf("the settings page lists %s.%s, which racksail.toml can't hold", m[1], key)
			}
		}
	}
}

// TestRetentionMinimumsAreTheConfigs checks the least value the settings
// page gives each retention: the config takes it, and refuses a second less.
func TestRetentionMinimumsAreTheConfigs(t *testing.T) {
	sec, ok := sections(page(t, settingsPage))["`[retention]`"]
	if !ok {
		t.Fatal("the settings page has no section for [retention]")
	}
	found := rows(sec)
	if len(found) == 0 {
		t.Fatal("the [retention] section has no settings")
	}
	for key, row := range found {
		if len(row) < 4 {
			t.Errorf("retention.%s has no least value on the settings page", key)
			continue
		}
		least := strings.Trim(row[2], "`")
		d, err := config.ParseDuration(least)
		if err != nil {
			t.Errorf("retention.%s: the settings page's least value: %v", key, err)
			continue
		}
		if _, err := config.Parse(fmt.Appendf(nil, "[retention]\n%s = %q\n", key, least)); err != nil {
			t.Errorf("the settings page says retention.%s may be %s, and the config refuses it: %v", key, least, err)
		}
		less := (d - time.Second).String()
		if _, err := config.Parse(fmt.Appendf(nil, "[retention]\n%s = %q\n", key, less)); err == nil {
			t.Errorf("the settings page says retention.%s is at least %s, and the config takes %s", key, least, less)
		}
	}
}

var tomlBlock = regexp.MustCompile("(?ms)^```toml\n(.*?)^```")

// TestTOMLExamplesAreAccepted parses every racksail.toml example on the
// site the way the services read the file, so people can copy them.
func TestTOMLExamplesAreAccepted(t *testing.T) {
	n := 0
	err := fs.WalkDir(Pages, "src/content/docs", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".md") && !strings.HasSuffix(path, ".mdx") {
			return err
		}
		for _, m := range tomlBlock.FindAllStringSubmatch(page(t, path), -1) {
			n++
			if _, err := config.Parse([]byte(m[1])); err != nil {
				t.Errorf("%s shows a racksail.toml the services refuse: %v\n%s", path, err, m[1])
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatal("the site shows no racksail.toml examples")
	}
}
