package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestRetryOutcome(t *testing.T) {
	reply := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}
	}
	truncated := func(sent string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			_, _ = w.Write([]byte(sent))
		}
	}
	hang := func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }
	const badGatewayBody = `{"error":"Bad Gateway","message":"Unable to process request"}`

	for _, tc := range []struct {
		name          string
		first, second http.HandlerFunc
		cancelOn      int32 // attempt during which the client leaves
		outcome       string
		status        int
		body          string
		aborted       bool
	}{
		{name: "recovered", first: reply(503, "BODY"), second: reply(200, "BODY"), outcome: "delivered", status: 200, body: "BODY"},
		{name: "exhausted", first: reply(503, "BODY"), second: reply(503, "BODY"), outcome: "exhausted", status: 502, body: badGatewayBody},
		{name: "final 4xx", first: reply(503, "BODY"), second: reply(404, "BODY"), outcome: "delivered", status: 404, body: "BODY"},
		{name: "rejected 4xx", first: reply(503, "BODY"), second: reply(400, "test-svc-key"), outcome: "delivered", status: 400, body: `{"error":"Upstream request rejected"}`},
		{name: "canceled", first: reply(503, "BODY"), second: hang, cancelOn: 2, outcome: "canceled", status: 499, body: `{"error":"Client Closed Request","message":"Request canceled by client"}`},
		{name: "body broken before output", first: reply(503, "BODY"), second: truncated(""), outcome: "body_interrupted", status: 502, body: `{"error":"Failed to read upstream response"}`},
		{name: "body broken after output", first: reply(503, "BODY"), second: truncated("BODY"), outcome: "body_interrupted", status: 200, body: "BODY", aborted: true},
		{name: "rejected 2xx", first: reply(503, "BODY"), second: reply(200, "test-svc-key"), outcome: "rejected", status: 502, body: `{"error":"Upstream response rejected"}`},
		{name: "first attempt success", first: reply(200, "BODY"), status: 200, body: "BODY"},
		{name: "canceled on first attempt", first: hang, cancelOn: 1, status: 499, body: `{"error":"Client Closed Request","message":"Request canceled by client"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			prev := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
			defer slog.SetDefault(prev)

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				if n == tc.cancelOn {
					cancel()
				}
				if n == 1 {
					tc.first(w, r)
				} else {
					tc.second(w, r)
				}
			}))
			defer upstream.Close()

			up := fastUpstream()
			up.baseURL = upstream.URL
			gin.SetMode(gin.TestMode)
			r := gin.New()
			r.NoRoute(NewCatchAllHandler(up, []string{"/group/service/"}))
			req := httptest.NewRequestWithContext(ctx, "GET", "/group/service/CALLERPATH?q=QUERY", nil)
			req.Header.Set("X-Test", "HEADER")
			rec := httptest.NewRecorder()
			func() {
				if tc.aborted {
					defer func() {
						err, _ := recover().(error)
						if !errors.Is(err, http.ErrAbortHandler) {
							t.Error("expected http.ErrAbortHandler")
						}
					}()
				}
				r.ServeHTTP(rec, req)
			}()
			if rec.Code != tc.status || rec.Body.String() != tc.body {
				t.Errorf("response changed: %d %q", rec.Code, rec.Body.String())
			}

			var lines []string
			for line := range strings.Lines(buf.String()) {
				if strings.Contains(line, "upstream retry outcome") {
					lines = append(lines, line)
				}
			}
			if tc.outcome == "" {
				if len(lines) != 0 {
					t.Fatalf("request without a retry logged %q", lines)
				}
				return
			}
			if len(lines) != 1 {
				t.Fatalf("want one outcome line, got %q", lines)
			}
			var event map[string]any
			if err := json.Unmarshal([]byte(lines[0]), &event); err != nil {
				t.Fatal(err)
			}
			if _, ok := event["duration_ms"].(float64); !ok {
				t.Errorf("missing duration: %v", event)
			}
			delete(event, "duration_ms")
			delete(event, "time")
			// The exact field set keeps caller and upstream text out of the event.
			want := map[string]any{"level": "INFO", "msg": "upstream retry outcome", "api": "/group/service/", "attempts": 2.0, "outcome": tc.outcome}
			if len(event) != len(want) {
				t.Errorf("unexpected fields: %v", event)
			}
			for k, v := range want {
				if event[k] != v {
					t.Errorf("%s = %v, want %v", k, event[k], v)
				}
			}
		})
	}
}

func TestRetryOutcome_ClientLeavesDuringBody(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)

	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		// Enough to pass the proxy's write buffer, then an unfinished body.
		_, _ = w.Write(make([]byte, 64<<10))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer upstream.Close()
	proxy := httptest.NewServer(newHandlerEngine(upstream))
	defer proxy.Close()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, proxy.URL+"/svc/getThing", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	cancel()
	proxy.Close() // waits for the handler, so the log is complete

	if logs := buf.String(); strings.Count(logs, "upstream retry outcome") != 1 || !strings.Contains(logs, "outcome=canceled") {
		t.Fatalf("want one canceled outcome, got %q", logs)
	}
}
