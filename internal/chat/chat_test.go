package chat

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/llm"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/store"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "hangar.db"), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	s := NewStore(db)
	tick := time.Date(2026, 10, 21, 9, 0, 0, 0, time.UTC)
	s.now = func() time.Time { tick = tick.Add(time.Second); return tick }
	return s
}

func TestConversations(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	ctx := t.Context()
	long := strings.Repeat("why is podinfo slow ", 10)
	a, err := s.Create(ctx, "lab/dev", "copilot", long)
	if err != nil {
		t.Fatal(err)
	}
	if len([]rune(a.Title)) != maxTitle || !strings.HasSuffix(a.Title, "…") {
		t.Fatalf("title = %q", a.Title)
	}
	b, err := s.Create(ctx, "cluster/prod", "", "  which pods restarted?  ")
	if err != nil || b.Title != "which pods restarted?" {
		t.Fatalf("b = %+v, %v", b, err)
	}
	if _, err := s.Append(ctx, a.ID, Message{Role: RoleUser, Content: "q1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append(ctx, a.ID, Message{Role: RoleAssistant, Content: "a1", Model: "gpt-5-mini", Steps: []Step{{Tool: "logs", Args: "pod=web"}, {Tool: "describe", Error: true}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append(ctx, a.ID, Message{Role: "system", Content: "x"}); !errdefs.Is(err, errdefs.KindInvalidArgument) {
		t.Fatalf("bad role = %v", err)
	}
	if _, err := s.Append(ctx, "ghost", Message{Role: RoleUser, Content: "x"}); !errdefs.IsNotFound(err) {
		t.Fatalf("unknown conversation = %v", err)
	}
	c, msgs, err := s.Get(ctx, a.ID)
	if err != nil || c.ID != a.ID || len(msgs) != 2 || msgs[1].Steps[1].Tool != "describe" || !msgs[1].Steps[1].Error || msgs[1].Model != "gpt-5-mini" {
		t.Fatalf("get = %+v %+v %v", c, msgs, err)
	}
	list, err := s.List(ctx, 10)
	if err != nil || len(list) != 2 || list[0].ID != a.ID {
		t.Fatalf("list = %+v, %v (most recently updated first)", list, err)
	}
	if err := s.Delete(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Get(ctx, a.ID); !errdefs.IsNotFound(err) {
		t.Fatalf("after delete = %v", err)
	}
	if err := s.Delete(ctx, a.ID); !errdefs.IsNotFound(err) {
		t.Fatalf("delete twice = %v", err)
	}
}

func TestHistory(t *testing.T) {
	t.Parallel()
	var msgs []Message
	for i := range 10 {
		msgs = append(msgs, Message{Role: RoleUser, Content: fmt.Sprint("q", i)}, Message{Role: RoleAssistant, Content: fmt.Sprint("a", i)})
		if i == 3 {
			msgs = append(msgs, Message{Role: RoleError, Content: "boom"})
		}
	}
	h := History(msgs)
	if len(h) != maxHistory || h[0].Role != llm.RoleUser || h[0].Content != "q4" || h[len(h)-1].Content != "a9" {
		t.Fatalf("history = %+v", h)
	}
	for _, m := range h {
		if m.Content == "boom" {
			t.Fatal("errors are not context")
		}
	}
	if h := History([]Message{{Role: RoleAssistant, Content: "orphan"}}); len(h) != 0 {
		t.Fatalf("history must start with a question: %+v", h)
	}
}
