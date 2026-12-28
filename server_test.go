package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeStore struct {
	mu      sync.Mutex
	count   int64
	adds    []int64
	reads   int
	failAdd bool
}

func (f *fakeStore) Add(_ context.Context, n int64) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failAdd {
		return 0, errors.New("down")
	}
	f.adds = append(f.adds, n)
	f.count += n
	return f.count, nil
}

func (f *fakeStore) Total(context.Context) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	return f.count, nil
}

func (f *fakeStore) Ping(context.Context) error { return nil }

func newTestServer(st Store) *server {
	ready := &atomic.Bool{}
	ready.Store(true)
	return &server{store: st, counter: &counter{}, env: "test", version: "1.2.3", ready: ready}
}

func get(t *testing.T, h http.Handler, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec
}

func TestCounterFlushWritesOnceForManyHits(t *testing.T) {
	st := &fakeStore{count: 40}
	c := &counter{}
	c.total.Store(40)
	for range 100 {
		c.Hit()
	}
	if err := c.Flush(context.Background(), st); err != nil {
		t.Fatal(err)
	}
	if len(st.adds) != 1 || st.adds[0] != 100 || st.count != 140 {
		t.Fatalf("want one add of 100 (total 140), got adds %v total %d", st.adds, st.count)
	}
	if got := c.Hit(); got != 141 {
		t.Fatalf("after flush, next hit shows %d, want 141", got)
	}
}

func TestCounterFlushWithNothingPendingOnlyReads(t *testing.T) {
	st := &fakeStore{count: 7}
	c := &counter{}
	if err := c.Flush(context.Background(), st); err != nil {
		t.Fatal(err)
	}
	if len(st.adds) != 0 || st.reads != 1 || c.total.Load() != 7 {
		t.Fatalf("want no add and one read, got adds %v reads %d total %d", st.adds, st.reads, c.total.Load())
	}
}

func TestCounterFailedFlushKeepsVisits(t *testing.T) {
	st := &fakeStore{failAdd: true}
	c := &counter{}
	c.Hit()
	c.Hit()
	if err := c.Flush(context.Background(), st); err == nil {
		t.Fatal("want an error")
	}
	if c.pending.Load() != 2 || c.inflight.Load() != 0 {
		t.Fatalf("want 2 pending after a failed flush, got %d (inflight %d)", c.pending.Load(), c.inflight.Load())
	}
	st.failAdd = false
	if err := c.Flush(context.Background(), st); err != nil || st.count != 2 {
		t.Fatalf("retry: err %v count %d", err, st.count)
	}
}

func TestFlushLoopWritesAtStop(t *testing.T) {
	st := &fakeStore{}
	c := &counter{}
	stop, done := make(chan struct{}), make(chan struct{})
	go c.flushLoop(st, time.Hour, stop, done, slog.New(slog.NewTextHandler(io.Discard, nil)))
	c.Hit()
	c.Hit()
	c.Hit()
	close(stop)
	<-done
	if st.count != 3 {
		t.Fatalf("want the last flush to write 3, got %d", st.count)
	}
}

func TestIndexCountsGetNotHead(t *testing.T) {
	s := newTestServer(&fakeStore{})
	h := s.routes()
	rec := get(t, h, http.MethodGet, "/")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "1.2.3") || !strings.Contains(rec.Body.String(), "test") {
		t.Fatalf("GET /: %d %q", rec.Code, rec.Body.String())
	}
	get(t, h, http.MethodGet, "/")
	get(t, h, http.MethodHead, "/")
	if got := s.counter.pending.Load(); got != 2 {
		t.Fatalf("want 2 visits (GET twice, HEAD not counted), got %d", got)
	}
	if !strings.Contains(get(t, h, http.MethodGet, "/").Body.String(), `<span class="n">3</span>`) {
		t.Fatal("the third GET must show 3")
	}
}

func TestHeaders(t *testing.T) {
	h := newTestServer(&fakeStore{}).routes()
	for _, path := range []string{"/", "/style.css", "/healthz", "/nope"} {
		rec := get(t, h, http.MethodGet, path)
		hd := rec.Header()
		if !strings.Contains(hd.Get("Content-Security-Policy"), "default-src 'none'") ||
			hd.Get("X-Content-Type-Options") != "nosniff" || hd.Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("%s: missing security headers: %v", path, hd)
		}
		if hd.Get("Set-Cookie") != "" {
			t.Errorf("%s: sets a cookie", path)
		}
	}
	if got := get(t, h, http.MethodGet, "/").Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("/: Cache-Control %q, want no-store", got)
	}
	if got := get(t, h, http.MethodGet, "/style.css").Header().Get("Cache-Control"); got == "no-store" {
		t.Errorf("/style.css must be cacheable")
	}
}

func TestNotFoundAndMethodNotAllowed(t *testing.T) {
	h := newTestServer(&fakeStore{}).routes()
	for path, want := range map[string]int{"/nope": 404, "/index.html": 404, "/healthz/x": 404} {
		if got := get(t, h, http.MethodGet, path).Code; got != want {
			t.Errorf("GET %s: %d, want %d", path, got, want)
		}
	}
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		for _, path := range []string{"/", "/style.css", "/readyz"} {
			if got := get(t, h, m, path).Code; got != 405 {
				t.Errorf("%s %s: %d, want 405", m, path, got)
			}
		}
	}
}

func TestReadyz(t *testing.T) {
	s := newTestServer(&fakeStore{})
	s.ready.Store(false)
	h := s.routes()
	if got := get(t, h, http.MethodGet, "/readyz").Code; got != 503 {
		t.Fatalf("readyz before migrations: %d, want 503", got)
	}
	s.ready.Store(true)
	if got := get(t, h, http.MethodGet, "/readyz").Code; got != 200 {
		t.Fatalf("readyz when ready: %d, want 200", got)
	}
	if got := get(t, h, http.MethodGet, "/healthz").Code; got != 200 {
		t.Fatalf("healthz: %d", got)
	}
}

func TestMigrationsLoad(t *testing.T) {
	ms, err := loadMigrations()
	if err != nil || len(ms) != 1 || ms[0].name != "0001_visits.sql" {
		t.Fatalf("migrations: %v %v", ms, err)
	}
}
