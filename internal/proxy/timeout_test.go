package proxy

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func TestClientHang(t *testing.T) {
	up := NewUpstream("secret", nil)
	tr := up.client.Transport.(noRedirectTransport).RoundTripper.(*http.Transport)
	if tr.DialContext == nil || tr.TLSHandshakeTimeout <= 0 || tr.TLSHandshakeTimeout > 3*time.Second || up.client.Timeout <= 0 || up.client.Timeout*(maxRetries+1)+up.backoff*maxRetries != UpstreamBudget {
		t.Fatal("dial, TLS and total retry budget must be bounded")
	}
	// A plain TCP peer reads the ClientHello but never completes TLS.
	peer := httptest.NewUnstartedServer(nil)
	defer peer.Listener.Close()
	go func() {
		for {
			conn, err := peer.Listener.Accept()
			if err != nil {
				return
			}
			_, _ = io.Copy(io.Discard, conn)
			_ = conn.Close()
		}
	}()
	tr.TLSHandshakeTimeout = 75 * time.Millisecond
	up.backoff = time.Millisecond
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", "https://"+peer.Listener.Addr().String()+"/test?serviceKey=SECRET&other=PRIVATE", nil)
	_, _, err := up.fetchWithRetry(req)
	if err == nil || err.status != 504 {
		t.Fatalf("expected bounded TLS timeout, got %v", err)
	}
	logs := buf.String()
	if strings.Count(logs, "level=WARN") != 2 || !strings.Contains(logs, "phase=tls") || strings.Contains(logs, "SECRET") || strings.Contains(logs, "PRIVATE") {
		t.Fatalf("unexpected logs %q", logs)
	}
}

func TestBodyHang(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer upstream.Close()
	up := NewUpstream("secret", nil)
	up.baseURL = upstream.URL
	up.client.Timeout = 150 * time.Millisecond
	r := httptest.NewRequestWithContext(t.Context(), "GET", "/test", nil)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = r
	NewHandler(up, "/test")(c)
	c.Writer.WriteHeaderNow()
	if rec.Code != 504 {
		t.Fatalf("expected 504, got %d", rec.Code)
	}
	if got := rec.Body.String(); got != `{"error":"Failed to read upstream response"}` {
		t.Fatalf("unexpected 504 response: %s", got)
	}
}

func TestRedirectBlocked(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/test" {
			t.Error("followed redirect")
		}
		http.Redirect(w, r, "/other", http.StatusFound)
	}))
	defer upstream.Close()
	up := NewUpstream("secret", nil)
	up.baseURL = upstream.URL
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequestWithContext(t.Context(), "GET", "/test", nil)
	NewHandler(up, "/test")(c)
	if rec.Code != 502 || rec.Header().Get("Location") != "" {
		t.Fatalf("redirect returned %d", rec.Code)
	}
}
