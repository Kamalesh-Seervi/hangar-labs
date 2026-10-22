package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/a-h/templ"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/doctor"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/jobs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/lab"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/version"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/web/views"
)

/* ---------- Jobs ---------- */

func toJobRow(j *jobs.Job) views.JobRow {
	row := views.JobRow{ID: j.ID, Kind: j.Kind, Lab: j.Lab, Status: string(j.Status), Progress: int(j.Progress * 100), Created: j.CreatedAt, Error: j.Error}
	if j.Kind == consoleKind {
		row.Command = strings.TrimPrefix(j.Ref, consoleRef)
	}
	if !j.StartedAt.IsZero() {
		end := j.FinishedAt
		if end.IsZero() {
			end = time.Now()
		}
		row.Duration = end.Sub(j.StartedAt).Round(time.Second).String()
	}
	return row
}

func (s *Server) jobRows(ctx context.Context, o jobs.ListOptions) []views.JobRow {
	runner, err := s.app.Jobs(ctx)
	if err != nil {
		return nil
	}
	list, err := runner.List(ctx, o)
	if err != nil {
		return nil
	}
	rows := make([]views.JobRow, 0, len(list))
	for i := range list {
		rows = append(rows, toJobRow(&list[i]))
	}
	return rows
}

func (s *Server) jobsPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.URL.Query()
	v := views.JobsView{Kind: q.Get("kind"), Lab: q.Get("lab"), Status: q.Get("status")}
	v.Rows = s.jobRows(ctx, jobs.ListOptions{Kind: v.Kind, Lab: v.Lab, Status: jobs.Status(v.Status), Limit: 200})
	for i := range v.Rows {
		j := &v.Rows[i]
		switch j.Status {
		case string(jobs.StatusRunning), string(jobs.StatusPending):
			v.Running++
		case string(jobs.StatusFailed):
			v.Failed++
		}
	}
	v.All = len(v.Rows)
	kinds, labs := map[string]bool{}, map[string]bool{}
	jobList := s.jobRows(ctx, jobs.ListOptions{Limit: 500})
	for i := range jobList {
		j := &jobList[i]
		kinds[j.Kind] = true
		if j.Lab != "" {
			labs[j.Lab] = true
		}
	}
	v.Kinds, v.Labs = sortedKeys(kinds), sortedKeys(labs)
	s.render(w, r, http.StatusOK, views.JobsPage(s.page(r, "Jobs", "jobs"), v))
}

func logLine(e jobs.Event, console bool) views.LogLineView {
	l := views.LogLineView{Time: e.At.Local().Format("15:04:05"), Level: string(e.Level), Step: e.Step, Message: e.Message}
	if console && e.Step == consoleOutStep {
		l.HTML = views.ANSI(e.Message)
	}
	if e.Step == consoleCmdStep {
		l.Level = "cmd"
	}
	return l
}

func (s *Server) jobPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	runner, err := s.app.Jobs(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	id := r.PathValue("id")
	job, err := runner.Get(ctx, id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	evs, err := runner.Events(ctx, id, 0, 0)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	v := views.JobView{
		ID: job.ID, Kind: job.Kind, Lab: job.Lab, Status: string(job.Status), Progress: int(job.Progress * 100),
		Error: job.Error, Created: job.CreatedAt, Terminal: job.Status.Terminal(),
	}
	switch {
	case strings.HasPrefix(job.Ref, problemRef):
		v.Link, v.LinkLabel = "/problems/"+strings.TrimPrefix(job.Ref, problemRef), "Open the problem"
	case strings.HasPrefix(job.Ref, chatRef):
		v.Link, v.LinkLabel = "/ask/"+strings.TrimPrefix(job.Ref, chatRef), "Open the conversation"
	}
	console := job.Kind == consoleKind
	for _, e := range evs {
		v.Lines = append(v.Lines, logLine(e, console))
		v.LastSeq = e.Seq
	}
	s.render(w, r, http.StatusOK, views.JobPage(s.page(r, job.Kind+" "+job.Lab, "jobs", views.Crumb{Label: "Jobs", Href: "/jobs"}, views.Crumb{Label: views.ShortID(job.ID)}), v))
}

// jobEvents streams a job's log as Server-Sent Events: "log" events append
// lines, "status" events replace the status panel, "done" ends the stream.
// With console=1 the status is the console's one-line ending.
func (s *Server) jobEvents(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	runner, err := s.app.Jobs(ctx)
	if err != nil {
		http.Error(w, err.Error(), errdefs.HTTPStatus(err))
		return
	}
	id := r.PathValue("id")
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	consoleMode := r.URL.Query().Get("console") == "1"
	job, err := runner.Get(ctx, id)
	if err != nil {
		http.Error(w, err.Error(), errdefs.HTTPStatus(err))
		return
	}
	isConsole := job.Kind == consoleKind
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{}) // streams outlive the server's write timeout
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_ = rc.Flush()

	send := func(event string, c templ.Component) error {
		var buf bytes.Buffer
		if err := c.Render(ctx, &buf); err != nil {
			return err
		}
		if err := writeSSE(w, event, buf.String()); err != nil {
			return err
		}
		return rc.Flush()
	}
	job, err = runner.Follow(ctx, id, func(e jobs.Event) error {
		if e.Seq <= after {
			return nil
		}
		if consoleMode && e.Step == consoleCmdStep {
			return nil // the console shows the command itself
		}
		if err := send("log", views.LogLine(logLine(e, isConsole))); err != nil {
			return err
		}
		if e.Progress != nil && !consoleMode {
			return send("status", views.JobStatus(string(jobs.StatusRunning), int(*e.Progress*100), ""))
		}
		return nil
	})
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			s.log.Debug("job stream ended", "job", id, "err", err)
		}
		return
	}
	if consoleMode {
		_ = send("status", views.ConsoleStatus(string(job.Status), 0, job.Error))
	} else {
		_ = send("status", views.JobStatus(string(job.Status), int(job.Progress*100), job.Error))
	}
	_ = writeSSE(w, "done", "done")
	_ = rc.Flush()
}

// writeSSE writes one event; multi-line data becomes multiple data fields.
func writeSSE(w http.ResponseWriter, event, data string) error {
	var b strings.Builder
	b.WriteString("event: ")
	b.WriteString(event)
	b.WriteByte('\n')
	for line := range strings.SplitSeq(data, "\n") {
		b.WriteString("data: ")
		b.WriteString(line)
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
	_, err := fmt.Fprint(w, b.String())
	return err
}

func (s *Server) cancelJob(w http.ResponseWriter, r *http.Request) {
	runner, err := s.app.Jobs(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	err = runner.Cancel(r.Context(), r.PathValue("id"))
	s.audit(r.Context(), "", "job.cancel", map[string]any{"job": r.PathValue("id")}, err)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.done(w, r, toast{Title: "Cancelling", Message: "The job stops at its next safe point."}, "")
}

func (s *Server) pruneJobs(w http.ResponseWriter, r *http.Request) {
	age, err := time.ParseDuration(or(r.PostFormValue("olderThan"), "720h"))
	if err != nil || age < time.Hour {
		s.fail(w, r, errdefs.New(errdefs.KindInvalidArgument, "olderThan must be a duration of at least 1h"))
		return
	}
	runner, err := s.app.Jobs(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	n, err := runner.Prune(r.Context(), age)
	s.audit(r.Context(), "", "jobs.prune", map[string]any{"olderThan": age.String()}, err)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.done(w, r, toast{Title: fmt.Sprintf("Deleted %d jobs", n)}, "refresh")
}

func (s *Server) apiJob(w http.ResponseWriter, r *http.Request) {
	runner, err := s.app.Jobs(r.Context())
	if err != nil {
		s.writeJSON(w, r, nil, err)
		return
	}
	job, err := runner.Get(r.Context(), r.PathValue("id"))
	s.writeJSON(w, r, job, err)
}

func (s *Server) apiLabs(w http.ResponseWriter, r *http.Request) {
	st, err := s.labStore(r.Context())
	if err != nil {
		s.writeJSON(w, r, nil, err)
		return
	}
	labs, err := st.List(r.Context())
	if labs == nil {
		labs = []lab.Record{}
	}
	s.writeJSON(w, r, labs, err)
}

func (s *Server) apiLab(w http.ResponseWriter, r *http.Request) {
	eng, err := s.app.Engine(r.Context())
	if err != nil {
		s.writeJSON(w, r, nil, err)
		return
	}
	st, err := eng.Status(r.Context(), r.PathValue("name"))
	s.writeJSON(w, r, st, err)
}

/* ---------- Doctor ---------- */

func (s *Server) doctorPage(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("run") == "" && !isHTMX(r) {
		s.render(w, r, http.StatusOK, views.DoctorPage(s.page(r, "Doctor", "doctor"), views.DoctorView{Pending: true}))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	rep := s.app.Doctor().Run(ctx)
	v := views.DoctorView{Ran: time.Now()}
	for _, res := range rep.Results {
		status := string(res.Status)
		switch res.Status {
		case doctor.StatusInfo:
			status = "info"
		case doctor.StatusOK:
			v.Pass++
		case doctor.StatusWarn:
			v.Warn++
		case doctor.StatusFail:
			v.Fail++
		}
		v.Rows = append(v.Rows, views.DoctorRow{Title: res.Title, Status: status, Message: res.Message, Hint: res.Hint})
	}
	if info, err := s.app.EngineInfo(ctx); err == nil {
		v.Engine, v.CPUs, v.Memory = string(info.Engine)+" ("+string(info.Provider)+")", info.CPUs, info.MemoryBytes
	}
	s.render(w, r, http.StatusOK, views.DoctorPage(s.page(r, "Doctor", "doctor"), v))
}

/* ---------- Certificates ---------- */

func (s *Server) certificatesPage(w http.ResponseWriter, r *http.Request) {
	st, err := s.app.CATrustStatus()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	pem, _ := os.ReadFile(st.CertPath) //nolint:gosec // hangar's own CA certificate
	v := views.CertView{
		CertPath: st.CertPath, Fingerprint: st.Fingerprint, Subject: st.Subject, NotAfter: st.NotAfter,
		Permitted: st.Permitted, Manual: st.Manual, Notes: st.Notes, Trusted: st.Trusted, PEM: string(pem),
	}
	s.render(w, r, http.StatusOK, views.CertificatesPage(s.page(r, "Certificates", "certificates"), v))
}

func (s *Server) trustCA(w http.ResponseWriter, r *http.Request) {
	remove := r.PathValue("action") == "untrust"
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	plan, err := s.app.TrustCA(ctx, remove)
	s.audit(r.Context(), "", "ca."+r.PathValue("action"), nil, err)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if len(plan.Commands) == 0 && len(plan.Manual) > 0 {
		s.done(w, r, toast{Level: "warn", Title: "Run the commands shown", Message: "This system needs sudo to change its trust store."}, "refresh")
		return
	}
	title := "The CA is trusted"
	if remove {
		title = "The CA is no longer trusted"
	}
	s.done(w, r, toast{Title: title, Message: "Restart browsers that were open."}, "refresh")
}

/* ---------- Server and service ---------- */

func (s *Server) serverPage(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	b := version.Get()
	s.mu.Lock()
	addr := s.addr
	s.mu.Unlock()
	v := views.ServerView{
		Mode: s.opts.Mode, Address: "http://" + addr, Version: b.Version, Commit: b.Commit, Built: b.Date,
		GoVersion: runtime.Version(), Platform: runtime.GOOS + "/" + runtime.GOARCH, PID: os.Getpid(), Started: s.started,
		DataDir: s.app.Paths.StateDir, ConfigFile: s.app.ConfigStore().Path(), Database: s.app.Paths.DBFile(),
	}
	if s.opts.Service == nil {
		v.ServiceError = "Service controls are unavailable in this server."
	} else {
		st, err := s.opts.Service.Status(ctx)
		if err != nil {
			v.ServiceError = err.Error()
		} else {
			v.Service = &views.ServiceView{Manager: st.Manager, Unit: st.Unit, State: st.State, Installed: st.Installed, Loaded: st.Loaded, Running: st.Running, PID: st.PID}
			v.LogsLocation = st.Logs
		}
		v.Logs, _ = s.opts.Service.Tail(ctx, 200)
	}
	s.render(w, r, http.StatusOK, views.ServerPage(s.page(r, "Server", "server"), v))
}

func (s *Server) serverLogs(w http.ResponseWriter, r *http.Request) {
	if s.opts.Service == nil {
		s.render(w, r, http.StatusOK, views.ServerLogs(nil))
		return
	}
	lines, err := s.opts.Service.Tail(r.Context(), 200)
	if err != nil {
		lines = []string{err.Error()}
	}
	s.render(w, r, http.StatusOK, views.ServerLogs(lines))
}

func (s *Server) serviceAction(w http.ResponseWriter, r *http.Request) {
	if s.opts.Service == nil {
		s.fail(w, r, errdefs.New(errdefs.KindNotImplemented, "service controls are unavailable in this server"))
		return
	}
	action := r.PathValue("action")
	var run func(context.Context) error
	var msg string
	switch action {
	case "install":
		run, msg = s.opts.Service.Install, "It starts at login. If this dashboard runs in a terminal, the service takes over when it exits."
	case "uninstall":
		run, msg = s.opts.Service.Uninstall, "Labs keep running."
	case "start":
		run = s.opts.Service.Start
	case "stop":
		run = s.opts.Service.Stop
	default:
		http.NotFound(w, r)
		return
	}
	if s.opts.Mode == "service" && action != "start" {
		// This server is the service: answer first, since the action ends
		// (or, for install, restarts) the process answering.
		s.audit(r.Context(), "", "service."+action, nil, nil)
		t := toast{Level: "warn", Title: "Stopping the service", Message: "This dashboard goes offline. Start it again with 'hangar daemon start' or 'hangar ui'."}
		if action == "install" {
			t = toast{Level: "ok", Title: "Reinstalling the service", Message: "The dashboard reconnects in a few seconds."}
		}
		s.done(w, r, t, "")
		ctx := context.WithoutCancel(r.Context())
		go func() {
			time.Sleep(500 * time.Millisecond)
			ctx, cancel := context.WithTimeout(ctx, time.Minute)
			defer cancel()
			if err := run(ctx); err != nil {
				s.log.Warn("service action failed", "action", action, "err", err)
			}
		}()
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	err := run(ctx)
	s.audit(r.Context(), "", "service."+action, nil, err)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.done(w, r, toast{Title: "Service: " + action + " done", Message: msg}, "refresh")
}

/* ---------- Configuration ---------- */

func (s *Server) configPage(w http.ResponseWriter, r *http.Request) {
	store := s.app.ConfigStore()
	data, hash, err := store.Raw()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	cfg := s.app.Config()
	v := views.ConfigView{
		Editor: views.EditorView{
			ID: "cfg", Path: store.Path(), Content: string(data), Hash: hash,
			Validate: "/settings/config/validate", Save: "/settings/config", BackupURL: "/settings/config/backups/", RestoreURL: "/settings/config/restore",
		},
		LogLevel: cfg.Log.Level, LogFormat: cfg.Log.Format, UIAddress: cfg.UI.Address, OpenBrowser: cfg.UI.ShouldOpenBrowser(),
		Paths: []views.KV{
			{Key: "Config file", Value: store.Path()},
			{Key: "State", Value: s.app.Paths.StateDir},
			{Key: "Cache", Value: s.app.Paths.CacheDir},
			{Key: "Database", Value: s.app.Paths.DBFile()},
			{Key: "Labs", Value: s.app.Paths.LabsDir()},
		},
	}
	if err := store.LoadError(); err != nil {
		v.LoadError = err.Error()
	}
	if backups, err := store.Backups(); err == nil {
		for _, b := range backups {
			v.Editor.Backups = append(v.Editor.Backups, views.BackupRow{Name: b.Name, Size: b.Size, Saved: b.SavedAt})
		}
	}
	s.render(w, r, http.StatusOK, views.ConfigPage(s.page(r, "Configuration", "config"), v))
}

func (s *Server) validateConfig(w http.ResponseWriter, r *http.Request) {
	content := r.PostFormValue("content")
	cfg, err := config.Parse([]byte(content), nil)
	v := views.ValidationView{OK: err == nil}
	if err != nil {
		v.Message, v.Errors = "the configuration is not valid", validationErrors(content, err)
	} else {
		v.Summary = fmt.Sprintf("%d AI providers, %d notification channels, %d attached clusters", len(cfg.AI.Providers), len(cfg.Notify.Channels), len(cfg.Targets))
	}
	s.render(w, r, http.StatusOK, views.Validation(v))
}

func (s *Server) saveConfig(w http.ResponseWriter, r *http.Request) {
	_, err := s.app.ConfigStore().SaveRaw([]byte(r.PostFormValue("content")), r.PostFormValue("hash"))
	s.audit(r.Context(), "", "config.save", nil, err)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.done(w, r, toast{Title: "Configuration saved", Message: "The previous file was backed up."}, "refresh")
}

func (s *Server) configBackup(w http.ResponseWriter, r *http.Request) {
	data, err := s.app.ConfigStore().Backup(r.PathValue("backup"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, r, http.StatusOK, views.FileDrawer(r.PathValue("backup"), string(data)))
}

func (s *Server) restoreConfig(w http.ResponseWriter, r *http.Request) {
	_, err := s.app.ConfigStore().Restore(r.PostFormValue("backup"))
	s.audit(r.Context(), "", "config.restore", map[string]any{"backup": r.PostFormValue("backup")}, err)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.done(w, r, toast{Title: "Configuration restored"}, "refresh")
}

func (s *Server) saveGeneral(w http.ResponseWriter, r *http.Request) {
	open := r.PostFormValue("openBrowser") == "true"
	_, err := s.app.ConfigStore().Update(func(c *config.Config) error {
		c.Log.Level = r.PostFormValue("logLevel")
		c.Log.Format = r.PostFormValue("logFormat")
		if a := strings.TrimSpace(r.PostFormValue("uiAddress")); a != "" {
			c.UI.Address = a
		}
		c.UI.OpenBrowser = &open
		return nil
	})
	s.audit(r.Context(), "", "config.general", nil, err)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.done(w, r, toast{Title: "Settings saved", Message: "Logging and the address apply after a restart."}, "refresh")
}

/* ---------- About ---------- */

func (s *Server) aboutPage(w http.ResponseWriter, r *http.Request) {
	b := version.Get()
	v := views.AboutView{
		Version: b.Version, Commit: b.Commit, Built: b.Date, GoVersion: runtime.Version(), Platform: runtime.GOOS + "/" + runtime.GOARCH,
		Licenses: []views.KV{
			{Key: "htmx", Value: "Zero-Clause BSD"},
			{Key: "Inter", Value: "SIL Open Font License 1.1"},
			{Key: "JetBrains Mono", Value: "SIL Open Font License 1.1"},
			{Key: "Lucide icons", Value: "ISC License"},
			{Key: "goldmark", Value: "MIT License"},
		},
	}
	s.render(w, r, http.StatusOK, views.AboutPage(s.page(r, "About", ""), v))
}
