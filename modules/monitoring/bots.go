package monitoring

import (
	"context"
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The bots view shows who crawls a site, by the classes the edge tells
// clients apart by, and changes what the edge does with each: the site's
// bot rules, which the web module gives the edge's routes, and its
// robots.txt. A change is a change of the site, previewed and undone as
// any other.

// Bot actions, as the edge takes them.
const (
	botAllow = "allow"
	botLimit = "limit"
	botBlock = "block"
)

// BotRules are a site's rules for bots, as web.site keeps them.
type BotRules struct {
	Search    string `json:"search,omitempty" enum:",allow,limit,block" doc:"Search engines such as Google and Bing: allow, limit or block; allowed when left out"`
	AI        string `json:"ai,omitempty" enum:",allow,limit,block" doc:"AI crawlers, which collect pages for training and answering questions: allow, limit or block; allowed when left out. Racksail knows many by their user agents but not every one; the site's rules can add others"`
	Other     string `json:"other,omitempty" enum:",allow,limit,block" doc:"Other automated clients, such as scrapers and scripts: allow, limit or block; allowed when left out"`
	PerMinute int    `json:"perMinute,omitempty" minimum:"0" maximum:"100000" doc:"How many requests a minute one address of a limited class may make; 60 when left out"`
}

// RobotsRule is what a site's robots.txt is, as web.site keeps it.
type RobotsRule struct {
	Mode    string `json:"mode,omitempty" enum:",site,block-ai,block-all,custom" doc:"site serves the site's own file, block-ai keeps AI crawlers out, block-all keeps every crawler out, custom serves its content"`
	Content string `json:"content,omitempty" maxLength:"65536" doc:"The robots.txt served in custom mode"`
}

// BotTraffic is what one class of client, or one bot, asked of a site.
type BotTraffic struct {
	Class    string  `json:"class" enum:"human,search,ai,other" doc:"The class of client the edge told it apart as"`
	Name     string  `json:"name,omitempty" doc:"The bot's name, from its user agent; left out for a whole class"`
	Requests int64   `json:"requests" doc:"Requests it made"`
	Bytes    int64   `json:"bytes" doc:"What it was sent, in bytes"`
	Share    float64 `json:"share" doc:"Its share of every request to the site, in percent"`
}

// BotPoint is a site's requests by people and by bots over a day.
type BotPoint struct {
	T      int64 `json:"t" doc:"When the day starts, in milliseconds since 1970"`
	Human  int64 `json:"human" doc:"Requests from people"`
	Search int64 `json:"search" doc:"Requests from search engines"`
	AI     int64 `json:"ai" doc:"Requests from AI crawlers"`
	Other  int64 `json:"other" doc:"Requests from other automated clients"`
}

// SiteBots is who crawls a site and what the edge does with them.
type SiteBots struct {
	Site    store.ID     `json:"site" doc:"The site"`
	From    time.Time    `json:"from" doc:"Where the range starts"`
	To      time.Time    `json:"to" doc:"Where the range ends"`
	Classes []BotTraffic `json:"classes" doc:"Requests by class of client"`
	Bots    []BotTraffic `json:"bots" doc:"The bots that asked the most"`
	Series  []BotPoint   `json:"series" doc:"Requests by class of client, by day"`
	Rules   BotRules     `json:"rules" doc:"What the edge does with each class of bot now"`
	Robots  RobotsRule   `json:"robots" doc:"What the site's robots.txt is now"`
	// Revision is the site's, for changing its rules from what was shown.
	Revision int64 `json:"revision" doc:"The site's revision, to change its rules against"`
}

// siteBots reads who crawls a site.
func (m *Module) siteBots(ctx context.Context, ds *dataStore, st site, from, to time.Time) (SiteBots, error) {
	out := SiteBots{Site: st.ID, From: from, To: to, Classes: []BotTraffic{}, Bots: []BotTraffic{}, Series: []BotPoint{}}
	if st.Rules.Bots != nil {
		out.Rules = *st.Rules.Bots
	}
	if st.Rules.Robots != nil {
		out.Robots = RobotsRule{Mode: st.Rules.Robots.Mode}
	}
	if st.raw != nil {
		out.Revision = st.raw.Revision
	}
	fromDay, toDay := from.UTC().Format(time.DateOnly), to.Add(-time.Nanosecond).UTC().Format(time.DateOnly)
	rows, err := ds.db.Reader().QueryContext(ctx, `SELECT day, dim, key, hits, bytes FROM monitoring_site_days
		WHERE site = ? AND dim IN (?, ?) AND day >= ? AND day <= ?`, string(st.ID), DimBotClass, DimBot, fromDay, toDay)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	classes := map[string]*BotTraffic{}
	bots := map[string]*BotTraffic{}
	days := map[string]*BotPoint{}
	var total int64
	for rows.Next() {
		var day, dim, key string
		var hits, bytes int64
		if err := rows.Scan(&day, &dim, &key, &hits, &bytes); err != nil {
			return out, err
		}
		if dim == DimBotClass {
			c, ok := classes[key]
			if !ok {
				c = &BotTraffic{Class: key}
				classes[key] = c
			}
			c.Requests += hits
			c.Bytes += bytes
			total += hits
			p, ok := days[day]
			if !ok {
				t, _ := time.Parse(time.DateOnly, day)
				p = &BotPoint{T: t.UnixMilli()}
				days[day] = p
			}
			switch key {
			case string(edge.BotHuman):
				p.Human += hits
			case string(edge.BotSearch):
				p.Search += hits
			case string(edge.BotAI):
				p.AI += hits
			default:
				p.Other += hits
			}
			continue
		}
		class, name, _ := strings.Cut(key, "|")
		b, ok := bots[key]
		if !ok {
			b = &BotTraffic{Class: class, Name: name}
			bots[key] = b
		}
		b.Requests += hits
		b.Bytes += bytes
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	share := func(n int64) float64 {
		if total == 0 {
			return 0
		}
		return float64(int(float64(n)*1000/float64(total))) / 10
	}
	for _, class := range []string{string(edge.BotHuman), string(edge.BotSearch), string(edge.BotAI), string(edge.BotOther)} {
		c := classes[class]
		if c == nil {
			c = &BotTraffic{Class: class}
		}
		c.Share = share(c.Requests)
		out.Classes = append(out.Classes, *c)
	}
	for _, b := range bots {
		b.Share = share(b.Requests)
		out.Bots = append(out.Bots, *b)
	}
	sort.Slice(out.Bots, func(i, j int) bool {
		if out.Bots[i].Requests != out.Bots[j].Requests {
			return out.Bots[i].Requests > out.Bots[j].Requests
		}
		return out.Bots[i].Name < out.Bots[j].Name
	})
	if len(out.Bots) > 30 {
		out.Bots = out.Bots[:30]
	}
	for _, p := range days {
		out.Series = append(out.Series, *p)
	}
	sort.Slice(out.Series, func(i, j int) bool { return out.Series[i].T < out.Series[j].T })
	return out, nil
}

// BotsChange is what to do with a site's bots.
type BotsChange struct {
	Rules BotRules `json:"rules" doc:"What the edge does with each class of bot"`
	// Robots, when set, changes the site's robots.txt mode; custom
	// content stays as the site has it.
	Robots string `json:"robots,omitempty" enum:",site,block-ai,block-all" doc:"The robots.txt to serve: site for the site's own, block-ai to keep AI crawlers out, block-all to keep every crawler out; unchanged when left out"`
	// Revision, when set, is the site's revision the change was made
	// against.
	Revision int64 `json:"revision,omitempty" doc:"The site's revision the change was made against; a newer one refuses the change with a conflict"`
}

// botsChangeRequest turns a change of a site's bots into a change of the
// site's spec, leaving everything else of it as it is.
func botsChangeRequest(r *store.Resource, in BotsChange) (changeset.Request, error) {
	var fields []i18n.FieldError
	for path, v := range map[string]string{"rules.search": in.Rules.Search, "rules.ai": in.Rules.AI, "rules.other": in.Rules.Other} {
		if v != "" && v != botAllow && v != botLimit && v != botBlock {
			fields = append(fields, badField(path, "use allow, limit or block"))
		}
	}
	if err := invalid(fields); err != nil {
		return changeset.Request{}, err
	}
	var spec map[string]any
	if err := json.Unmarshal(r.Spec, &spec); err != nil {
		return changeset.Request{}, err
	}
	rules, _ := spec["rules"].(map[string]any)
	if rules == nil {
		rules = map[string]any{}
	}
	before, _ := json.Marshal(rules)
	bots := map[string]any{}
	for k, v := range map[string]string{"search": in.Rules.Search, "ai": in.Rules.AI, "other": in.Rules.Other} {
		if v != "" && v != botAllow {
			bots[k] = v
		}
	}
	if in.Rules.PerMinute > 0 && len(bots) > 0 {
		bots["perMinute"] = in.Rules.PerMinute
	}
	// The bots the site's rules add to the classes stay counted in them.
	if old, _ := rules["bots"].(map[string]any); old["userAgents"] != nil {
		bots["userAgents"] = old["userAgents"]
	}
	if len(bots) == 0 {
		delete(rules, "bots")
	} else {
		rules["bots"] = bots
	}
	if in.Robots != "" {
		robots, _ := rules["robots"].(map[string]any)
		if robots == nil {
			robots = map[string]any{}
		}
		if in.Robots == "site" {
			delete(rules, "robots")
		} else {
			robots["mode"] = in.Robots
			delete(robots, "content")
			rules["robots"] = robots
		}
	}
	after, _ := json.Marshal(rules)
	var a, b any
	_ = json.Unmarshal(before, &a)
	_ = json.Unmarshal(after, &b)
	if reflect.DeepEqual(a, b) {
		return changeset.Request{}, ErrBotsNoChange.New()
	}
	if len(rules) == 0 {
		delete(spec, "rules")
	} else {
		spec["rules"] = rules
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return changeset.Request{}, err
	}
	name, _ := spec["name"].(string)
	title := "Change what the edge does with bots"
	if name != "" {
		title += " on " + name
	}
	return changeset.Request{Title: title, Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: webSiteKind, ID: r.ID, Spec: raw, Revision: in.Revision,
	}}}, nil
}
