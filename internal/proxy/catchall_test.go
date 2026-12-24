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

const catchAllAuthKey = "test-auth-key"

func newCatchAllEngine(upstream *httptest.Server) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()

	r.GET("/health", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})
	r.Use(AuthMiddleware(catchAllAuthKey))
	r.NoRoute(NewCatchAllHandler(fastUpstream(), upstream.URL, []string{"/B553457/cultureinfo/"}))
	return r
}

func catchAllRequest(method, target string) *http.Request {
	req := httptest.NewRequestWithContext(context.Background(), method, target, nil)
	req.Header.Set("x-api-key", catchAllAuthKey)
	return req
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

func TestCatchAll_RequiresAuth(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	r := newCatchAllEngine(upstream)
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(context.Background(), "GET", "/B553457/cultureinfo/getThing", nil)
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("want 401, got %d", rec.Code)
	}
	if calls.Load() != 0 {
		t.Fatalf("upstream must not be called without auth: got %d calls", calls.Load())
	}
}

func TestCatchAll_Upstream4xxPassesThrough(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("<error>SERVICE ERROR</error>"))
	}))
	defer upstream.Close()

	r := newCatchAllEngine(upstream)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, catchAllRequest("GET", "/B553457/cultureinfo/getThing"))

	if rec.Code != http.StatusNotFound {
		t.Fatalf("want upstream 404 passed through, got %d", rec.Code)
	}
	if rec.Body.String() != "<error>SERVICE ERROR</error>" {
		t.Fatalf("upstream error body must pass through, got: %s", rec.Body.String())
	}
	if calls.Load() != 1 {
		t.Fatalf("4xx must not retry: got %d calls", calls.Load())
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

func TestCatchAll_HealthRemainsOpen(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	r := newCatchAllEngine(upstream)
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(context.Background(), "GET", "/health", nil)
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("/health must not require auth: got %d", rec.Code)
	}
}

func TestCatchAll_OverwritesCallerServiceKey(t *testing.T) {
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
	r.ServeHTTP(rec, catchAllRequest("GET", "/B553457/cultureinfo/getThing?serviceKey=ATTACKER"))

	if rec.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", rec.Code)
	}
	if strings.Contains(gotURL, "ATTACKER") {
		t.Fatalf("caller serviceKey must not reach upstream: %s", gotURL)
	}
	if !strings.Contains(gotURL, "serviceKey=test-svc-key") {
		t.Fatalf("injected serviceKey missing from upstream URL: %s", gotURL)
	}
	if strings.Count(gotURL, "serviceKey=") != 1 {
		t.Fatalf("serviceKey must appear exactly once in upstream URL: %s", gotURL)
	}
}

func TestCatchAll_Upstream5xxRetriesThen502(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer upstream.Close()

	r := newCatchAllEngine(upstream)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, catchAllRequest("GET", "/B553457/cultureinfo/getThing"))

	if rec.Code != http.StatusBadGateway {
		t.Fatalf("want 502 after all retries, got %d", rec.Code)
	}
	if calls.Load() != int32(MaxRetries+1) {
		t.Fatalf("want %d upstream calls (1 + %d retries), got %d", MaxRetries+1, MaxRetries, calls.Load())
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("unexpected CORS header on 502 response")
	}
}

func TestCatchAll_OmitsCORSHeaderOnSuccess(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("<ok/>"))
	}))
	defer upstream.Close()

	r := newCatchAllEngine(upstream)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, catchAllRequest("GET", "/B553457/cultureinfo/getThing"))

	if rec.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", rec.Code)
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("want no Access-Control-Allow-Origin, got %q", rec.Header().Get("Access-Control-Allow-Origin"))
	}
}
