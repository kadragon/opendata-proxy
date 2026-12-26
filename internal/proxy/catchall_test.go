package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
)

// newCatchAllEngine serves only the fallback. Auth, limits and /health belong to
// the server's router, which cmd/server tests directly. What happens after a path
// is accepted belongs to Upstream.forward, tested in handler_test.go.
func newCatchAllEngine(upstream *httptest.Server) *gin.Engine {
	gin.SetMode(gin.TestMode)
	up := fastUpstream()
	up.baseURL = upstream.URL
	r := gin.New()
	r.NoRoute(NewCatchAllHandler(up, []string{"/B553457/cultureinfo/"}))
	return r
}

func catchAllRequest(method, target string) *http.Request {
	return httptest.NewRequestWithContext(context.Background(), method, target, nil)
}

func TestCatchAll_ProxiesAllowedPathAndInjectsServiceKey(t *testing.T) {
	var gotURL string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotURL = r.URL.String()
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("<ok/>"))
	}))
	defer upstream.Close()

	r := newCatchAllEngine(upstream)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, catchAllRequest("GET", "/B553457/cultureinfo/area2?pageNo=1"))

	if rec.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", rec.Code)
	}
	if !strings.HasPrefix(gotURL, "/B553457/cultureinfo/area2?") {
		t.Fatalf("upstream URL missing original path: %s", gotURL)
	}
	if !strings.Contains(gotURL, "serviceKey=test-svc-key") {
		t.Fatalf("upstream URL missing serviceKey: %s", gotURL)
	}
	if !strings.Contains(gotURL, "pageNo=1") {
		t.Fatalf("upstream URL missing original query: %s", gotURL)
	}
	if rec.Body.String() != "<ok/>" {
		t.Fatalf("wrong body: %s", rec.Body.String())
	}
}

func TestCatchAll_EmptyUpstream404(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
	}))
	defer upstream.Close()

	rec := httptest.NewRecorder()
	newCatchAllEngine(upstream).ServeHTTP(rec, catchAllRequest("GET", "/B553457/cultureinfo/detail2"))

	if ct := rec.Header().Get("Content-Type"); rec.Code != http.StatusNotFound || ct != "application/json" || rec.Body.Len() != 0 {
		t.Fatalf("expected empty JSON 404, got %d %q %q", rec.Code, ct, rec.Body.String())
	}
}

func TestCatchAll_RejectsPathTraversal(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	r := newCatchAllEngine(upstream)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, catchAllRequest("GET", "/B553457/cultureinfo/../secret"))

	if rec.Code != http.StatusNotFound {
		t.Fatalf("want 404 for traversal path, got %d", rec.Code)
	}
	if got := rec.Body.String(); got != `{"error":"Not Found","message":"Path not allowed"}` {
		t.Fatalf("unexpected 404 response: %s", got)
	}
	if calls.Load() != 0 {
		t.Fatalf("upstream must not be called for traversal path: got %d calls", calls.Load())
	}
}

func TestCatchAll_RejectsSingleSegmentPath(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	r := newCatchAllEngine(upstream)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, catchAllRequest("GET", "/favicon.ico"))

	if rec.Code != http.StatusNotFound {
		t.Fatalf("want 404 for single-segment path, got %d", rec.Code)
	}
	if calls.Load() != 0 {
		t.Fatalf("upstream must not be called for single-segment path: got %d calls", calls.Load())
	}
}

// data.go.kr paths are plain ASCII; percent-encoded segments decode to
// characters outside the whitelist and are rejected rather than forwarded.
func TestCatchAll_RejectsEncodedSpecialChars(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	r := newCatchAllEngine(upstream)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, catchAllRequest("GET", "/B553457/cultureinfo/Some%20Service/op"))

	if rec.Code != http.StatusNotFound {
		t.Fatalf("want 404 for encoded special char path, got %d", rec.Code)
	}
	if calls.Load() != 0 {
		t.Fatalf("upstream must not be called: got %d calls", calls.Load())
	}
}

func TestCatchAll_NonGETMethodNotAllowed(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	r := newCatchAllEngine(upstream)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, catchAllRequest("POST", "/B553457/cultureinfo/getThing"))

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("want 405 for POST, got %d", rec.Code)
	}
	if got := rec.Body.String(); got != `{"error":"Method Not Allowed","message":"Only GET is supported"}` {
		t.Fatalf("unexpected 405 response: %s", got)
	}
	if calls.Load() != 0 {
		t.Fatalf("upstream must not be called for POST: got %d calls", calls.Load())
	}
}
