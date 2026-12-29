package proxy

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"
)

// Synthetic, with the characters of a base64 key.
const filterKey = "synthetic+key/for+tests/" + "0123456789abcdef=="

// serveParts returns the proxy's response to an upstream that sends each part
// in its own flush, over real connections.
func serveParts(t *testing.T, key string, parts ...string) (*http.Response, string, error) {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		for _, part := range parts {
			_, _ = io.WriteString(w, part)
			w.(http.Flusher).Flush()
		}
	}))
	defer upstream.Close()
	proxy := httptest.NewServer(newHandlerEngineWith(NewUpstream(key, nil), upstream))
	defer proxy.Close()

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, proxy.URL+"/svc/getThing", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return resp, string(body), err
}

func TestStream_RejectedBeforeOutput(t *testing.T) {
	encoded := strings.NewReplacer("+", "%2B", "/", `\/`, "=", "&#61;").Replace(filterKey)
	for name, parts := range map[string][]string{
		"raw":                {filterKey},
		"encoded":            {encoded},
		"split across reads": {filterKey[:1], filterKey[1:40], filterKey[40:]},
		"split in an escape": {encoded[:11], encoded[11:]},
	} {
		t.Run(name, func(t *testing.T) {
			resp, body, err := serveParts(t, filterKey, parts...)
			if err != nil || resp.StatusCode != http.StatusBadGateway || body != `{"error":"Upstream response rejected"}` {
				t.Fatalf("want the generic 502, got %d %.80q %v", resp.StatusCode, body, err)
			}
			if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
				t.Fatalf("wrong Content-Type: %s", ct)
			}
		})
	}
}

func TestStream_RejectedAfterOutput(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)

	// More than one read, so the caller has the status before the match.
	lead := strings.Repeat("0123456789 ", 20<<10)
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		for _, part := range []string{lead, filterKey[:20], filterKey[20:] + " tail"} {
			_, _ = io.WriteString(w, part)
			w.(http.Flusher).Flush()
		}
	}))
	defer upstream.Close()
	up := NewUpstream(filterKey, nil)
	up.backoff = time.Millisecond
	proxy := httptest.NewServer(newHandlerEngineWith(up, upstream))
	defer proxy.Close()

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, proxy.URL+"/svc/getThing", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err == nil {
		t.Fatal("a cut-off response must not look complete")
	}
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(lead, string(body)) {
		t.Fatalf("part of the match was delivered: status %d, %d bytes", resp.StatusCode, len(body))
	}
	proxy.Close() // waits for the handler, so the log is complete
	if logs := buf.String(); strings.Count(logs, "outcome=rejected") != 1 || strings.Contains(logs, filterKey) {
		t.Fatalf("want one rejected outcome, got %q", logs)
	}
}

func TestStream_UnmatchedBodiesUnchanged(t *testing.T) {
	near := filterKey[:len(filterKey)-1]
	for name, body := range map[string]string{
		"empty":                 "",
		"small":                 `{"a":"한글 %2B \\u002b &amp;"}`,
		"ends in partial match": "x" + near,
		"almost matches":        strings.Repeat(near+".", 2000),
		"not UTF-8":             strings.Repeat("\xff\xfe\x00\xea", 50_000),
		"large":                 strings.Repeat(`{"bidNtceNm":"공사 a%20b","url":"https:\/\/x.kr\/?a=1&b=2"},`, 60_000),
		"long pending escape":   filterKey[:3] + strings.Repeat(`\`, 3<<20),
		"repeated first byte":   strings.Repeat(filterKey[:1], 3<<20),
	} {
		t.Run(name, func(t *testing.T) {
			resp, got, err := serveParts(t, filterKey, body)
			if err != nil || resp.StatusCode != http.StatusOK || got != body {
				t.Fatalf("changed: status %d, %d of %d bytes, %v", resp.StatusCode, len(got), len(body), err)
			}
			if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
				t.Fatalf("wrong Content-Type: %s", ct)
			}
		})
	}
}

// chunks returns at most size bytes per read, with size varying by r.
type chunks struct {
	data string
	r    *rand.Rand
}

func (c *chunks) Read(p []byte) (int, error) {
	if c.data == "" {
		return 0, io.EOF
	}
	n := copy(p[:min(len(p), 1+c.r.IntN(9))], c.data)
	c.data = c.data[n:]
	return n, nil
}

// The regexp built from the same pattern is the reference for every decision.
func TestKeyMatcher_AgreesWithRegexp(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for _, key := range []string{"ab+c/d==", "aab\\&%a", "0a25%", "%25%", "x \u00a0=", "aaaa"} {
		re := regexp.MustCompile(keyPattern(key))
		m := newKeyMatcher(key)
		forms := func(c string) []string {
			b := c[0]
			return []string{
				c, c, c, url.QueryEscape(c), "\\" + c, `\\` + c, "&" + c,
				fmt.Sprintf("%%%02x", b), fmt.Sprintf("%%25%02X", b), fmt.Sprintf(`\u00%02x`, b),
				fmt.Sprintf("&#%d;", b), fmt.Sprintf("&#x00%X;", b), fmt.Sprintf(`\\x26#%d;`, b), fmt.Sprintf("&amp;#%d;", b),
			}
		}
		hits := 0
		for range 1000 {
			var b strings.Builder
			for range r.IntN(3) {
				b.WriteString(key[:r.IntN(len(key))]) // Overlapping false starts.
			}
			for _, c := range key {
				if r.IntN(12) == 0 {
					continue // Usually leaves a near miss.
				}
				f := forms(string(c))
				b.WriteString(f[r.IntN(len(f))])
			}
			b.WriteString("a tail")
			body := b.String()

			loc := re.FindStringIndex(bytesAsRunes(body))
			want := loc != nil
			if got := m.contains(body); got != want {
				t.Fatalf("key %q in %q: got %v, want %v", key, body, got, want)
			}
			var out strings.Builder
			err := m.copyUnmatched(&out, &chunks{body, r})
			if want {
				hits++
				start := len([]rune(bytesAsRunes(body)[:loc[0]]))
				if !errors.Is(err, errKeyFound) || !strings.HasPrefix(body[:start], out.String()) {
					t.Fatalf("key %q in %q: delivered %q, %v", key, body, out.String(), err)
				}
			} else if err != nil || out.String() != body {
				t.Fatalf("key %q: %q became %q, %v", key, body, out.String(), err)
			}
		}
		if hits < 50 || hits > 950 {
			t.Errorf("key %q: %d hits test only one side", key, hits)
		}
	}
}

func TestCopyUnmatched_PassesReadErrorAfterOutput(t *testing.T) {
	var out strings.Builder
	src := io.MultiReader(strings.NewReader("BODY "), iotest.ErrReader(io.ErrUnexpectedEOF))
	if err := newKeyMatcher(filterKey).copyUnmatched(&out, src); !errors.Is(err, io.ErrUnexpectedEOF) || out.String() != "BODY " {
		t.Fatalf("got %q, %v", out.String(), err)
	}
}

func TestCopyUnmatched_PaddedBeyondBuffer(t *testing.T) {
	body := filterKey[:9] + strings.Repeat(`\`, 3*maxHeld) + filterKey[9:]
	var out strings.Builder
	err := newKeyMatcher(filterKey).copyUnmatched(&out, strings.NewReader(body))
	if !errors.Is(err, errKeyFound) || len(out.String()) > len(body)-maxHeld {
		t.Fatalf("delivered %d of %d bytes, %v", out.Len(), len(body), err)
	}
}
