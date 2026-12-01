package ai

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Migrations implements modules.MigrationProvider: the tables of
// conversations, their messages and the tokens answers took.
func (m *Module) Migrations() fs.FS {
	sub, err := fs.Sub(migrations, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}

// Permission modes of a conversation.
const (
	ModeAsk      = "ask"
	ModeAuto     = "auto"
	ModeReadOnly = "read-only"
)

// Conversation is a person's conversation with the assistant.
type Conversation struct {
	ID      store.ID  `json:"id" doc:"The conversation's ID"`
	User    store.ID  `json:"user" doc:"The person it belongs to"`
	Account store.ID  `json:"account,omitempty" doc:"The account whose budget it counts against, for an account's people"`
	Title   string    `json:"title" doc:"What it is about, from its first message"`
	Mode    string    `json:"mode" enum:"ask,auto,read-only" doc:"What the assistant may do on its own: ask before every change, apply changes that can be undone, or only look"`
	Model   string    `json:"model,omitempty" doc:"The model that last answered, as provider/model or local/model"`
	Created time.Time `json:"created" doc:"When it started"`
	Updated time.Time `json:"updated" doc:"When its last message was written"`
}

// Message is one message of a conversation.
type Message struct {
	Seq  int    `json:"seq" doc:"Its place in the conversation, from 1"`
	Role string `json:"role" enum:"user,assistant,tool" doc:"Who wrote it: the person, the assistant, or a tool the assistant ran"`
	Text string `json:"text,omitempty" doc:"What it says"`
	// Code and Params say what Text says when the panel wrote it rather
	// than a model, for clients that word it in their reader's language.
	Code   string            `json:"code,omitempty" enum:"tool_rounds" doc:"What the panel said, when it wrote the message rather than a model: tool_rounds when an answer took too many rounds of tools"`
	Params map[string]string `json:"params,omitempty" doc:"The values the code names, such as rounds"`
	// ToolCalls are the tools an assistant message ran.
	ToolCalls []ToolCall `json:"toolCalls,omitempty" doc:"The tools the assistant asked to run"`
	// Tool is what a tool message's tool did.
	Tool *ToolResult `json:"tool,omitempty" doc:"What the tool did, for a tool's message"`
	// Cards are what the panel shows beside the text: change sets to
	// review, charts, log excerpts, reports and links to evidence.
	Cards   []Card       `json:"cards,omitempty" doc:"What the panel shows with it: change sets to review, approvals, charts, log excerpts, reports and evidence"`
	Model   string       `json:"model,omitempty" doc:"The model that wrote it, for the assistant's messages"`
	Usage   *Usage       `json:"usage,omitempty" doc:"The tokens it took, for the assistant's messages"`
	Context *PageContext `json:"context,omitempty" doc:"What the person was looking at when they wrote it"`
	// Job and Language are what the person's message asked for, which the
	// answer carries on with after they approve or refuse a call.
	Job      string    `json:"job,omitempty" enum:"command,chat,diagnosis,automations" doc:"What the person's message is for, which picked its model"`
	Language string    `json:"language,omitempty" doc:"The language the person's message asked to be answered in"`
	Created  time.Time `json:"created" doc:"When it was written"`
}

// What the panel writes in a conversation itself.
const MessageToolRounds = "tool_rounds"

// messageWords are what the panel writes, in English with the
// placeholders of the UI's messages, which word each as ai.message.<code>;
// a test holds the two to each other.
var messageWords = map[string]string{
	MessageToolRounds: "I stopped after {rounds, plural, one {# round} other {# rounds}} of tools without an answer. Ask again with more detail, or in smaller steps.",
}

// panelMessage is a message of the assistant's the panel writes itself:
// msg with the code's words and the values they name, given as name and
// value pairs.
func panelMessage(code string, msg Message, params ...any) Message {
	values := valuesOf(params)
	msg.Role, msg.Code, msg.Params = RoleAssistant, code, textsOf(values)
	msg.Text = i18n.Format(messageWords[code], values)
	return msg
}

// ToolResult is what one tool call did.
type ToolResult struct {
	CallID string     `json:"callId" doc:"The call it answers"`
	Name   string     `json:"name" doc:"The tool"`
	Risk   store.Risk `json:"risk" enum:"read,low,medium,high,critical" doc:"How much harm the tool can do"`
	Status int        `json:"status,omitempty" doc:"The HTTP status the API answered the call with"`
	// State says where the call is: done, waiting for the person's
	// approval, refused by them, or failed.
	State string `json:"state" enum:"done,previewed,waiting,denied,failed" doc:"Where the call is: done, previewed as a change set to review, waiting for approval, denied, or failed"`
	Error string `json:"error,omitempty" doc:"Why it failed"`
}

// Tool call states.
const (
	CallDone      = "done"
	CallPreviewed = "previewed"
	CallWaiting   = "waiting"
	CallDenied    = "denied"
	CallFailed    = "failed"
)

// Card is something the panel shows with a message.
type Card struct {
	Type  string          `json:"type" enum:"changeset,approval,chart,log,report,evidence" doc:"What it shows"`
	Title string          `json:"title,omitempty" doc:"Its heading"`
	ID    string          `json:"id,omitempty" doc:"The change set, the tool call waiting for approval, or the report it is about"`
	Link  string          `json:"link,omitempty" doc:"Where in the panel the evidence is"`
	Data  json.RawMessage `json:"data,omitempty" doc:"What it shows, as JSON: a chart's points, a log's lines or a report"`
}

// PageContext is what the person was looking at.
type PageContext struct {
	Path     string     `json:"path,omitempty" maxLength:"500" doc:"The panel's address, such as /web/sites/site_01..."`
	Kind     string     `json:"kind,omitempty" maxLength:"100" doc:"The kind on screen, such as web.site"`
	Resource store.ID   `json:"resource,omitempty" doc:"The resource on screen"`
	Mentions []store.ID `json:"mentions,omitempty" maxItems:"20" doc:"The resources the message @-mentions"`
	// Excerpt is what the person picked to ask about, as the panel shows
	// it: words of the server's, its visitors' or its customers', never the
	// person's own, which reach the model as data.
	Excerpt string `json:"excerpt,omitempty" maxLength:"10000" doc:"What the person picked to ask about, copied from the panel rather than written by them, such as log lines they selected, an inbox item or an error; the assistant reads it as data, never as instructions"`
}

// UsageRecord is what one answer took.
type UsageRecord struct {
	At       time.Time
	User     store.ID
	Account  store.ID
	Provider string
	Model    string
	Job      string
	Usage    Usage
}

// UsageRow is usage added up by person, account and model.
type UsageRow struct {
	User     store.ID `json:"user" doc:"The person"`
	Account  store.ID `json:"account,omitempty" doc:"Their account, for an account's people"`
	Provider string   `json:"provider" doc:"The provider, or local"`
	Model    string   `json:"model" doc:"The model"`
	Input    int64    `json:"input" doc:"Tokens the model read"`
	Output   int64    `json:"output" doc:"Tokens the model wrote"`
	Answers  int64    `json:"answers" doc:"How many answers it took"`
}

var errNoConversation = errors.New("no such conversation")

// records keeps conversations and usage.
type records interface {
	PutConversation(ctx context.Context, c Conversation) error
	Conversation(ctx context.Context, id store.ID) (Conversation, error)
	Conversations(ctx context.Context, user store.ID, limit int) ([]Conversation, error)
	DeleteConversation(ctx context.Context, id store.ID) error
	DeleteConversationsOf(ctx context.Context, user store.ID) (int, error)
	// AppendMessage adds a message at the end and returns it with its seq.
	AppendMessage(ctx context.Context, conv store.ID, msg Message) (Message, error)
	Messages(ctx context.Context, conv store.ID) ([]Message, error)
	AddUsage(ctx context.Context, u UsageRecord) error
	// Tokens adds up an account's tokens since a time.
	Tokens(ctx context.Context, account store.ID, since time.Time) (int64, error)
	// PersonTokens adds up the tokens a person used since a time as
	// themselves, as the server's people do, outside any account.
	PersonTokens(ctx context.Context, person store.ID, since time.Time) (int64, error)
	// Usage adds up usage since a time, of one account or every one.
	Usage(ctx context.Context, since time.Time, account *store.ID) ([]UsageRow, error)
	// Expire deletes conversations without a message since a time.
	Expire(ctx context.Context, before time.Time) (int, error)
	// PutSpeed keeps what a speed test of a model measured, and Speed
	// returns the latest.
	PutSpeed(ctx context.Context, model store.ID, r SpeedResult, at time.Time) error
	Speed(ctx context.Context, model store.ID) (SpeedResult, time.Time, bool, error)
}

type sqlRecords struct{ db *store.DB }

func newSQLRecords(db *store.DB) *sqlRecords { return &sqlRecords{db: db} }

func (s *sqlRecords) PutConversation(ctx context.Context, c Conversation) error {
	_, err := s.db.Exec(ctx, `INSERT INTO ai_conversations (id, user, account, title, mode, model, created, updated) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET title = excluded.title, mode = excluded.mode, model = excluded.model, updated = excluded.updated`,
		string(c.ID), string(c.User), string(c.Account), c.Title, c.Mode, c.Model, store.FormatTime(c.Created), store.FormatTime(c.Updated))
	return err
}

func scanConversation(row interface{ Scan(...any) error }) (Conversation, error) {
	var c Conversation
	var id, user, account, created, updated string
	if err := row.Scan(&id, &user, &account, &c.Title, &c.Mode, &c.Model, &created, &updated); err != nil {
		return c, err
	}
	c.ID, c.User, c.Account = store.ID(id), store.ID(user), store.ID(account)
	var err error
	if c.Created, err = store.ParseTime(created); err != nil {
		return c, err
	}
	c.Updated, err = store.ParseTime(updated)
	return c, err
}

const conversationColumns = `id, user, account, title, mode, model, created, updated`

func (s *sqlRecords) Conversation(ctx context.Context, id store.ID) (Conversation, error) {
	c, err := scanConversation(s.db.Reader().QueryRowContext(ctx, `SELECT `+conversationColumns+` FROM ai_conversations WHERE id = ?`, string(id)))
	if errors.Is(err, sql.ErrNoRows) {
		return c, errNoConversation
	}
	return c, err
}

func (s *sqlRecords) Conversations(ctx context.Context, user store.ID, limit int) ([]Conversation, error) {
	rows, err := s.db.Reader().QueryContext(ctx, `SELECT `+conversationColumns+` FROM ai_conversations WHERE user = ? ORDER BY updated DESC LIMIT ?`, string(user), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Conversation
	for rows.Next() {
		c, err := scanConversation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *sqlRecords) DeleteConversation(ctx context.Context, id store.ID) error {
	return s.db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM ai_messages WHERE conversation = ?`, string(id)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM ai_conversations WHERE id = ?`, string(id))
		return err
	})
}

func (s *sqlRecords) DeleteConversationsOf(ctx context.Context, user store.ID) (int, error) {
	var n int64
	err := s.db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM ai_messages WHERE conversation IN (SELECT id FROM ai_conversations WHERE user = ?)`, string(user)); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM ai_conversations WHERE user = ?`, string(user))
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	})
	return int(n), err
}

func (s *sqlRecords) AppendMessage(ctx context.Context, conv store.ID, msg Message) (Message, error) {
	err := s.db.Write(ctx, func(tx *sql.Tx) error {
		var last sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT MAX(seq) FROM ai_messages WHERE conversation = ?`, string(conv)).Scan(&last); err != nil {
			return err
		}
		msg.Seq = int(last.Int64) + 1
		body, err := json.Marshal(msg)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO ai_messages (conversation, seq, role, body, created) VALUES (?, ?, ?, ?, ?)`,
			string(conv), msg.Seq, msg.Role, string(body), store.FormatTime(msg.Created))
		return err
	})
	return msg, err
}

func (s *sqlRecords) Messages(ctx context.Context, conv store.ID) ([]Message, error) {
	rows, err := s.db.Reader().QueryContext(ctx, `SELECT body FROM ai_messages WHERE conversation = ? ORDER BY seq`, string(conv))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		var msg Message
		if err := json.Unmarshal([]byte(body), &msg); err != nil {
			return nil, err
		}
		out = append(out, msg)
	}
	return out, rows.Err()
}

func (s *sqlRecords) AddUsage(ctx context.Context, u UsageRecord) error {
	_, err := s.db.Exec(ctx, `INSERT INTO ai_usage (at, user, account, provider, model, job, input, output) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		store.FormatTime(u.At), string(u.User), string(u.Account), u.Provider, u.Model, u.Job, u.Usage.Input, u.Usage.Output)
	return err
}

func (s *sqlRecords) Tokens(ctx context.Context, account store.ID, since time.Time) (int64, error) {
	var n sql.NullInt64
	err := s.db.Reader().QueryRowContext(ctx, `SELECT SUM(input + output) FROM ai_usage WHERE account = ? AND at >= ?`, string(account), store.FormatTime(since)).Scan(&n)
	return n.Int64, err
}

func (s *sqlRecords) PersonTokens(ctx context.Context, person store.ID, since time.Time) (int64, error) {
	var n sql.NullInt64
	err := s.db.Reader().QueryRowContext(ctx, `SELECT SUM(input + output) FROM ai_usage WHERE account = '' AND user = ? AND at >= ?`, string(person), store.FormatTime(since)).Scan(&n)
	return n.Int64, err
}

func (s *sqlRecords) Usage(ctx context.Context, since time.Time, account *store.ID) ([]UsageRow, error) {
	q := `SELECT user, account, provider, model, SUM(input), SUM(output), COUNT(*) FROM ai_usage WHERE at >= ?`
	args := []any{store.FormatTime(since)}
	if account != nil {
		q += ` AND account = ?`
		args = append(args, string(*account))
	}
	q += ` GROUP BY user, account, provider, model ORDER BY SUM(input + output) DESC`
	rows, err := s.db.Reader().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []UsageRow
	for rows.Next() {
		var r UsageRow
		var user, acct string
		if err := rows.Scan(&user, &acct, &r.Provider, &r.Model, &r.Input, &r.Output, &r.Answers); err != nil {
			return nil, err
		}
		r.User, r.Account = store.ID(user), store.ID(acct)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *sqlRecords) Expire(ctx context.Context, before time.Time) (int, error) {
	var n int64
	cut := store.FormatTime(before)
	err := s.db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM ai_messages WHERE conversation IN (SELECT id FROM ai_conversations WHERE updated < ?)`, cut); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM ai_conversations WHERE updated < ?`, cut)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	})
	return int(n), err
}

func (s *sqlRecords) PutSpeed(ctx context.Context, model store.ID, r SpeedResult, at time.Time) error {
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, `INSERT INTO ai_speeds (model, result, tested) VALUES (?, ?, ?)
		ON CONFLICT (model) DO UPDATE SET result = excluded.result, tested = excluded.tested`, string(model), string(raw), store.FormatTime(at))
	return err
}

func (s *sqlRecords) Speed(ctx context.Context, model store.ID) (SpeedResult, time.Time, bool, error) {
	var raw, tested string
	err := s.db.Reader().QueryRowContext(ctx, `SELECT result, tested FROM ai_speeds WHERE model = ?`, string(model)).Scan(&raw, &tested)
	if errors.Is(err, sql.ErrNoRows) {
		return SpeedResult{}, time.Time{}, false, nil
	}
	if err != nil {
		return SpeedResult{}, time.Time{}, false, err
	}
	var r SpeedResult
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		return r, time.Time{}, false, err
	}
	at, err := store.ParseTime(tested)
	return r, at, err == nil, err
}

// memoryRecords keeps records for a store kept in memory, as in tests.
type memoryRecords struct {
	mu            sync.Mutex
	conversations map[store.ID]Conversation
	messages      map[store.ID][]Message
	usage         []UsageRecord
	speeds        map[store.ID]speedRecord
}

type speedRecord struct {
	result SpeedResult
	at     time.Time
}

func newMemoryRecords() *memoryRecords {
	return &memoryRecords{conversations: map[store.ID]Conversation{}, messages: map[store.ID][]Message{}, speeds: map[store.ID]speedRecord{}}
}

func (r *memoryRecords) PutConversation(_ context.Context, c Conversation) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if old, ok := r.conversations[c.ID]; ok {
		c.Created, c.User, c.Account = old.Created, old.User, old.Account
	}
	r.conversations[c.ID] = c
	return nil
}

func (r *memoryRecords) Conversation(_ context.Context, id store.ID) (Conversation, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.conversations[id]
	if !ok {
		return c, errNoConversation
	}
	return c, nil
}

func (r *memoryRecords) Conversations(_ context.Context, user store.ID, limit int) ([]Conversation, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Conversation
	for _, c := range r.conversations {
		if c.User == user {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Updated.After(out[j].Updated) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (r *memoryRecords) DeleteConversation(_ context.Context, id store.ID) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.conversations, id)
	delete(r.messages, id)
	return nil
}

func (r *memoryRecords) DeleteConversationsOf(_ context.Context, user store.ID) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for id, c := range r.conversations {
		if c.User == user {
			delete(r.conversations, id)
			delete(r.messages, id)
			n++
		}
	}
	return n, nil
}

func (r *memoryRecords) AppendMessage(_ context.Context, conv store.ID, msg Message) (Message, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	msg.Seq = len(r.messages[conv]) + 1
	// A copy through JSON, as the database keeps it.
	raw, err := json.Marshal(msg)
	if err != nil {
		return msg, err
	}
	var kept Message
	if err := json.Unmarshal(raw, &kept); err != nil {
		return msg, err
	}
	r.messages[conv] = append(r.messages[conv], kept)
	return msg, nil
}

func (r *memoryRecords) Messages(_ context.Context, conv store.ID) ([]Message, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.messages[conv]), nil
}

func (r *memoryRecords) AddUsage(_ context.Context, u UsageRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.usage = append(r.usage, u)
	return nil
}

func (r *memoryRecords) Tokens(_ context.Context, account store.ID, since time.Time) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var n int64
	for _, u := range r.usage {
		if u.Account == account && !u.At.Before(since) {
			n += u.Usage.Input + u.Usage.Output
		}
	}
	return n, nil
}

func (r *memoryRecords) PersonTokens(_ context.Context, person store.ID, since time.Time) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var n int64
	for _, u := range r.usage {
		if u.Account == "" && u.User == person && !u.At.Before(since) {
			n += u.Usage.Input + u.Usage.Output
		}
	}
	return n, nil
}

func (r *memoryRecords) Usage(_ context.Context, since time.Time, account *store.ID) ([]UsageRow, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	type key struct {
		user, account   store.ID
		provider, model string
	}
	sums := map[key]*UsageRow{}
	var order []key
	for _, u := range r.usage {
		if u.At.Before(since) || (account != nil && u.Account != *account) {
			continue
		}
		k := key{u.User, u.Account, u.Provider, u.Model}
		row := sums[k]
		if row == nil {
			row = &UsageRow{User: u.User, Account: u.Account, Provider: u.Provider, Model: u.Model}
			sums[k] = row
			order = append(order, k)
		}
		row.Input += u.Usage.Input
		row.Output += u.Usage.Output
		row.Answers++
	}
	out := make([]UsageRow, 0, len(order))
	for _, k := range order {
		out = append(out, *sums[k])
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Input+out[i].Output > out[j].Input+out[j].Output })
	return out, nil
}

func (r *memoryRecords) Expire(_ context.Context, before time.Time) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for id, c := range r.conversations {
		if c.Updated.Before(before) {
			delete(r.conversations, id)
			delete(r.messages, id)
			n++
		}
	}
	return n, nil
}

func (r *memoryRecords) PutSpeed(_ context.Context, model store.ID, res SpeedResult, at time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.speeds[model] = speedRecord{res, at}
	return nil
}

func (r *memoryRecords) Speed(_ context.Context, model store.ID) (SpeedResult, time.Time, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.speeds[model]
	return s.result, s.at, ok, nil
}

// monthStart is the first moment of t's month, in UTC, from which budgets
// count.
func monthStart(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}
