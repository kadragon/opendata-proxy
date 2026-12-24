package main

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/kadragon/opendata-proxy/internal/proxy"
)

type fakeTransport func(*http.Request) (*http.Response, error)

func (f fakeTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestWriteTimeoutOutlastsUpstreamBudget(t *testing.T) {
	srv := newServer(":0", nil)
	if srv.WriteTimeout != 23*time.Second || srv.WriteTimeout <= proxy.UpstreamBudget {
		t.Fatalf("write timeout %v must stay 23s and exceed the upstream budget %v", srv.WriteTimeout, proxy.UpstreamBudget)
	}
}

// A deploy must not cut off requests that the server accepted before SIGTERM.
func TestShutdownOutlastsRequests(t *testing.T) {
	if wt := newServer(":0", nil).WriteTimeout; shutdownTimeout < wt {
		t.Errorf("shutdown timeout %v must cover the write timeout %v", shutdownTimeout, wt)
	}

	compose, err := os.ReadFile("../../docker-compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^    stop_grace_period: (\S+)$`).FindSubmatch(compose)
	if m == nil {
		t.Fatal("docker-compose.yaml sets no stop_grace_period")
	}
	grace, err := time.ParseDuration(string(m[1]))
	if err != nil {
		t.Fatal(err)
	}
	if grace <= shutdownTimeout {
		t.Errorf("stop_grace_period %v must exceed the shutdown timeout %v", grace, shutdownTimeout)
	}
}

func TestWorkerRoutes(t *testing.T) {
	var target string
	up := proxy.NewUpstream("upstream", fakeTransport(func(r *http.Request) (*http.Response, error) {
		target = r.URL.Path
		if r.URL.Scheme != "https" || r.URL.Host != "apis.data.go.kr" || r.Header.Get("x-api-key") != "" || r.URL.RawQuery != "serviceKey=upstream" {
			t.Error("unexpected upstream request")
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Set-Cookie": {"a=b"}, "Access-Control-Allow-Origin": {"*"}}, Body: io.NopCloser(strings.NewReader("ok"))}, nil
	}))
	router := newRouter("worker", up)
	const route = "/B553457/cultureinfo/area2"
	for _, tc := range []struct {
		method, path, key, body string
		status                  int
		want                    string
	}{
		{"GET", "/health", "", "", 200, ""},
		{"OPTIONS", route, "", "", 401, ""},
		{"GET", route, "", "", 401, ""},
		{"GET", "/BidPublicInfoService/getBidPblancListInfoServc", "wrong", "", 401, ""},
		{"GET", "/BidPublicInfoService/getBidPblancListInfoServc", "worker", "", 200, "/1230000/ad/BidPublicInfoService/getBidPblancListInfoServc"},
		{"GET", route + "?SERVICEKEY=other", "worker", "", 200, route},
		{"GET", "/PubDataOpnStdService/getDataSetOpnStdBidPblancInfo", "worker", "", 200, "/1230000/ao/PubDataOpnStdService/getDataSetOpnStdBidPblancInfo"},
		{"GET", "/B553457/cultureinfo/detail2", "worker", "", 200, "/B553457/cultureinfo/detail2"},
		{"GET", "/1230000/ad/BidPublicInfoService/getBidPblancListInfoServc", "worker", "", 404, ""},
		{"GET", "/1230000/ao/PubDataOpnStdService/getDataSetOpnStdBidPblancInfo", "worker", "", 404, ""},
		{"GET", "/B553457/cultureinfo0/area2", "worker", "", 404, ""},
		{"GET", "/unknown/service/list", "worker", "", 404, ""},
		{"GET", "/BidPublicInfoService/nonexistent", "worker", "", 404, ""},
		{"GET", route + "?q=" + strings.Repeat("x", 8192), "worker", "", 414, ""},
		{"GET", "/BidPublicInfoService/getBidPblancListInfoServc", "worker", "payload", 413, ""},
	} {
		target = ""
		req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("x-api-key", tc.key)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != tc.status || target != tc.want || rec.Header().Get("Access-Control-Allow-Origin") != "" || rec.Header().Get("Set-Cookie") != "" {
			t.Errorf("%.70s: status %d target %q headers %v", tc.path, rec.Code, target, rec.Header())
		}
	}
}

func TestTruncatedResponseAborts(t *testing.T) {
	up := proxy.NewUpstream("upstream", fakeTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(io.MultiReader(strings.NewReader("partial"), brokenBody{}))}, nil
	}))
	router := newRouter("worker", up)
	req := httptest.NewRequestWithContext(t.Context(), "GET", "/BidPublicInfoService/getBidPblancListInfoServc", nil)
	req.Header.Set("x-api-key", "worker")
	defer func() {
		err, _ := recover().(error)
		if !errors.Is(err, http.ErrAbortHandler) {
			t.Error("partial response must abort the HTTP stream")
		}
	}()
	router.ServeHTTP(httptest.NewRecorder(), req)
}

type brokenBody struct{}

func (brokenBody) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestConcurrencyLimit(t *testing.T) {
	started := make(chan struct{}, 33)
	release := make(chan struct{})
	up := proxy.NewUpstream("upstream", fakeTransport(func(r *http.Request) (*http.Response, error) {
		started <- struct{}{}
		select {
		case <-release:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
		return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
	}))
	router := newRouter("worker", up)
	call := func() int {
		req := httptest.NewRequestWithContext(t.Context(), "GET", "/BidPublicInfoService/getBidPblancListInfoServc", nil)
		req.Header.Set("x-api-key", "worker")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec.Code
	}
	done := make(chan int, 32)
	for range 32 {
		go func() { done <- call() }()
	}
	for range 32 {
		select {
		case <-started:
		case code := <-done:
			close(release)
			t.Fatalf("early response %d", code)
		}
	}
	code := call()
	close(release)
	if code != 429 {
		t.Errorf("got %d at capacity", code)
	}
	for range 32 {
		if <-done != 200 {
			t.Error("expected normal completion")
		}
	}
	if call() != 200 {
		t.Error("slot was not released")
	}
}
