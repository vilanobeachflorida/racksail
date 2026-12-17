package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// github talks to GitHub's API about one repository.
type github struct {
	client *http.Client
	// api is where the API answers, and repo the repository, such as
	// vilanobeachflorida/racksail.
	api, repo, token string
	// pause is how long it waits before it asks again what GitHub didn't
	// answer.
	pause time.Duration
}

// do calls the API at a path below the repository's and decodes the answer
// into out, unless that is nil. It asks up to three times when GitHub is in
// trouble, but says things only once, since what went wrong may have been
// the answer alone.
func (g *github) do(ctx context.Context, method, path string, in, out any) error {
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return err
		}
	}
	for try := 1; ; try++ {
		again, err := g.once(ctx, method, path, body, out)
		if err == nil || !again || method != http.MethodGet || try == 3 {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(time.Duration(try) * g.pause):
		}
	}
}

// once calls the API, and reports whether asking again may help.
func (g *github) once(ctx context.Context, method, path string, body []byte, out any) (again bool, err error) {
	req, err := http.NewRequestWithContext(ctx, method, g.api+"/repos/"+g.repo+path, bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if g.token != "" {
		req.Header.Set("Authorization", "Bearer "+g.token)
	}
	resp, err := g.client.Do(req)
	if err != nil {
		return true, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return true, fmt.Errorf("%s %s: %w", method, path, err)
	}
	if resp.StatusCode/100 != 2 {
		return resp.StatusCode >= 500, fmt.Errorf("%s %s: GitHub answered %s: %s", method, path, resp.Status, shorten(string(data), 300))
	}
	if out == nil {
		return false, nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return false, fmt.Errorf("%s %s: %w", method, path, err)
	}
	return false, nil
}

// pulls lists the open pull requests by their branch.
func (g *github) pulls(ctx context.Context) (map[string]int, error) {
	out := map[string]int{}
	for page := 1; ; page++ {
		var pulls []struct {
			Number int `json:"number"`
			Head   struct {
				Ref  string `json:"ref"`
				Repo *struct {
					FullName string `json:"full_name"`
				} `json:"repo"`
			} `json:"head"`
		}
		if err := g.do(ctx, http.MethodGet, fmt.Sprintf("/pulls?state=open&per_page=100&page=%d", page), nil, &pulls); err != nil {
			return nil, err
		}
		for _, p := range pulls {
			if p.Head.Repo != nil && p.Head.Repo.FullName == g.repo {
				out[p.Head.Ref] = p.Number
			}
		}
		if len(pulls) < 100 {
			return out, nil
		}
	}
}

// appeared tells since when a branch is there, or the zero time when GitHub
// doesn't know. Pushes to it later change nothing about that.
func (g *github) appeared(ctx context.Context, branch string) (time.Time, error) {
	var created []struct {
		Timestamp time.Time `json:"timestamp"`
	}
	// The newest comes first, and a branch that was removed and came back
	// has another one.
	query := url.Values{"ref": {"refs/heads/" + branch}, "activity_type": {"branch_creation"}, "per_page": {"1"}}
	if err := g.do(ctx, http.MethodGet, "/activity?"+query.Encode(), nil, &created); err != nil || len(created) == 0 {
		return time.Time{}, err
	}
	return created[0].Timestamp, nil
}

// failures counts how often an update failed, which a status on its commit
// says each time.
func (g *github) failures(ctx context.Context, commit string) (int, error) {
	var statuses []struct {
		Context string `json:"context"`
		State   string `json:"state"`
	}
	if err := g.do(ctx, http.MethodGet, "/commits/"+commit+"/statuses?per_page=100", nil, &statuses); err != nil {
		return 0, err
	}
	n := 0
	for _, s := range statuses {
		if s.Context == statusName && s.State == "failure" {
			n++
		}
	}
	return n, nil
}

// status says on an update's commit how it went: state is success or
// failure, and link where to read more.
func (g *github) status(ctx context.Context, commit, state, text, link string) error {
	return g.do(ctx, http.MethodPost, "/statuses/"+commit, map[string]string{
		// GitHub takes 140 characters at most.
		"context": statusName, "state": state, "description": shorten(text, 140), "target_url": link,
	}, nil)
}

// issue is an issue that the command opened.
type issue struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	Body   string `json:"body"`
}

// issues lists the open issues with a mark by what they are about, such as
// the item whose update fails. Each names that behind the mark, in a comment
// its page doesn't show, and only a bot's count, as anyone may write such a
// comment into theirs.
func (g *github) issues(ctx context.Context, mark string) (map[string]issue, error) {
	out := map[string]issue{}
	for page := 1; ; page++ {
		var issues []struct {
			issue
			User struct {
				Type string `json:"type"`
			} `json:"user"`
		}
		if err := g.do(ctx, http.MethodGet, fmt.Sprintf("/issues?state=open&per_page=100&page=%d", page), nil, &issues); err != nil {
			return nil, err
		}
		for _, i := range issues {
			if i.User.Type != "Bot" {
				continue
			}
			if _, rest, ok := strings.Cut(i.Body, mark); ok {
				about, _, _ := strings.Cut(rest, " ")
				out[about] = i.issue
			}
		}
		if len(issues) < 100 {
			return out, nil
		}
	}
}

// open opens an issue, and change changes one.
func (g *github) open(ctx context.Context, title, body string) error {
	return g.do(ctx, http.MethodPost, "/issues", map[string]string{"title": title, "body": body}, nil)
}

func (g *github) change(ctx context.Context, number int, to map[string]string) error {
	return g.do(ctx, http.MethodPatch, fmt.Sprintf("/issues/%d", number), to, nil)
}

// comment comments on an issue or a pull request.
func (g *github) comment(ctx context.Context, number int, text string) error {
	return g.do(ctx, http.MethodPost, fmt.Sprintf("/issues/%d/comments", number), map[string]string{"body": text}, nil)
}

// start starts a workflow on main.
func (g *github) start(ctx context.Context, workflow string) error {
	return g.do(ctx, http.MethodPost, "/actions/workflows/"+url.PathEscape(workflow)+"/dispatches", map[string]string{"ref": "main"}, nil)
}

// shorten puts text on one line of at most n characters.
func shorten(text string, n int) string {
	r := []rune(strings.Join(strings.Fields(text), " "))
	if len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return string(r)
}
