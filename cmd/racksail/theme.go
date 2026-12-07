package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/vilanobeachflorida/racksail/internal/cli"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/theme"
)

// loadTheme reads a theme from a theme.yaml or JSON file, a theme package
// directory or a zip archive of one, or names a built-in theme.
func loadTheme(arg string) (*theme.Theme, error) {
	if t, ok := theme.Builtin(arg); ok {
		return &t, nil
	}
	info, err := os.Stat(arg)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		pkg, err := theme.ReadPackage(os.DirFS(arg))
		if err != nil {
			return nil, err
		}
		return &pkg.Theme, nil
	}
	if strings.EqualFold(filepath.Ext(arg), ".zip") {
		f, err := os.Open(arg)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		pkg, err := theme.ReadArchive(f, info.Size())
		if err != nil {
			return nil, err
		}
		return &pkg.Theme, nil
	}
	data, err := os.ReadFile(arg)
	if err != nil {
		return nil, err
	}
	return theme.Parse(data)
}

func newThemeCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "theme",
		Short: "Check themes, render them as CSS and export the built-in ones",
		Long: "Themes are design tokens and asset files. A theme can be given as a theme.yaml or JSON file, " +
			"a theme package directory, a zip archive of one, or the id of a built-in theme (racksail, " +
			"high-contrast or compact).",
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "validate THEME",
		Short: "Check a theme against the schema, for WCAG AA contrast and the files it refers to",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			t, err := loadTheme(args[0])
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), cli.Say("cli.theme.valid", "name", t.Name, "version", t.Version))
			return nil
		},
	})
	var layer bool
	css := &cobra.Command{
		Use:   "css [THEME]",
		Short: "Print a theme as CSS custom properties; the default theme without THEME",
		Long: "Prints the token stylesheet the panel loads: the theme, the blocks personal preferences switch on " +
			"and the protected palette. With --layer it prints only the theme, as the panel applies server and " +
			"reseller themes on top of the default one.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			t := theme.Default()
			if len(args) == 1 {
				loaded, err := loadTheme(args[0])
				if err != nil {
					return err
				}
				t = *loaded
			}
			out := t.CSS()
			if layer {
				out = t.LayerCSS(nil)
			}
			_, err := fmt.Fprint(cmd.OutOrStdout(), out)
			return err
		},
	}
	css.Flags().BoolVar(&layer, "layer", false, "print only the theme's own layer")
	cmd.AddCommand(css)

	var format string
	export := &cobra.Command{
		Use:   "export THEME",
		Short: "Print a theme as theme.yaml or JSON",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			t, err := loadTheme(args[0])
			if err != nil {
				return err
			}
			var data []byte
			switch format {
			case "yaml":
				data, err = t.YAML()
			case "json":
				data, err = t.JSON()
			default:
				return cli.Error("cli.theme.format", "value", strconv.Quote(format))
			}
			if err != nil {
				return err
			}
			_, err = cmd.OutOrStdout().Write(data)
			return err
		},
	}
	export.Flags().StringVar(&format, "format", "yaml", "yaml or json")
	cmd.AddCommand(export)

	cmd.AddCommand(&cobra.Command{
		Use:   "spec",
		Short: "Print the built-in themes and the rules themes are checked against, as the web UI uses them",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			data, err := theme.UISpec().JSON()
			if err != nil {
				return err
			}
			_, err = cmd.OutOrStdout().Write(data)
			return err
		},
	})

	cmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List the built-in themes",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			for _, t := range theme.Builtins() {
				fmt.Fprintf(cmd.OutOrStdout(), "%-14s %s\n", t.ID, t.Description)
			}
			return nil
		},
	})

	cmd.AddCommand(newThemeCatalogItemCommand())

	var size string
	mark := &cobra.Command{
		Use:   "mark [THEME]",
		Short: "Draw the Racksail mark in the terminal with a theme's console palette",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			t := theme.Default()
			if len(args) == 1 {
				loaded, err := loadTheme(args[0])
				if err != nil {
					return err
				}
				t = *loaded
			}
			s := theme.MarkLarge
			switch size {
			case "large":
			case "small":
				s = theme.MarkSmall
			default:
				return cli.Error("cli.theme.size", "value", strconv.Quote(size))
			}
			depth := theme.DetectColorDepth(os.Getenv)
			_, err := fmt.Fprint(cmd.OutOrStdout(), t.Console.Mark(s, depth))
			return err
		},
	}
	mark.Flags().StringVar(&size, "size", "large", "small or large")
	cmd.AddCommand(mark)
	return cmd
}

// readThemePackage reads the files of a theme package, a directory or a
// zip archive of one; a theme.yaml or JSON file alone is the package of a
// theme that refers to no files.
func readThemePackage(arg string) (map[string][]byte, error) {
	info, err := os.Stat(arg)
	if err != nil {
		return nil, err
	}
	var pkg *theme.Package
	switch ext := strings.ToLower(filepath.Ext(arg)); {
	case info.IsDir():
		pkg, err = theme.ReadPackage(os.DirFS(arg))
	case ext == ".zip":
		f, err := os.Open(arg)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		pkg, err = theme.ReadArchive(f, info.Size())
		if err != nil {
			return nil, err
		}
	default:
		data, err := os.ReadFile(arg)
		if err != nil {
			return nil, err
		}
		t, err := theme.Parse(data)
		if err != nil {
			return nil, err
		}
		// A package's theme.yaml is YAML, which a JSON file becomes.
		if ext == ".json" {
			if data, err = t.YAML(); err != nil {
				return nil, err
			}
		}
		return map[string][]byte{theme.ThemeFile: data}, nil
	}
	if err != nil {
		return nil, err
	}
	return pkg.Files, nil
}

// maintainerArg is a maintainer as --maintainer takes one: a name, then
// the GitHub login in angle brackets.
var maintainerArg = lazyregexp.New(`^\s*([^<>]*?)\s*(?:<([^<>]*)>)?\s*$`)

func parseMaintainer(arg string) (recipes.Maintainer, error) {
	m := maintainerArg.FindStringSubmatch(arg)
	if m == nil {
		return recipes.Maintainer{}, cli.Error("cli.theme.maintainer", "value", strconv.Quote(arg))
	}
	return recipes.Maintainer{Name: m[1], GitHub: m[2]}, nil
}

func newThemeCatalogItemCommand() *cobra.Command {
	var item recipes.ThemeItem
	var maintainers []string
	var licenseClass, out string
	cmd := &cobra.Command{
		Use:   "catalog-item THEME",
		Short: "Lay out a theme package as an item of a catalog's themes",
		Long: "Lays out a theme package, a directory or a zip archive of one, or a theme.yaml or JSON file for a theme that refers to " +
			"no files, as an item of a catalog's themes: the package's files, " +
			"the item's recipe.yaml and an icon drawn in the theme's colors, in themes/<id> under --out, the root of a catalog's " +
			"directory. The package is checked as the panel checks every theme, and the item as the catalog tool checks every item. " +
			"Give each maintainer as a name with their GitHub login after it, such as \"Ada Lovelace <ada>\"; at least one has a login.",
		Example: `  racksail theme catalog-item ./acme-theme --out ./my-catalog --summary "Acme's blues, in both modes" \
    --maintainer "Ada Lovelace <ada>" --license-class open-source --category blue`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			pkg, err := readThemePackage(args[0])
			if err != nil {
				return err
			}
			for _, arg := range maintainers {
				m, err := parseMaintainer(arg)
				if err != nil {
					return err
				}
				item.Maintainers = append(item.Maintainers, m)
			}
			item.LicenseClass = recipes.LicenseClass(licenseClass)
			files, r, err := recipes.ThemeItemFiles(pkg, item)
			if err != nil {
				return err
			}
			dir := filepath.Join(out, filepath.FromSlash(recipes.ThemeItemDir(r.ID)))
			// An item already there is left alone, so laying out a new
			// version never mixes its files with the old one's.
			if _, err := os.Stat(dir); err == nil {
				return cli.Error("cli.theme.item_exists", "dir", dir)
			} else if !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			for p, data := range files {
				target := filepath.Join(dir, filepath.FromSlash(p))
				if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
					return err
				}
				if err := os.WriteFile(target, data, 0o644); err != nil {
					return err
				}
			}
			fmt.Fprintln(cmd.OutOrStdout(), cli.Say("cli.theme.laid_out", "name", r.Name, "version", r.Version, "dir", dir))
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&item.Summary, "summary", "", "the one line the catalog lists the theme with")
	f.StringVar(&item.Description, "description", "", "what the catalog says about the theme besides its summary")
	f.StringArrayVar(&item.Categories, "category", nil, "a category the catalog files the theme under, such as dark; up to 5")
	f.StringArrayVar(&maintainers, "maintainer", nil, "someone who looks after the item, as \"Name <github-login>\"")
	f.StringVar(&licenseClass, "license-class", "", "open-source, free-to-use or proprietary")
	f.StringVar(&item.Homepage, "homepage", "", "the theme's web page")
	f.StringVar(&item.Source, "source", "", "where the theme's sources are")
	f.StringVar(&out, "out", ".", "the root of the catalog's directory")
	return cmd
}
