package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/updates"
	"github.com/vilanobeachflorida/racksail/modules/ai"
	"github.com/vilanobeachflorida/racksail/modules/backups"
	"github.com/vilanobeachflorida/racksail/modules/builder"
	"github.com/vilanobeachflorida/racksail/modules/cluster"
	"github.com/vilanobeachflorida/racksail/modules/databases"
	"github.com/vilanobeachflorida/racksail/modules/home"
	"github.com/vilanobeachflorida/racksail/modules/performance"
	"github.com/vilanobeachflorida/racksail/modules/shares"
	"github.com/vilanobeachflorida/racksail/modules/web"
)

// downloads lists what the modules download of the versions they pin, by
// the module.
var downloads = map[string]func() []modules.Download{
	"ai": ai.Downloads, "backups": backups.Downloads, "builder": builder.Downloads, "cluster": cluster.Downloads, "databases": databases.Downloads,
	"home": home.Downloads, "performance": performance.Downloads, "shares": shares.Downloads, "web": web.Downloads,
}

// link is a file that servers download, and who has them do it.
type link struct {
	modules.Download
	by string
}

// pinned lists what servers download whose version, and mostly whose
// checksum, is pinned: in the modules' code, in the recipes of the catalog
// in a directory, and for checking signatures. One that several want is
// listed once.
func pinned(dir string) ([]link, error) {
	var out []link
	for module, list := range downloads {
		for _, d := range list() {
			out = append(out, link{d, "the " + module + " module"})
		}
	}
	files, err := filepath.Glob(filepath.Join(dir, "*", "*", recipeFile))
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		item := path.Base(path.Dir(path.Dir(filepath.ToSlash(file)))) + "/" + path.Base(path.Dir(filepath.ToSlash(file)))
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		r, err := recipes.Parse(data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		for _, d := range r.Downloads {
			out = append(out, link{modules.Download{URL: d.URL, SHA256: d.SHA256, Size: d.Size}, item})
			if d.Signature != nil {
				out = append(out, link{modules.Download{URL: d.Signature.URL}, item})
			}
		}
	}
	root := updates.SigstoreRootSHA256
	out = append(out, link{modules.Download{URL: updates.SigstoreTUF + "/targets/" + root + ".trusted_root.json", SHA256: root}, "checking Sigstore's signatures"})
	slices.SortFunc(out, func(a, b link) int { return strings.Compare(a.URL+"\n"+a.by, b.URL+"\n"+b.by) })
	return slices.CompactFunc(out, func(a, b link) bool { return a.URL == b.URL }), nil
}

// checker looks whether files are still where they were.
type checker struct {
	client *http.Client
	// waits are the pauses before what isn't found is looked for again, as
	// servers are busy or broken for a while now and then.
	waits []time.Duration
	log   io.Writer
}

// perServer is how long the files of one server are looked for at most,
// before the rest of them wait for the next look. PECL's takes up to a
// quarter of a minute for each.
const perServer = 20 * time.Minute

// gone returns the links whose files aren't there, with the reason.
func (c *checker) gone(ctx context.Context, links []link) (map[link]error, error) {
	all := len(links)
	for round := 0; ; round++ {
		// A server is asked for one file at a time: PECL's, which has half of
		// them, answers some with an error when it's asked for several.
		servers := map[string][]int{}
		for i, l := range links {
			host := ""
			if u, err := url.Parse(l.URL); err == nil {
				host = u.Host
			}
			servers[host] = append(servers[host], i)
		}
		errs := make([]error, len(links))
		var wg sync.WaitGroup
		for _, files := range servers {
			wg.Go(func() {
				ctx, cancel := context.WithTimeout(ctx, perServer)
				defer cancel()
				for _, i := range files {
					errs[i] = c.look(ctx, links[i])
				}
			})
		}
		wg.Wait()
		left := map[link]error{}
		for i, err := range errs {
			if err != nil {
				left[links[i]] = err
			}
		}
		if len(left) == 0 || round == len(c.waits) || ctx.Err() != nil {
			return left, ctx.Err()
		}
		fmt.Fprintf(c.log, "%d of %d aren't found; looking again in %s\n", len(left), all, c.waits[round])
		select {
		case <-ctx.Done():
			return left, ctx.Err()
		case <-time.After(c.waits[round]):
		}
		links = slices.Collect(maps.Keys(left))
	}
}

// look makes sure that a link's file is at one of its addresses.
func (c *checker) look(ctx context.Context, l link) error {
	err := c.ask(ctx, l.URL, l.Size)
	if err == nil || l.Moved == "" {
		return err
	}
	if moved := c.ask(ctx, l.Moved, l.Size); moved != nil {
		return fmt.Errorf("%w, and at %s %w", err, l.Moved, moved)
	}
	return nil
}

// ask asks an address for the first byte of its file, and compares the
// file's size, if it's known, with the one pinned.
func (c *checker) ask(ctx context.Context, address string, size int64) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Range", "bytes=0-0")
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	has := resp.ContentLength
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusPartialContent:
		_, total, _ := strings.Cut(resp.Header.Get("Content-Range"), "/")
		if has, err = strconv.ParseInt(total, 10, 64); err != nil {
			has = -1
		}
	case http.StatusNotFound, http.StatusGone:
		return errors.New("nothing is there any more")
	default:
		return fmt.Errorf("the server answers %s", resp.Status)
	}
	if size > 0 && has >= 0 && has != size {
		return fmt.Errorf("there is another file, of %d bytes and not %d", has, size)
	}
	return nil
}

// linkMark is the mark of the issue about files that can't be fetched, of
// which there is one.
const linkMark = "<!-- pinned downloads: "

// tellGone keeps the issue about the files that can't be fetched. run is the
// page of the run that looked.
func tellGone(ctx context.Context, hub *github, gone map[link]error, run string) error {
	issues, err := hub.issues(ctx, linkMark)
	if err != nil {
		return err
	}
	const about = "all"
	i, ok := issues[about]
	if len(gone) == 0 {
		if !ok {
			return nil
		}
		return errors.Join(hub.comment(ctx, i.Number, "All of them are there again, or not needed any more."), hub.change(ctx, i.Number, map[string]string{"state": "closed"}))
	}
	title := "A download that Racksail pins can't be fetched"
	if len(gone) > 1 {
		title = fmt.Sprintf("%d downloads that Racksail pins can't be fetched", len(gone))
	}
	body := linkMark + about + ` -->
Racksail pins the versions of what servers download, and these files can't be fetched any more, or aren't the same:

` + listGone(gone) + `
[That run](` + run + `) looked for each several times, over more than an hour. What needs one of them can't be installed until it's pinned at another address or in another version. This is looked at again every day, and the issue closes once all of them are there.
`
	if ok {
		return hub.change(ctx, i.Number, map[string]string{"title": title, "body": body})
	}
	return hub.open(ctx, title, body)
}

// listGone lists the files that can't be fetched, in Markdown.
func listGone(gone map[link]error) string {
	var out []string
	for l, why := range gone {
		out = append(out, fmt.Sprintf("- %s for %s: %s\n", l.URL, l.by, shorten(why.Error(), 300)))
	}
	slices.Sort(out)
	return strings.Join(out, "")
}
