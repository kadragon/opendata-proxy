package proxy

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

// fastUpstream is the production Upstream without the wait between attempts.
func fastUpstream() *Upstream {
	up := NewUpstream("test-svc-key", nil)
	up.backoff = time.Millisecond
	return up
}

func newHandlerEngine(upstream *httptest.Server) *gin.Engine {
	return newHandlerEngineWith(fastUpstream(), upstream)
}

func newHandlerEngineWith(up *Upstream, upstream *httptest.Server) *gin.Engine {
	gin.SetMode(gin.TestMode)
	up.baseURL = upstream.URL
	r := gin.New()

	r.GET("/svc/getThing", NewHandler(up, "/getThing"))
	return r
}

func TestHandler_ProxiesAndInjectsServiceKey(t *testing.T) {
	var gotURL string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotURL = r.URL.String()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	r := newHandlerEngine(upstream)
	req := httptest.NewRequestWithContext(context.Background(), "GET", "/svc/getThing?bidNtceNm=C%2B%2B&bidNtceNm=Go&numOfRows=10&serviceKey=CALLER", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", rec.Code)
	}
	if gotURL != "/getThing?bidNtceNm=C%2B%2B&bidNtceNm=Go&numOfRows=10&serviceKey=test-svc-key" {
		t.Fatalf("want the caller's query with only the service key replaced, got %s", gotURL)
	}
	if rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("wrong Content-Type: %s", rec.Header().Get("Content-Type"))
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("unexpected CORS header")
	}
	if rec.Body.String() != `{"ok":true}` {
		t.Fatalf("wrong body: %s", rec.Body.String())
	}
}

func TestHandler_MalformedQueryRejected(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		calls.Add(1)
	}))
	defer upstream.Close()
	r := newHandlerEngine(upstream)

	for _, tc := range []struct {
		query string
		want  int
	}{
		{"bidNtceNm=100%&pageNo=1", http.StatusBadRequest},
		{"bidNtceNm=a;b&pageNo=1", http.StatusBadRequest},
		{"bidNtceNm=100%25&pageNo=1", http.StatusOK},
	} {
		calls.Store(0)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), "GET", "/svc/getThing?"+tc.query, nil))
		if rec.Code != tc.want || (calls.Load() == 1) != (tc.want == http.StatusOK) {
			t.Errorf("%s: status %d after %d upstream calls, want %d", tc.query, rec.Code, calls.Load(), tc.want)
		}
		if got := rec.Body.String(); tc.want == http.StatusBadRequest && got != `{"error":"Bad Request","message":"Malformed query string"}` {
			t.Errorf("%s: unexpected 400 response: %s", tc.query, got)
		}
	}
}

func TestHandler_ContentTypeFallback(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// No body write: Go's http package only sniffs Content-Type on Write(), so
		// omitting Write() ensures the upstream response has no Content-Type header,
		// letting our handler apply the "application/xml" fallback.
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	r := newHandlerEngine(upstream)
	req := httptest.NewRequestWithContext(context.Background(), "GET", "/svc/getThing", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Header().Get("Content-Type") != "application/xml" {
		t.Fatalf("expected application/xml fallback, got: %s", rec.Header().Get("Content-Type"))
	}
}

func TestHandler_4xxNoRetry(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusTooManyRequests} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.WriteHeader(status)
				_, _ = w.Write([]byte("<error>SERVICE ERROR</error>"))
			}))
			defer upstream.Close()

			r := newHandlerEngine(upstream)
			req := httptest.NewRequestWithContext(context.Background(), "GET", "/svc/getThing", nil)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)

			if rec.Code != status {
				t.Fatalf("want %d, got %d", status, rec.Code)
			}
			if got := rec.Body.String(); got != "<error>SERVICE ERROR</error>" {
				t.Fatalf("upstream error body must pass through, got: %s", got)
			}
			if calls.Load() != 1 {
				t.Fatalf("4xx must not retry: got %d calls", calls.Load())
			}
		})
	}
}

func TestHandler_IncompleteBodyBeforeOutput(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusBadRequest} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Length", "100")
				w.WriteHeader(status)
				if status == http.StatusBadRequest {
					_, _ = w.Write([]byte("partial"))
				}
			}))
			defer upstream.Close()

			rec := httptest.NewRecorder()
			newHandlerEngine(upstream).ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), "GET", "/svc/getThing", nil))
			if rec.Code != http.StatusBadGateway || rec.Body.String() != `{"error":"Failed to read upstream response"}` {
				t.Fatalf("expected 502 with a read error, got %d %q", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestHandler_5xxRetryExhaustion(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer upstream.Close()

	r := newHandlerEngine(upstream)
	req := httptest.NewRequestWithContext(context.Background(), "GET", "/svc/getThing", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadGateway {
		t.Fatalf("want 502, got %d", rec.Code)
	}
	if got := rec.Body.String(); got != `{"error":"Bad Gateway","message":"Unable to process request"}` {
		t.Fatalf("unexpected 502 response: %s", got)
	}
	if calls.Load() != 2 {
		t.Fatalf("want 2 upstream calls, got %d", calls.Load())
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("unexpected CORS on error response")
	}
}

func TestHandler_5xxThenSuccess(t *testing.T) {
	testRetryThenSuccess(t, func(w http.ResponseWriter) { w.WriteHeader(http.StatusServiceUnavailable) })
}

func TestHandler_DisconnectThenSuccess(t *testing.T) {
	testRetryThenSuccess(t, func(http.ResponseWriter) { panic(http.ErrAbortHandler) })
}

func testRetryThenSuccess(t *testing.T, firstAttempt func(http.ResponseWriter)) {
	t.Helper()
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := calls.Add(1)
		if n == 1 {
			firstAttempt(w)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("<ok/>"))
	}))
	defer upstream.Close()

	r := newHandlerEngine(upstream)
	req := httptest.NewRequestWithContext(context.Background(), "GET", "/svc/getThing", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK || rec.Body.String() != "<ok/>" {
		t.Fatalf("want 200 and the retry body, got %d %q", rec.Code, rec.Body.String())
	}
	if calls.Load() != 2 {
		t.Fatalf("want 2 upstream calls, got %d", calls.Load())
	}
}

func TestHandler_ContextTimeoutDuringRetry_Returns504(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable) // 503 forces a retry + backoff
	}))
	defer upstream.Close()

	r := newHandlerEngineWith(NewUpstream("test-svc-key", nil), upstream) // the backoff must outlast the context
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, "GET", "/svc/getThing", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("want 504 on context deadline, got %d", rec.Code)
	}
	if got := rec.Body.String(); got != `{"error":"Gateway Timeout","message":"Request timed out"}` {
		t.Fatalf("unexpected 504 response: %s", got)
	}
}

func TestHandler_ContextCanceledDuringRetry_Returns499(t *testing.T) {
	var once sync.Once
	firstHit := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		once.Do(func() { close(firstHit) })
	}))
	defer upstream.Close()

	r := newHandlerEngineWith(NewUpstream("test-svc-key", nil), upstream) // the backoff must outlast the context
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequestWithContext(ctx, "GET", "/svc/getThing", nil)
	rec := httptest.NewRecorder()

	go func() {
		<-firstHit
		// Let client.Do return so the cancel lands inside the ~1s backoff
		// window rather than during the in-flight request.
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()
	r.ServeHTTP(rec, req)

	if rec.Code != statusClientClosedRequest {
		t.Fatalf("want 499 on client cancel, got %d", rec.Code)
	}
	if got := rec.Body.String(); got != `{"error":"Client Closed Request","message":"Request canceled by client"}` {
		t.Fatalf("unexpected 499 response: %s", got)
	}
}

func TestHandler_ContextCanceledDuringFinalRetryDo_Returns499(t *testing.T) {
	var callCount atomic.Int32
	secondCallStarted := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := callCount.Add(1)
		if n == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		close(secondCallStarted)
		<-r.Context().Done()
	}))
	defer upstream.Close()

	r := newHandlerEngine(upstream)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, "GET", "/svc/getThing", nil)
	rec := httptest.NewRecorder()

	go func() {
		<-secondCallStarted
		cancel()
	}()
	r.ServeHTTP(rec, req)

	if rec.Code != statusClientClosedRequest {
		t.Fatalf("want 499 on cancel during final retry client.Do, got %d", rec.Code)
	}
}

func TestForward_RequestBuildFailureLogsRedacted(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelError})))
	defer slog.SetDefault(prev)

	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequestWithContext(context.Background(), "GET", "/svc/getThing", nil)

	// An ASCII control char makes http.NewRequestWithContext fail to parse.
	NewUpstream("SECRET123", nil).forward(c, "/api", "/path\x7f")

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("want 500, got %d", rec.Code)
	}
	if got := rec.Body.String(); got != `{"error":"Internal Server Error","message":"Failed to build upstream request"}` {
		t.Fatalf("unexpected 500 response: %s", got)
	}
	logOut := buf.String()
	if logOut == "" {
		t.Fatal("expected an error log on request build failure")
	}
	if strings.Contains(logOut, "SECRET123") {
		t.Fatalf("serviceKey leaked into log: %s", logOut)
	}
}

func TestHandler_UserAgentSet(t *testing.T) {
	var gotUA string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	r := newHandlerEngine(upstream)
	req := httptest.NewRequestWithContext(context.Background(), "GET", "/svc/getThing", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if !slices.Contains(userAgents, gotUA) {
		t.Fatalf("upstream User-Agent %q is not in the proxy pool", gotUA)
	}
}

func TestHandler_ReflectedKey(t *testing.T) {
	// data.go.kr keys are base64, so the key and its form in a URL differ.
	const key = "ab+c/d=="
	const rejected = `{"error":"Upstream request rejected"}`
	for _, tc := range []struct {
		name, contentType, body string
		status                  int
		wantType, wantBody      string
	}{
		{"raw key in error", "text/plain", "key " + key, 400, "application/json; charset=utf-8", rejected},
		{"escaped key in error", "text/plain", "/getThing?serviceKey=" + url.QueryEscape(key), 400, "application/json; charset=utf-8", rejected},
		{"encoded key in JSON error", "application/json", `{"k":"ab+c\/d=="}`, 400, "application/json; charset=utf-8", rejected},
		{"error over 64 KiB", "text/plain", strings.Repeat("x", 64<<10+1), 400, "application/json; charset=utf-8", rejected},
		{"key in content type", "text/plain; k=" + key, "ok", 200, "application/xml", "ok"},
		{"encoded key in content type", "text/plain; k=ab%2bc%2fd%3d%3d", "ok", 200, "application/xml", "ok"},
		{"encoded text without the key", "application/json", `{"k":"AB%2bc\/d==","u":"ab%2bc%2fe%3d%3d"}`, 400, "application/json", `{"k":"AB%2bc\/d==","u":"ab%2bc%2fe%3d%3d"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer s.Close()
			up := NewUpstream(key, nil)
			rec := httptest.NewRecorder()
			newHandlerEngineWith(up, s).ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), "GET", "/svc/getThing", nil))
			if ct := rec.Header().Get("Content-Type"); rec.Code != tc.status || ct != tc.wantType || rec.Body.String() != tc.wantBody {
				t.Fatalf("got %d %q %.80q", rec.Code, ct, rec.Body.String())
			}
		})
	}
}

func TestContainsKey_EncodedForms(t *testing.T) {
	up := NewUpstream("ab+c/d==", nil)
	for _, value := range []string{
		"ab+c/d==",
		"ab%2Bc%2Fd%3D%3D",
		"ab%2bc%2fd%3d%3d",
		"ab%2Bc%2fd%3D=",
		"%61b+c/%64==",
		"ab%252Bc%252fd%253D%253d",
		`ab+c\/d==`,
		`ab\u002bc\u002Fd\u003d\u003D`,
		`\u0061b+c\/d=\u003d`,
		`ab\\u002bc\\\/d==`,
		`ab\u00252Bc%5C/d==`,
		"ab&#43;c&#x2F;d&#x3d;&#061;",
		"ab&amp;#43;c/d==",
		`ab\u0026#43;c/d==`,
		`%4ab%2bc\/d==`,
		"ab&plus;c&sol;d&equals;&amp;equals;",
	} {
		if !up.containsKey("before " + value + " after") {
			t.Errorf("key not found in %q", value)
		}
	}
	for _, value := range []string{
		"", "Ab+c/d==", "ab%2Bc%2FD%3D%3D", `ab\u002bc\/d=`, "ab%2Cc%2Fd%3D%3D", "abc/d==", "ab&#430;c/d==",
	} {
		if up.containsKey(value) {
			t.Errorf("unexpected key match in %q", value)
		}
	}
	// A query string writes a space as a plus sign and other text as UTF-8 bytes.
	for _, key := range []string{"ab+c/d== ", "ab+c/d==\u00a0"} {
		if !NewUpstream(key, nil).containsKey(url.QueryEscape(key)) {
			t.Errorf("query form of %q not found", key)
		}
	}
	if !NewUpstream("ab+c/d== ", nil).containsKey("ab%2bc%2fd%3d%3d+") {
		t.Error("mixed query form of a key with a space not found")
	}
}

func TestHandler_MalformedRedirect(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Location", "/broken%")
			w.WriteHeader(http.StatusFound)
		}
	}))
	defer upstream.Close()

	rec := httptest.NewRecorder()
	newHandlerEngine(upstream).ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), "GET", "/svc/getThing", nil))
	if rec.Code != http.StatusBadGateway || calls.Load() != 1 {
		t.Fatalf("want 502 after one call, got %d after %d", rec.Code, calls.Load())
	}
}
