package web

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/a-h/templ"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/agent"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/app"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/chat"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/jobs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/llm"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/llm/providers"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/web/views"
)

// Chat job log steps. The chat stream reads them back.
const (
	chatKind       = "ai.ask"
	chatToolStep   = "tool"
	chatErrorStep  = "tool-error"
	chatAnswerStep = "answer"
	maxQuestion    = 4000
	maxLiveText    = 256 << 10
	// liveTextEvery throttles the streamed answer text.
	liveTextEvery = 120 * time.Millisecond
)

func (s *Server) chatStore(ctx context.Context) (*chat.Store, error) {
	db, err := s.app.DB(ctx)
	if err != nil {
		return nil, err
	}
	return chat.NewStore(db), nil
}

func chatMessage(m chat.Message) views.ChatMessage {
	v := views.ChatMessage{ID: m.ID, Role: m.Role, Text: m.Content, Model: m.Model, Created: m.Created, Steps: viewSteps(m.Steps)}
	if m.Role == chat.RoleAssistant {
		v.HTML = views.Markdown(m.Content)
	}
	return v
}

// pendingChatJob finds the job still answering in a conversation.
func (s *Server) pendingChatJob(ctx context.Context, conversationID string) string {
	runner, err := s.app.Jobs(ctx)
	if err != nil {
		return ""
	}
	for _, st := range []jobs.Status{jobs.StatusRunning, jobs.StatusPending} {
		list, err := runner.List(ctx, jobs.ListOptions{Kind: chatKind, Status: st, Limit: 50})
		if err != nil {
			continue
		}
		for i := range list {
			j := &list[i]
			if j.Ref == chatRef+conversationID {
				return j.ID
			}
		}
	}
	return ""
}

func (s *Server) askPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	cs, err := s.chatStore(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	opts, def := s.providerOptions()
	v := views.ChatView{Targets: s.scanTargets(ctx), Providers: opts, Provider: def, NoProvider: len(opts) == 0, Target: r.URL.Query().Get("target")}
	if v.Target == "" {
		if name, err := s.currentLab(r); err == nil {
			v.Target = app.LabTargetPrefix + name
		}
	}
	if pid := r.URL.Query().Get("problem"); pid != "" {
		if ps, _, err := s.app.AIOpsStores(ctx); err == nil {
			if p, err := ps.Get(ctx, pid); err == nil {
				v.Target = p.Target
				v.Prefill = "What is the root cause of \"" + p.Title + "\", and how do I fix it?"
			}
		}
	}
	if q := r.URL.Query().Get("q"); q != "" {
		v.Prefill = q
	}
	id := r.PathValue("id")
	convs, err := cs.List(ctx, 60)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	for _, c := range convs {
		v.Conversations = append(v.Conversations, views.ConversationRow{ID: c.ID, Title: c.Title, Target: c.Target, Updated: c.Updated, Active: c.ID == id})
	}
	title := "Ask AI"
	var crumbs []views.Crumb
	if id != "" {
		c, msgs, err := cs.Get(ctx, id)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		cv := &views.ConversationView{ID: c.ID, Title: c.Title, Target: c.Target, Provider: c.Provider, PendingJob: s.pendingChatJob(ctx, c.ID)}
		for _, m := range msgs {
			cv.Messages = append(cv.Messages, chatMessage(m))
		}
		v.Current = cv
		if _, ok := s.app.Config().AI.Providers[c.Provider]; ok {
			v.Provider = c.Provider
		}
		title, crumbs = c.Title, []views.Crumb{{Label: "Ask AI", Href: "/ask"}, {Label: views.ShortID(c.ID)}}
	}
	s.render(w, r, http.StatusOK, views.AskPage(s.page(r, title, "ask", crumbs...), v))
}

// validTarget reports whether a target ID names a lab or attached cluster.
func (s *Server) validTarget(ctx context.Context, id string) bool {
	if name, ok := strings.CutPrefix(id, app.ClusterTargetPrefix); ok {
		_, ok := s.app.Config().Targets[name]
		return ok
	}
	name, ok := strings.CutPrefix(id, app.LabTargetPrefix)
	if !ok {
		return false
	}
	labList := s.labs(ctx)
	for i := range labList {
		l := &labList[i]
		if l.Name == name {
			return true
		}
	}
	return false
}

// ask records a question and starts the agent as a job; the answer
// streams into the page from /events/chat/{job}.
func (s *Server) ask(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	question := strings.TrimSpace(r.PostFormValue("question"))
	switch {
	case question == "":
		s.fail(w, r, errdefs.New(errdefs.KindInvalidArgument, "type a question"))
		return
	case utf8.RuneCountInString(question) > maxQuestion:
		s.fail(w, r, errdefs.Newf(errdefs.KindInvalidArgument, "the question is too long (at most %d characters)", maxQuestion))
		return
	}
	provider := r.PostFormValue("provider")
	if _, _, err := providers.Resolve(s.app.Config().AI, provider); err != nil {
		s.fail(w, r, err)
		return
	}
	cs, err := s.chatStore(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var (
		conv    chat.Conversation
		history []llm.Message
		created bool
	)
	if id := r.PostFormValue("conversation"); id != "" {
		c, msgs, err := cs.Get(ctx, id)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if s.pendingChatJob(ctx, c.ID) != "" {
			s.fail(w, r, errdefs.WithHint(errdefs.New(errdefs.KindConflict, "the agent is still answering the last question"), "wait for it, or cancel its job"))
			return
		}
		conv, history = c, chat.History(msgs)
	} else {
		target := r.PostFormValue("target")
		if !s.validTarget(ctx, target) {
			s.fail(w, r, errdefs.WithHint(errdefs.Newf(errdefs.KindInvalidArgument, "unknown target %q", target), "pick a running lab or an attached cluster"))
			return
		}
		if conv, err = cs.Create(ctx, target, provider, question); err != nil {
			s.fail(w, r, err)
			return
		}
		created = true
	}
	if _, err := cs.Append(ctx, conv.ID, chat.Message{Role: chat.RoleUser, Content: question}); err != nil {
		s.fail(w, r, err)
		return
	}
	runner, err := s.app.Jobs(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	live := newLiveText()
	labName := ""
	if name, ok := strings.CutPrefix(conv.Target, app.LabTargetPrefix); ok {
		labName = name
	}
	job, err := runner.Start(ctx, jobs.Spec{Kind: chatKind, Lab: labName, Ref: chatRef + conv.ID}, func(ctx context.Context, rep *jobs.Reporter) error {
		defer func() {
			live.finish()
			time.AfterFunc(time.Minute, func() { s.chatText.Delete(rep.JobID()) })
		}()
		return s.answer(ctx, rep, cs, conv, provider, question, history, live)
	})
	s.audit(ctx, conv.Target, chatKind, map[string]any{"conversation": conv.ID, "provider": provider}, err)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.chatText.Store(job.ID, live)
	if !isHTMX(r) {
		http.Redirect(w, r, "/ask/"+conv.ID, http.StatusSeeOther)
		return
	}
	newID := ""
	if created {
		// The first answer replaces the empty state.
		newID = conv.ID
		w.Header().Set("HX-Retarget", "#chat-log")
		w.Header().Set("HX-Reswap", "innerHTML")
		w.Header().Set("HX-Push-Url", "/ask/"+conv.ID)
	}
	s.render(w, r, http.StatusOK, views.ChatPending(question, job.ID, newID))
}

// answer runs the agent for one question and stores its answer (or the
// error) in the conversation.
func (s *Server) answer(ctx context.Context, rep *jobs.Reporter, cs *chat.Store, conv chat.Conversation, provider, question string, history []llm.Message, live *liveText) error {
	var (
		mu    sync.Mutex
		steps []chat.Step
	)
	store := context.WithoutCancel(ctx)
	finish := func(m chat.Message, err error) error {
		mu.Lock()
		m.Steps = steps
		mu.Unlock()
		saved, aerr := cs.Append(store, conv.ID, m)
		if aerr != nil {
			return errors.Join(err, aerr)
		}
		rep.Info(chatAnswerStep, saved.ID)
		return err
	}
	failed := func(err error) error { return finish(chat.Message{Role: chat.RoleError, Content: err.Error()}, err) }

	t, err := s.app.TargetByID(ctx, conv.Target)
	if err != nil {
		return failed(err)
	}
	_, as, err := s.app.AIOpsStores(ctx)
	if err != nil {
		return failed(err)
	}
	id, err := as.StartAnalysis(ctx, agent.Analysis{Target: t.ID, Question: question, Provider: provider, Model: "-"})
	if err != nil {
		return failed(err)
	}
	ag, err := s.app.NewAgent(ctx, t, provider, "agent:"+id, as.Approver(id), 0)
	if err != nil {
		_ = as.FinishAnalysis(store, id, nil, err)
		return failed(err)
	}
	_ = as.SetAnalysisProvider(ctx, id, ag.Provider.Name(), ag.Provider.Model())
	rep.Infof("ai", "asking %s (%s) about %s", ag.Provider.Name(), ag.Provider.Model(), t.ID)
	ag.OnEvent = func(e agent.Event) {
		switch e.Kind {
		case "text":
			live.write(e.Text)
		case "tool_call":
			args := compactArgs(e.Args)
			mu.Lock()
			steps = append(steps, chat.Step{Tool: e.Tool, Args: args})
			mu.Unlock()
			live.reset() // text before a tool call is the model thinking aloud
			rep.Info(chatToolStep, strings.TrimSpace(e.Tool+" "+args))
		case "tool_result":
			if e.IsError {
				mu.Lock()
				markStepError(steps, e.Tool)
				mu.Unlock()
				rep.Warn(chatErrorStep, e.Tool+" "+firstLine(e.Text))
			} else if strings.HasPrefix(e.Text, "Proposed change") {
				rep.Warn("approval", "a change was proposed: review it under Approvals")
			}
		}
	}
	run, err := ag.Ask(ctx, question, history)
	_ = as.FinishAnalysis(store, id, run, err)
	if err != nil {
		return failed(err)
	}
	return finish(chat.Message{Role: chat.RoleAssistant, Content: run.Answer, Model: run.Model}, nil)
}

// markStepError flags the latest call of a tool as failed.
func markStepError(steps []chat.Step, tool string) {
	for i := len(steps) - 1; i >= 0; i-- {
		if steps[i].Tool == tool && !steps[i].Error {
			steps[i].Error = true
			return
		}
	}
}

func viewSteps(steps []chat.Step) []views.ChatStep {
	out := make([]views.ChatStep, 0, len(steps))
	for _, st := range steps {
		out = append(out, views.ChatStep{Tool: st.Tool, Args: st.Args, Error: st.Error})
	}
	return out
}

// chatEvents streams an answer: "steps" (the tool calls so far), "text"
// (the answer as it is written), then "answer" (the stored, rendered
// message) and "done". Each event carries the whole part it replaces.
func (s *Server) chatEvents(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	runner, err := s.app.Jobs(ctx)
	if err != nil {
		http.Error(w, err.Error(), errdefs.HTTPStatus(err))
		return
	}
	id := r.PathValue("job")
	job, err := runner.Get(ctx, id)
	if err != nil || job.Kind != chatKind {
		http.NotFound(w, r)
		return
	}
	cs, err := s.chatStore(ctx)
	if err != nil {
		http.Error(w, err.Error(), errdefs.HTTPStatus(err))
		return
	}
	sse := newSSEStream(w)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	if v, ok := s.chatText.Load(id); ok {
		wg.Go(func() { streamLiveText(ctx, sse, v.(*liveText), stop) })
	}
	var (
		steps    []chat.Step
		answered bool
	)
	job, err = runner.Follow(ctx, id, func(e jobs.Event) error {
		switch e.Step {
		case chatToolStep:
			tool, args, _ := strings.Cut(e.Message, " ")
			steps = append(steps, chat.Step{Tool: tool, Args: args})
		case chatErrorStep:
			tool, _, _ := strings.Cut(e.Message, " ")
			markStepError(steps, tool)
		case chatAnswerStep:
			answered = true
			return sse.component(ctx, "answer", s.storedAnswer(ctx, cs, strings.TrimPrefix(job.Ref, chatRef), e.Message))
		default:
			return nil
		}
		return sse.component(ctx, "steps", views.ChatStepLines(viewSteps(steps)))
	})
	close(stop)
	wg.Wait()
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			s.log.Debug("chat stream ended", "job", id, "err", err)
		}
		return
	}
	if !answered {
		msg := or(job.Error, "the agent stopped without an answer")
		_ = sse.component(ctx, "answer", views.ChatAnswer("", "", msg))
	}
	_ = sse.send("done", "done")
}

// storedAnswer renders the message an answer job saved.
func (s *Server) storedAnswer(ctx context.Context, cs *chat.Store, conversationID, messageID string) templ.Component {
	_, msgs, err := cs.Get(ctx, conversationID)
	if err != nil {
		return views.ChatAnswer("", "", err.Error())
	}
	for _, m := range msgs {
		if m.ID != messageID {
			continue
		}
		if m.Role == chat.RoleError {
			return views.ChatAnswer("", "", m.Content)
		}
		return views.ChatAnswer(views.Markdown(m.Content), m.Model, "")
	}
	return views.ChatAnswer("", "", "the answer was not saved")
}

func streamLiveText(ctx context.Context, sse *sseStream, lt *liveText, stop <-chan struct{}) {
	sent := -1
	for {
		text, version, wake, done := lt.snapshot()
		if version != sent {
			if sse.send("text", templ.EscapeString(text)) != nil {
				return
			}
			sent = version
		}
		if done {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-stop:
			return
		case <-wake:
		}
		select {
		case <-ctx.Done():
			return
		case <-stop:
			return
		case <-time.After(liveTextEvery):
		}
	}
}

func (s *Server) deleteConversation(w http.ResponseWriter, r *http.Request) {
	cs, err := s.chatStore(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	err = cs.Delete(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	redirect := "refresh"
	if strings.HasSuffix(r.Header.Get("HX-Current-URL"), "/ask/"+r.PathValue("id")) {
		redirect = "/ask"
	}
	s.done(w, r, toast{Title: "Conversation deleted"}, redirect)
}

/* ---------- live text ---------- */

// liveText is an answer being written, shared between the job writing it
// and the streams showing it.
type liveText struct {
	mu      sync.Mutex
	text    strings.Builder
	version int
	done    bool
	wake    chan struct{}
}

func newLiveText() *liveText { return &liveText{wake: make(chan struct{})} }

func (t *liveText) write(d string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.done || t.text.Len()+len(d) > maxLiveText {
		return
	}
	t.text.WriteString(d)
	t.bump()
}

func (t *liveText) reset() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.text.Len() > 0 {
		t.text.Reset()
		t.bump()
	}
}

func (t *liveText) finish() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.done {
		t.done = true
		t.bump()
	}
}

// bump wakes the streams; t.mu is held.
func (t *liveText) bump() {
	t.version++
	close(t.wake)
	t.wake = make(chan struct{})
}

func (t *liveText) snapshot() (text string, version int, wake <-chan struct{}, done bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.text.String(), t.version, t.wake, t.done
}

/* ---------- SSE ---------- */

// sseStream writes Server-Sent Events from several goroutines.
type sseStream struct {
	mu sync.Mutex
	w  http.ResponseWriter
	rc *http.ResponseController
}

func newSSEStream(w http.ResponseWriter) *sseStream {
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{}) // streams outlive the server's write timeout
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_ = rc.Flush()
	return &sseStream{w: w, rc: rc}
}

func (s *sseStream) send(event, data string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := writeSSE(s.w, event, data); err != nil {
		return err
	}
	return s.rc.Flush()
}

func (s *sseStream) component(ctx context.Context, event string, c templ.Component) error {
	var buf bytes.Buffer
	if err := c.Render(ctx, &buf); err != nil {
		return err
	}
	return s.send(event, buf.String())
}
