// Package server hosts the panel: where the database stands against the
// files, what lint thinks of them, the history, the lock, and, when
// allowed, a button that runs migrations and shows them as they go.
package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/betulaydurmuss/migrato/internal/lint"
	"github.com/betulaydurmuss/migrato/internal/migration"
	"github.com/betulaydurmuss/migrato/internal/migrator"
	"github.com/betulaydurmuss/migrato/internal/state"
)

// Meta describes the running instance to the panel.
type Meta struct {
	Version  string    `json:"version"`
	Started  time.Time `json:"started"`
	Mode     string    `json:"mode"`
	Target   string    `json:"target"`
	Dir      string    `json:"dir"`
	CanApply bool      `json:"can_apply"`
}

// Options configure New.
type Options struct {
	// Reader answers the panel's questions. It is used under a lock, so
	// one connection is enough.
	Reader state.Target
	// Connect opens a separate target for each run, so a long migration
	// does not hold up the panel.
	Connect func(ctx context.Context) (state.Target, error)
	// Files reads the migrations afresh, so edits show without a restart.
	Files func() ([]*migration.Migration, error)
	Lint  lint.Options
	// Run carries the settings for runs started from the panel; Target
	// and Files are filled in per run.
	Run  migrator.Options
	Log  *slog.Logger
	Meta Meta
	// Token, when set, must accompany every API request.
	Token string
	// Poll is how often the history is checked for runs made elsewhere.
	Poll      time.Duration
	Heartbeat time.Duration
}

// Server is an http.Handler.
type Server struct {
	opt Options
	mux *http.ServeMux

	readMu sync.Mutex

	mu     sync.Mutex
	run    *Run
	subs   map[chan []byte]struct{}
	lastID int64
}

// Run is the latest run started from the panel.
type Run struct {
	Action   string           `json:"action"`
	By       string           `json:"by"`
	Started  time.Time        `json:"started"`
	Finished *time.Time       `json:"finished,omitempty"`
	Events   []migrator.Event `json:"events"`
	Error    string           `json:"error,omitempty"`
}

// ActionHeader must be present on every request that changes something.
// A page on another site cannot add it to a form post.
const ActionHeader = "X-Migrato-Action"

// New wires the routes and starts watching the history.
func New(opt Options) *Server {
	if opt.Heartbeat <= 0 {
		opt.Heartbeat = 15 * time.Second
	}
	if opt.Poll <= 0 {
		opt.Poll = 3 * time.Second
	}
	opt.Meta.CanApply = opt.Connect != nil
	s := &Server{opt: opt, mux: http.NewServeMux(), subs: map[chan []byte]struct{}{}}
	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok\n"))
	})
	s.mux.Handle("GET /api/meta", s.guard(func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, s.opt.Meta) }))
	s.mux.Handle("GET /api/status", s.guard(s.status))
	s.mux.Handle("GET /api/migrations/{version}", s.guard(s.migration))
	s.mux.Handle("GET /api/history", s.guard(s.history))
	s.mux.Handle("GET /api/lint", s.guard(s.lint))
	s.mux.Handle("GET /api/run", s.guard(s.lastRun))
	s.mux.Handle("POST /api/run", s.guard(s.start))
	s.mux.Handle("GET /api/stream", s.guard(s.stream))
	s.mux.Handle("GET /", uiHandler())
	return s
}

// Watch polls the history until ctx ends and tells the panel when a run
// made elsewhere changed it.
func (s *Server) Watch(ctx context.Context) {
	t := time.NewTicker(s.opt.Poll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		h, err := s.readHistory(ctx)
		if err != nil {
			continue
		}
		var last int64
		if n := len(h); n > 0 {
			last = h[n-1].ID
		}
		s.mu.Lock()
		changed := last != s.lastID
		first := s.lastID == 0 && last != 0
		s.lastID = last
		s.mu.Unlock()
		if changed && !first {
			s.broadcast("changed", map[string]int64{"last_id": last})
		}
	}
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	start := time.Now()
	s.mux.ServeHTTP(w, r)
	if s.opt.Log != nil && r.URL.Path != "/api/stream" {
		s.opt.Log.Debug("http", "method", r.Method, "path", r.URL.Path, "took", time.Since(start))
	}
}

func bearer(r *http.Request) string {
	if v, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		return v
	}
	return r.URL.Query().Get("token")
}

func (s *Server) guard(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.opt.Token != "" && subtle.ConstantTimeCompare([]byte(bearer(r)), []byte(s.opt.Token)) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="migrato"`)
			writeError(w, http.StatusUnauthorized, "missing or wrong token")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		h(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(true)
	_ = enc.Encode(v)
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func (s *Server) readHistory(ctx context.Context) ([]state.Record, error) {
	s.readMu.Lock()
	defer s.readMu.Unlock()
	return s.opt.Reader.History(ctx)
}

func (s *Server) readHolder(ctx context.Context) (*state.Holder, error) {
	s.readMu.Lock()
	defer s.readMu.Unlock()
	return s.opt.Reader.Holder(ctx)
}

// Row is one migration on the status page.
type Row struct {
	migrator.Status
	File     string         `json:"file_name,omitempty"`
	NoTx     bool           `json:"no_transaction"`
	Reverse  bool           `json:"reversible"`
	Worst    lint.Severity  `json:"worst,omitempty"`
	Findings int            `json:"findings"`
	Counts   map[string]int `json:"counts,omitempty"`
}

// Status is the panel's front page.
type Status struct {
	Current  int64              `json:"current"`
	Rows     []Row              `json:"rows"`
	Problems []migrator.Problem `json:"problems"`
	Holder   *state.Holder      `json:"holder"`
	Applied  int                `json:"applied"`
	Pending  int                `json:"pending"`
	Running  bool               `json:"running"`
	FilesErr string             `json:"files_error,omitempty"`
	Checked  time.Time          `json:"checked"`
}

func (s *Server) snapshot(ctx context.Context) (Status, []*migration.Migration, []state.Record, error) {
	var st Status
	files, ferr := s.opt.Files()
	if ferr != nil {
		st.FilesErr = ferr.Error()
	}
	hist, err := s.readHistory(ctx)
	if err != nil {
		return st, nil, nil, err
	}
	plan := migrator.Plan(files, hist)
	st.Current = migrator.Current(plan)
	st.Problems = migrator.Verify(plan)
	if st.Problems == nil {
		st.Problems = []migrator.Problem{}
	}
	for _, p := range plan {
		row := Row{Status: p}
		if p.File != nil {
			fs := lint.Check(p.File, s.opt.Lint)
			row.File, row.NoTx, row.Reverse = p.File.File, p.File.NoTx, p.File.Reversible()
			row.Worst, row.Findings = lint.Worst(fs), len(fs)
			row.Counts = map[string]int{}
			for sev, n := range lint.Count(fs) {
				row.Counts[string(sev)] = n
			}
			row.Status.File = nil
		}
		if p.State == migrator.Pending {
			st.Pending++
		} else {
			st.Applied++
		}
		st.Rows = append(st.Rows, row)
	}
	st.Holder, _ = s.readHolder(ctx)
	s.mu.Lock()
	st.Running = s.run != nil && s.run.Finished == nil
	s.mu.Unlock()
	st.Checked = time.Now().UTC()
	return st, files, hist, nil
}

func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	st, _, _, err := s.snapshot(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, "reading the history: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// Detail is one migration's page.
type Detail struct {
	Row
	Up         string                `json:"up"`
	Down       string                `json:"down"`
	UpLine     int                   `json:"up_line"`
	DownLine   int                   `json:"down_line"`
	Statements []migration.Statement `json:"statements"`
	Findings   []lint.Finding        `json:"findings_list"`
	Records    []state.Record        `json:"records"`
	Checksum   string                `json:"checksum"`
}

func (s *Server) migration(w http.ResponseWriter, r *http.Request) {
	v, err := strconv.ParseInt(r.PathValue("version"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "version must be a number")
		return
	}
	st, files, hist, err := s.snapshot(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, "reading the history: "+err.Error())
		return
	}
	i := slices.IndexFunc(st.Rows, func(row Row) bool { return row.Version == v })
	if i < 0 {
		writeError(w, http.StatusNotFound, fmt.Sprintf("no migration %d", v))
		return
	}
	d := Detail{Row: st.Rows[i], Records: []state.Record{}, Statements: []migration.Statement{}, Findings: []lint.Finding{}}
	for _, f := range files {
		if f.Version == v {
			d.Up, d.Down, d.UpLine, d.DownLine, d.Checksum = f.Up, f.Down, f.UpLine, f.DownLine, f.Checksum
			d.Statements = migration.Split(f.Up)
			if fs := lint.Check(f, s.opt.Lint); fs != nil {
				d.Findings = fs
			}
		}
	}
	for _, rec := range hist {
		if rec.Version == v {
			d.Records = append(d.Records, rec)
		}
	}
	writeJSON(w, http.StatusOK, d)
}

func (s *Server) history(w http.ResponseWriter, r *http.Request) {
	hist, err := s.readHistory(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, "reading the history: "+err.Error())
		return
	}
	slices.Reverse(hist)
	if hist == nil {
		hist = []state.Record{}
	}
	writeJSON(w, http.StatusOK, hist)
}

func (s *Server) lint(w http.ResponseWriter, _ *http.Request) {
	files, err := s.opt.Files()
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	fs := lint.CheckAll(files, s.opt.Lint)
	if fs == nil {
		fs = []lint.Finding{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"findings": fs, "rules": lint.Rules, "disabled": s.opt.Lint.Disabled})
}

func (s *Server) lastRun(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.run == nil {
		writeJSON(w, http.StatusOK, nil)
		return
	}
	writeJSON(w, http.StatusOK, s.run)
}

// RunRequest asks for a run.
type RunRequest struct {
	Action string `json:"action"` // up, down, redo
	To     int64  `json:"to"`
	Steps  int    `json:"steps"`
	By     string `json:"by"`
}

func (s *Server) start(w http.ResponseWriter, r *http.Request) {
	if s.opt.Connect == nil {
		writeError(w, http.StatusForbidden, "this panel only looks; start it with -allow-apply to run migrations from here")
		return
	}
	if r.Header.Get(ActionHeader) == "" {
		writeError(w, http.StatusForbidden, "missing "+ActionHeader+" header")
		return
	}
	var req RunRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad request body")
		return
	}
	if !slices.Contains([]string{"up", "down", "redo"}, req.Action) {
		writeError(w, http.StatusBadRequest, "action must be up, down or redo")
		return
	}
	if req.Action == "down" && req.To <= 0 && req.Steps <= 0 {
		writeError(w, http.StatusBadRequest, "down needs steps or to")
		return
	}
	req.By = strings.TrimSpace(req.By)
	if req.By == "" || len(req.By) > 64 {
		writeError(w, http.StatusBadRequest, "say who you are, up to 64 characters, for the history")
		return
	}
	s.mu.Lock()
	if s.run != nil && s.run.Finished == nil {
		s.mu.Unlock()
		writeError(w, http.StatusConflict, "a run started from this panel is still going")
		return
	}
	run := &Run{Action: req.Action, By: req.By, Started: time.Now().UTC(), Events: []migrator.Event{}}
	s.run = run
	reply := *run
	reply.Events = []migrator.Event{}
	s.mu.Unlock()
	go s.execute(run, req)
	writeJSON(w, http.StatusAccepted, reply)
}

func (s *Server) execute(run *Run, req RunRequest) {
	ctx := context.Background()
	finish := func(err error) {
		now := time.Now().UTC()
		s.mu.Lock()
		run.Finished = &now
		if err != nil && !errors.Is(err, migrator.ErrNothing) {
			run.Error = err.Error()
		}
		s.mu.Unlock()
		s.broadcast("finished", run)
		s.broadcast("changed", nil)
	}
	files, err := s.opt.Files()
	if err != nil {
		finish(err)
		return
	}
	t, err := s.opt.Connect(ctx)
	if err != nil {
		finish(err)
		return
	}
	defer t.Close()
	opt := s.opt.Run
	opt.Target, opt.Files = t, files
	opt.By = req.By
	opt.OnEvent = func(e migrator.Event) {
		s.mu.Lock()
		run.Events = append(run.Events, e)
		s.mu.Unlock()
		s.broadcast("run", e)
		if e.Kind == "done" {
			s.broadcast("changed", nil)
		}
	}
	switch req.Action {
	case "up":
		_, err = migrator.Up(ctx, opt, req.To, req.Steps)
	case "down":
		_, err = migrator.Down(ctx, opt, req.To, req.Steps)
	case "redo":
		_, err = migrator.Redo(ctx, opt)
	}
	if s.opt.Log != nil {
		s.opt.Log.Info("panel run", "action", req.Action, "by", req.By, "error", err)
	}
	finish(err)
}

func (s *Server) broadcast(kind string, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	msg := []byte("event: " + kind + "\ndata: " + string(b) + "\n\n")
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.subs {
		select {
		case c <- msg:
		default:
		}
	}
}

func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	c := make(chan []byte, 64)
	s.mu.Lock()
	s.subs[c] = struct{}{}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.subs, c)
		s.mu.Unlock()
	}()
	_, _ = w.Write([]byte("event: hello\ndata: {}\n\n"))
	fl.Flush()
	beat := time.NewTicker(s.opt.Heartbeat)
	defer beat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case m := <-c:
			if _, err := w.Write(m); err != nil {
				return
			}
			fl.Flush()
		case <-beat.C:
			if _, err := w.Write([]byte(": beat\n\n")); err != nil {
				return
			}
			fl.Flush()
		}
	}
}
