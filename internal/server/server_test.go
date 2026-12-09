package server

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/betulaydurmuss/migrato/internal/demo"
	"github.com/betulaydurmuss/migrato/internal/migration"
	"github.com/betulaydurmuss/migrato/internal/migrator"
	"github.com/betulaydurmuss/migrato/internal/state"
)

func setup(t *testing.T, apply bool, token string) (*httptest.Server, *state.Memory) {
	t.Helper()
	mem, files, err := demo.Target(time.Now(), 1)
	if err != nil {
		t.Fatal(err)
	}
	mem.Delay = func(*migration.Migration, migration.Statement) time.Duration { return 5 * time.Millisecond }
	opt := Options{
		Reader: mem,
		Files:  func() ([]*migration.Migration, error) { return files, nil },
		Run:    migrator.Options{AllowChanged: true},
		Meta:   Meta{Version: "test", Mode: "demo", Target: mem.Describe()},
		Token:  token,
		Poll:   20 * time.Millisecond,
	}
	if apply {
		opt.Connect = func(context.Context) (state.Target, error) { return mem, nil }
	}
	s := New(opt)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go s.Watch(ctx)
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	return srv, mem
}

func get(t *testing.T, url string, v any) int {
	t.Helper()
	res, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if v != nil {
		if err := json.NewDecoder(res.Body).Decode(v); err != nil {
			t.Fatal(err)
		}
	}
	return res.StatusCode
}

func post(t *testing.T, url, body string, header bool) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if header {
		req.Header.Set(ActionHeader, "1")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out
}

func TestStatusAndPages(t *testing.T) {
	srv, _ := setup(t, false, "")
	var st Status
	if code := get(t, srv.URL+"/api/status", &st); code != 200 {
		t.Fatal(code)
	}
	if st.Current != 12 || st.Applied != 12 || st.Pending != 3 || len(st.Problems) != 1 || st.Problems[0].Kind != migrator.Changed {
		t.Fatalf("%+v", st)
	}
	last := st.Rows[len(st.Rows)-1]
	if last.Version != 15 || last.Worst != "warning" || last.Findings != 2 || last.Reverse || last.File != "0015_drop_legacy_discount.sql" {
		t.Fatalf("%+v", last)
	}
	var d Detail
	if code := get(t, srv.URL+"/api/migrations/8", &d); code != 200 {
		t.Fatal(code)
	}
	if len(d.Records) != 3 || len(d.Statements) != 2 || d.UpLine != 4 || !strings.Contains(d.Down, "DROP CONSTRAINT") || d.Findings == nil {
		t.Fatalf("%+v", d)
	}
	if code := get(t, srv.URL+"/api/migrations/99", nil); code != 404 {
		t.Fatal(code)
	}
	if code := get(t, srv.URL+"/api/migrations/x", nil); code != 400 {
		t.Fatal(code)
	}
	var hist []state.Record
	get(t, srv.URL+"/api/history", &hist)
	if len(hist) != 14 || hist[0].Version != 12 {
		t.Fatalf("%d rows, first %+v", len(hist), hist[0])
	}
	var l struct {
		Findings []map[string]any
		Rules    []map[string]any
	}
	get(t, srv.URL+"/api/lint", &l)
	if len(l.Findings) != 4 || len(l.Rules) < 15 {
		t.Fatalf("%d findings %d rules", len(l.Findings), len(l.Rules))
	}
	var meta Meta
	get(t, srv.URL+"/api/meta", &meta)
	if meta.CanApply || meta.Mode != "demo" {
		t.Fatalf("%+v", meta)
	}
	res, _ := http.Get(srv.URL + "/")
	res.Body.Close()
	if !strings.Contains(res.Header.Get("Content-Security-Policy"), "default-src 'self'") {
		t.Fatal("no CSP")
	}
	if code, _ := post(t, srv.URL+"/api/run", `{"action":"up","by":"ada"}`, true); code != 403 {
		t.Fatalf("read-only panel ran: %d", code)
	}
}

func TestToken(t *testing.T) {
	srv, _ := setup(t, false, "s3cret")
	if code := get(t, srv.URL+"/api/status", nil); code != 401 {
		t.Fatal(code)
	}
	if code := get(t, srv.URL+"/api/status?token=s3cret", nil); code != 200 {
		t.Fatal(code)
	}
	if code := get(t, srv.URL+"/healthz", nil); code != 200 {
		// healthz is plain text; a decode is not attempted.
		t.Fatal(code)
	}
}

func TestRunFromThePanel(t *testing.T) {
	srv, mem := setup(t, true, "")
	res, err := http.Get(srv.URL + "/api/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	events := make(chan string, 256)
	go func() {
		sc := bufio.NewScanner(res.Body)
		for sc.Scan() {
			if k, ok := strings.CutPrefix(sc.Text(), "event: "); ok {
				events <- k
			}
		}
		close(events)
	}()
	if <-events != "hello" {
		t.Fatal("no hello")
	}
	for _, c := range []struct {
		body   string
		header bool
		code   int
	}{
		{`{"action":"up","by":"ada"}`, false, 403},
		{`{"action":"sideways","by":"ada"}`, true, 400},
		{`{"action":"down","by":"ada"}`, true, 400},
		{`{"action":"up","by":""}`, true, 400},
		{`not json`, true, 400},
	} {
		if code, _ := post(t, srv.URL+"/api/run", c.body, c.header); code != c.code {
			t.Errorf("%s: %d, want %d", c.body, code, c.code)
		}
	}
	code, _ := post(t, srv.URL+"/api/run", `{"action":"up","steps":2,"by":"ada"}`, true)
	if code != 202 {
		t.Fatal(code)
	}
	if code, _ := post(t, srv.URL+"/api/run", `{"action":"up","by":"ada"}`, true); code != 409 {
		t.Fatalf("second run: %d", code)
	}
	seen := map[string]int{}
	deadline := time.After(5 * time.Second)
	for seen["finished"] == 0 {
		select {
		case k := <-events:
			seen[k]++
		case <-deadline:
			t.Fatalf("no finish: %v", seen)
		}
	}
	if seen["run"] < 8 || seen["changed"] < 2 {
		t.Fatalf("%v", seen)
	}
	var run Run
	get(t, srv.URL+"/api/run", &run)
	if run.Finished == nil || run.Error != "" || run.By != "ada" || run.Events[len(run.Events)-1].Kind != "released" {
		t.Fatalf("%+v", run)
	}
	hist, _ := mem.History(context.Background())
	if n := len(hist); n != 16 || hist[n-1].Version != 14 || hist[n-1].By != "ada" {
		t.Fatalf("%d %+v", n, hist[n-1])
	}
	// A run made elsewhere shows up through the watcher.
	mem.Seed(state.Record{Version: 15, Name: "drop_legacy_discount", Direction: state.Up, By: "ci"})
	deadline = time.After(5 * time.Second)
	for {
		select {
		case k := <-events:
			if k == "changed" {
				return
			}
		case <-deadline:
			t.Fatal("outside change not noticed")
		}
	}
}
