// Package chat stores conversations with the AI agent from the dashboard's
// Ask page, so they survive restarts and can continue where they left off.
package chat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/idgen"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/llm"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/store"
)

// Roles of a message.
const (
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleError     = "error"
)

// Conversation is a thread of questions about one target.
type Conversation struct {
	ID       string    `json:"id"`
	Title    string    `json:"title"`
	Target   string    `json:"target"`
	Provider string    `json:"provider,omitempty"`
	Created  time.Time `json:"created"`
	Updated  time.Time `json:"updated"`
}

// Step is a tool call the agent made while answering.
type Step struct {
	Tool  string `json:"tool"`
	Args  string `json:"args,omitempty"`
	Error bool   `json:"error,omitempty"`
}

// Message is one turn.
type Message struct {
	ID      string    `json:"id"`
	Role    string    `json:"role"`
	Content string    `json:"content"`
	Steps   []Step    `json:"steps,omitempty"`
	Model   string    `json:"model,omitempty"`
	Created time.Time `json:"created"`
}

// maxTitle bounds conversation titles (the first question).
const maxTitle = 80

// Store persists conversations in hangar's database.
type Store struct {
	db  *store.DB
	now func() time.Time
}

// NewStore returns a Store.
func NewStore(db *store.DB) *Store { return &Store{db: db, now: time.Now} }

// Create starts a conversation titled after its first question.
func (s *Store) Create(ctx context.Context, target, provider, question string) (Conversation, error) {
	now := s.now()
	c := Conversation{ID: idgen.NewAt(now), Title: title(question), Target: target, Provider: provider, Created: now, Updated: now}
	_, err := s.db.Writer().ExecContext(ctx, `INSERT INTO conversations (id, title, target, provider, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`,
		c.ID, c.Title, c.Target, c.Provider, store.Millis(now), store.Millis(now))
	return c, err
}

func title(q string) string {
	q = strings.Join(strings.Fields(q), " ")
	if r := []rune(q); len(r) > maxTitle {
		q = string(r[:maxTitle-1]) + "…"
	}
	if q == "" {
		q = "New conversation"
	}
	return q
}

// Append adds a message and touches the conversation.
func (s *Store) Append(ctx context.Context, conversationID string, m Message) (Message, error) {
	switch m.Role {
	case RoleUser, RoleAssistant, RoleError:
	default:
		return Message{}, errdefs.Newf(errdefs.KindInvalidArgument, "invalid role %q", m.Role)
	}
	now := s.now()
	if m.ID == "" {
		m.ID = idgen.NewAt(now)
	}
	if m.Created.IsZero() {
		m.Created = now
	}
	steps, err := json.Marshal(m.Steps)
	if err != nil {
		return Message{}, err
	}
	err = s.db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE conversations SET updated_at = ? WHERE id = ?`, store.Millis(now), conversationID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return errdefs.Newf(errdefs.KindNotFound, "conversation %s not found", conversationID)
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO messages (id, conversation_id, role, content, steps, model, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			m.ID, conversationID, m.Role, m.Content, string(steps), m.Model, store.Millis(m.Created))
		return err
	})
	return m, err
}

// Get returns a conversation and its messages, oldest first.
func (s *Store) Get(ctx context.Context, id string) (Conversation, []Message, error) {
	var c Conversation
	var created, updated int64
	err := s.db.Reader().QueryRowContext(ctx, `SELECT id, title, target, provider, created_at, updated_at FROM conversations WHERE id = ?`, id).
		Scan(&c.ID, &c.Title, &c.Target, &c.Provider, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return Conversation{}, nil, errdefs.Newf(errdefs.KindNotFound, "conversation %s not found", id)
	}
	if err != nil {
		return Conversation{}, nil, err
	}
	c.Created, c.Updated = store.FromMillis(created), store.FromMillis(updated)
	rows, err := s.db.Reader().QueryContext(ctx, `SELECT id, role, content, steps, model, created_at FROM messages WHERE conversation_id = ? ORDER BY created_at, id`, id)
	if err != nil {
		return Conversation{}, nil, err
	}
	defer func() { _ = rows.Close() }()
	var msgs []Message
	for rows.Next() {
		var m Message
		var steps string
		var at int64
		if err := rows.Scan(&m.ID, &m.Role, &m.Content, &steps, &m.Model, &at); err != nil {
			return Conversation{}, nil, err
		}
		_ = json.Unmarshal([]byte(steps), &m.Steps)
		m.Created = store.FromMillis(at)
		msgs = append(msgs, m)
	}
	return c, msgs, rows.Err()
}

// List returns conversations, most recent first.
func (s *Store) List(ctx context.Context, limit int) ([]Conversation, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.Reader().QueryContext(ctx, `SELECT id, title, target, provider, created_at, updated_at FROM conversations ORDER BY updated_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Conversation
	for rows.Next() {
		var c Conversation
		var created, updated int64
		if err := rows.Scan(&c.ID, &c.Title, &c.Target, &c.Provider, &created, &updated); err != nil {
			return nil, err
		}
		c.Created, c.Updated = store.FromMillis(created), store.FromMillis(updated)
		out = append(out, c)
	}
	return out, rows.Err()
}

// Delete removes a conversation and its messages.
func (s *Store) Delete(ctx context.Context, id string) error {
	res, err := s.db.Writer().ExecContext(ctx, `DELETE FROM conversations WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errdefs.Newf(errdefs.KindNotFound, "conversation %s not found", id)
	}
	return nil
}

// maxHistory bounds the earlier turns sent with a new question.
const maxHistory = 12

// History turns earlier messages into model context: questions and
// answers only, the most recent maxHistory of them.
func History(msgs []Message) []llm.Message {
	var out []llm.Message
	for _, m := range msgs {
		switch m.Role {
		case RoleUser:
			out = append(out, llm.Message{Role: llm.RoleUser, Content: m.Content})
		case RoleAssistant:
			out = append(out, llm.Message{Role: llm.RoleAssistant, Content: m.Content})
		}
	}
	if len(out) > maxHistory {
		out = out[len(out)-maxHistory:]
	}
	// A conversation must start with a question.
	for len(out) > 0 && out[0].Role != llm.RoleUser {
		out = out[1:]
	}
	return out
}
