package proxy

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestFetchWithRetry_5xxExhausted(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer upstream.Close()

	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, upstream.URL, nil)
	_, _, err := fastUpstream().fetchWithRetry(req)
	if err == nil {
		t.Fatal("expected error")
	}
	if calls.Load() != 2 {
		t.Fatalf("want 2 attempts, got %d", calls.Load())
	}
	if err.status != http.StatusBadGateway {
		t.Fatalf("want 502, got %d", err.status)
	}
}

func TestFetchWithRetry_4xxNoRetry(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer upstream.Close()

	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, upstream.URL, nil)
	resp, _, err := fastUpstream().fetchWithRetry(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer resp.Body.Close()

	if calls.Load() != 1 {
		t.Fatalf("4xx must not retry: got %d calls", calls.Load())
	}
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("want 400, got %d", resp.StatusCode)
	}
}

func TestFetchWithRetry_ResponseWarning(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusBadRequest} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var buf bytes.Buffer
			prev := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
			defer slog.SetDefault(prev)

			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
			}))
			defer upstream.Close()

			req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, upstream.URL, nil)
			resp, _, err := fastUpstream().fetchWithRetry(req)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			defer resp.Body.Close()

			logs := buf.String()
			warned := strings.Contains(logs, "level=WARN") && strings.Contains(logs, "phase=response")
			if warned != (status == http.StatusBadRequest) {
				t.Fatalf("unexpected response warning for HTTP %d: %q", status, logs)
			}
		})
	}
}

func TestFetchWithRetry_NetworkErrorScrubsServiceKey(t *testing.T) {
	// Unroutable address forces a connection error whose *url.Error embeds
	// the full request URL, including the secret serviceKey query param.
	const secret = "TOPSECRETKEY1234"
	target := "http://127.0.0.1:1/path?serviceKey=" + secret + "&a=1"

	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, target, nil)
	_, _, err := fastUpstream().fetchWithRetry(req)
	if err == nil {
		t.Fatal("expected network error")
	}
	if strings.Contains(err.message, secret) {
		t.Fatal("serviceKey leaked in error response")
	}
}

func TestFetchWithRetry_Timeout(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(200 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	// The attempt timeout is the only bound on waiting for headers.
	up := fastUpstream()
	up.client.Timeout = 50 * time.Millisecond

	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, upstream.URL, nil)
	_, _, err := up.fetchWithRetry(req)
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if err.status != http.StatusGatewayTimeout {
		t.Fatalf("want 504, got %d", err.status)
	}
	if err.message != "Request timed out" {
		t.Fatalf("unexpected timeout response: %+v", err)
	}
}

func TestFetchWithRetry_UnexpectedUpgrade(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Connection", "Upgrade")
		w.Header().Set("Upgrade", "websocket")
		w.WriteHeader(http.StatusSwitchingProtocols)
	}))
	defer upstream.Close()

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, upstream.URL, nil)
	resp, _, failure := fastUpstream().fetchWithRetry(req)
	if resp != nil {
		resp.Body.Close()
		t.Fatalf("unexpected upstream status %d passed to the body reader", resp.StatusCode)
	}
	if failure != badGateway || calls.Load() != 1 {
		t.Fatalf("want 502 after one call, got %v after %d", failure, calls.Load())
	}
}
