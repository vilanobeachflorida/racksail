// Command addon is the chat notifier, a small example of observe hooks
// built with the Go SDK. It posts to Slack and Discord rooms, through their
// incoming webhooks, when a site is deployed and when a backup doesn't
// succeed. The rooms are resources of chat.room, a kind the add-on adds,
// so people add and change them as they do anything else in the panel.
// A webhook's address is all it takes to post to its room, so it is a
// secret field of the room: the panel keeps it as one of the room's
// secrets, and the add-on reads it when it posts.
//
// Observe hooks can't hold a change up: the panel calls them once it is
// done, and the SDK answers at once and posts in the background. Run by
// hand, the add-on listens on the socket --socket names, and "manifest"
// prints its addon.yaml.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	addon "github.com/vilanobeachflorida/racksail/sdk/go"
)

// version is the add-on's version, as in its addon.yaml in the catalog;
// releases set it from there.
var version = "1.0.0"

// RoomKind is the kind of the rooms the add-on posts to.
const RoomKind = "chat.room"

// The events a room can ask for.
const (
	EventDeploys = "deploys"
	EventBackups = "backups"
)

// The webhooks' addresses: Slack's and Discord's incoming webhooks, which
// are also the only hosts the add-on may reach.
const (
	slackHooks   = "https://hooks.slack.com/services/"
	discordHooks = "https://discord.com/api/webhooks/"
)

// Room is a room's settings. URL holds the reference to the secret that
// holds the webhook's address.
type Room struct {
	URL    string   `json:"url"`
	Events []string `json:"events"`
}

type notifier struct {
	a      *addon.Addon
	client *http.Client
}

func main() { chatNotifier(&http.Client{Timeout: 10 * time.Second}).Main() }

// chatNotifier returns the add-on, posting with client.
func chatNotifier(client *http.Client) *addon.Addon {
	a := addon.New(addon.Manifest{
		ID:      "chat-notifier",
		Name:    "Chat notifier",
		Version: version,
		License: "AGPL-3.0-or-later",
		Source:  "https://github.com/vilanobeachflorida/racksail/tree/main/addons/chat-notifier",
		Author:  "Racksail maintainers",
		Description: "Posts to Slack and Discord rooms when a site is deployed and when a backup doesn't succeed. " +
			"A small example of observe hooks.",
		Permissions: addon.Permissions{
			Read: []addon.DataScope{{Kind: "web.site", Fields: []string{"domains"}}, {Kind: RoomKind}},
			// Only to read the rooms' webhooks: with no more than the
			// domains of sites, it reads none of theirs.
			Secrets:   true,
			Network:   []string{"hooks.slack.com", "discord.com"},
			Resources: &addon.Resources{CPU: "5%", MemoryMB: 32},
		},
	})
	n := &notifier{a: a, client: client}
	a.Kind(addon.KindDecl{
		Name: RoomKind, Prefix: "room", Scope: addon.ScopeServer, Title: "Chat room", Plural: "chat-rooms",
		Description: "A Slack or Discord room the chat notifier posts to, by the room's incoming webhook. " +
			"The webhook's address is all it takes to post there, so the panel keeps it as a secret.",
		Secrets: []string{"url"},
		Schema: map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"required":             []string{"url", "events"},
			"properties": map[string]any{
				"url": map[string]any{
					"type": "string", "maxLength": 500,
					"pattern":     `^https://(hooks\.slack\.com/services|discord\.com/api/webhooks)/[A-Za-z0-9/_-]+$`,
					"description": "The room's incoming webhook, from Slack or Discord",
				},
				"events": map[string]any{
					"type": "array", "minItems": 1, "uniqueItems": true,
					"items":       map[string]any{"enum": []string{EventDeploys, EventBackups}},
					"description": "What to post about: deploys of sites, and backups that don't succeed",
				},
			},
		},
	}, rooms{})
	a.Observe(addon.Hook{Point: "web.site.deploy.applied"}, n.deployed)
	a.Observe(addon.Hook{Point: "backups.run.after"}, n.backedUp)
	return a
}

// rooms plans and applies rooms, which are only settings the add-on reads
// when it posts, so they need no steps. The panel checks a webhook's
// address against the kind's schema as it keeps it, so a room's settings
// only hold a reference to it here.
type rooms struct{}

func (rooms) Plan(_ context.Context, c *addon.KindCall) (addon.KindPlan, error) {
	if c.Resource.Deleted {
		return addon.KindPlan{}, nil
	}
	var r Room
	if err := c.DecodeSpec(&r); err != nil {
		return addon.KindPlan{}, err
	}
	if r.URL == "" {
		return addon.KindPlan{}, addon.Invalid("the room has no webhook")
	}
	return addon.KindPlan{}, nil
}

func (rooms) Apply(context.Context, *addon.KindCall) (addon.KindApplied, error) {
	return addon.KindApplied{}, nil
}

// site is what the add-on may read of a site.
type site struct {
	Domains []struct {
		Name string `json:"name"`
	} `json:"domains"`
}

func (n *notifier) deployed(ctx context.Context, c *addon.ObserveCall) error {
	var errs []error
	for _, ch := range c.About() {
		var s site
		json.Unmarshal(ch.After, &s)
		name := ch.ID
		if len(s.Domains) > 0 {
			name = s.Domains[0].Name
		}
		text := name + " was deployed."
		if c.Actor != nil && c.Actor.Name != "" {
			text = fmt.Sprintf("%s was deployed by %s.", name, c.Actor.Name)
		}
		errs = append(errs, n.post(ctx, EventDeploys, text))
	}
	return errors.Join(errs...)
}

// backup is what the panel says of a backup at backups.run.after.
type backup struct {
	Name   string `json:"name"`
	Record *struct {
		Outcome string `json:"outcome"`
		Message string `json:"message"`
	} `json:"record"`
}

func (n *notifier) backedUp(ctx context.Context, c *addon.ObserveCall) error {
	var b backup
	if err := c.DecodeData(&b); err != nil {
		return err
	}
	if b.Record == nil {
		return nil
	}
	var text string
	switch b.Record.Outcome {
	case "failed":
		text = fmt.Sprintf("The backup %s failed.", b.Name)
	case "partial":
		text = fmt.Sprintf("The backup %s only partly succeeded.", b.Name)
	case "held":
		text = fmt.Sprintf("The backup %s was held back.", b.Name)
	default:
		return nil
	}
	if msg := strings.TrimSpace(b.Record.Message); msg != "" {
		text += " " + msg
	}
	return n.post(ctx, EventBackups, text)
}

// post sends text to every room that asked for event.
func (n *notifier) post(ctx context.Context, event, text string) error {
	if n.a.Panel == nil {
		return errors.New("the add-on has no connection to the panel to read its rooms from")
	}
	list, err := n.a.Panel.All(ctx, RoomKind, addon.ListOptions{})
	if err != nil {
		return fmt.Errorf("listing the rooms: %w", err)
	}
	var errs []error
	for _, res := range list {
		var r Room
		if err := res.DecodeSpec(&r); err != nil || !slices.Contains(r.Events, event) {
			continue
		}
		hook, err := n.a.Panel.Secret(ctx, r.URL)
		if err != nil {
			errs = append(errs, fmt.Errorf("reading the webhook of %s: %w", res.ID, err))
			continue
		}
		if err := n.send(ctx, hook, text); err != nil {
			errs = append(errs, fmt.Errorf("posting to %s: %w", res.ID, err))
		}
	}
	return errors.Join(errs...)
}

// send posts text to a webhook, in the shape its service takes. What goes
// wrong never names the webhook, which is the room's secret.
func (n *notifier) send(ctx context.Context, hook, text string) error {
	var body any
	switch {
	case strings.HasPrefix(hook, slackHooks):
		body = map[string]string{"text": text}
	case strings.HasPrefix(hook, discordHooks):
		body = map[string]any{"content": text, "allowed_mentions": map[string]any{"parse": []string{}}}
	default:
		return errors.New("the webhook isn't a Slack or Discord incoming webhook")
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, hook, bytes.NewReader(raw))
	if err != nil {
		return errors.New("the webhook isn't an address")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := n.client.Do(req)
	if err != nil {
		// The client's errors name the address.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("the webhook answered %s: %s", resp.Status, strings.TrimSpace(string(detail)))
	}
	return nil
}
