package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/help"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

type docSearchInput struct {
	Q     string `query:"q" required:"true" minLength:"1" maxLength:"300" doc:"What to look for"`
	Limit int    `query:"limit" minimum:"1" maximum:"20" default:"8" doc:"How many sections to answer with at most"`
}

type docSearchOutput struct {
	Body struct {
		Items []help.DocHit `json:"items" doc:"The sections that match, best first"`
	}
}

// registerHelp adds the search of the documentation the panel carries,
// which its help searches in the index the assistant searches too.
func (s *Server) registerHelp() {
	op := huma.Operation{
		OperationID: "searchDocs", Method: http.MethodGet, Path: Prefix + "/docs", Tags: []string{"System"}, Security: Protected,
		Summary: "Search the documentation",
		Description: "Searches Racksail's documentation, which the panel carries, with SQLite's full-text search, and answers with the sections " +
			"that match, best first, with their addresses on the documentation site. The panel's help searches with it, whether the assistant " +
			"is on or not, in the index the assistant searches.",
	}
	// The documentation is the same for everyone, and published besides,
	// so it needs nothing more than a sign-in.
	Describe(&op, Info{Operation: "search-docs", Risk: store.RiskRead})
	huma.Register(s.api, op, func(ctx context.Context, in *docSearchInput) (*docSearchOutput, error) {
		if _, err := Actor(ctx); err != nil {
			return nil, err
		}
		hits, err := help.Docs().Search(ctx, in.Q, in.Limit)
		if err != nil {
			return nil, err
		}
		out := &docSearchOutput{}
		out.Body.Items = hits
		if out.Body.Items == nil {
			out.Body.Items = []help.DocHit{}
		}
		return out, nil
	})
}
