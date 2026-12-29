package proxy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/gin-gonic/gin"
)

const (
	upstreamBaseURL = "https://apis.data.go.kr"

	// maxRetries is the number of attempts after the first one.
	maxRetries = 1

	// Includes DNS, connect, TLS, headers and reading the response body.
	attemptTimeout = 10 * time.Second
	retryBackoff   = time.Second

	// UpstreamBudget is the longest one request can spend upstream: every
	// attempt plus the backoff between them. A server must allow
	// more than this to write a response, or it cuts off the 504.
	UpstreamBudget = (maxRetries+1)*attemptTimeout + maxRetries*retryBackoff
)

// Upstream forwards requests to data.go.kr. It owns the host, the service key
// sent to it, the HTTP client policy, retries and the time budget. Share one
// across all routes.
type Upstream struct {
	baseURL    string
	serviceKey string
	keyPattern *regexp.Regexp // serviceKey in any encoded form
	client     *http.Client
	backoff    time.Duration
}

// http.Client parses Location before calling CheckRedirect. Hide it so even a
// malformed redirect reaches fetchWithRetry as a 3xx, not a transport error.
type noRedirectTransport struct{ http.RoundTripper }

func (t noRedirectTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.RoundTripper.RoundTrip(req)
	if err == nil && resp.StatusCode >= 300 && resp.StatusCode < 400 {
		resp.Header.Del("Location")
	}
	return resp, err
}

// NewUpstream returns an Upstream sending through transport, or through the
// bounded default transport when it is nil.
func NewUpstream(serviceKey string, transport http.RoundTripper) *Upstream {
	if transport == nil {
		transport = &http.Transport{
			MaxResponseHeaderBytes: 64 << 10,
			MaxIdleConns:           200,
			MaxIdleConnsPerHost:    200,
			IdleConnTimeout:        90 * time.Second,
			DialContext:            (&net.Dialer{Timeout: 3 * time.Second}).DialContext,
			TLSHandshakeTimeout:    3 * time.Second,
		}
	}
	return &Upstream{
		baseURL:    upstreamBaseURL,
		serviceKey: serviceKey,
		keyPattern: compileKeyPattern(serviceKey),
		client: &http.Client{
			Timeout:   attemptTimeout,
			Transport: noRedirectTransport{transport},
		},
		backoff: retryBackoff,
	}
}

// forward sends the inbound query to path on data.go.kr with the service key
// injected and streams the result back. api names the configured route or prefix
// in logs, because path may come from the caller.
func (u *Upstream) forward(c *gin.Context, api, path string) {
	// URL.Query drops parameters it cannot parse, which would silently widen a search.
	q, err := url.ParseQuery(c.Request.URL.RawQuery)
	if err != nil {
		abortJSON(c, http.StatusBadRequest, "Malformed query string")
		return
	}
	for k := range q {
		if strings.EqualFold(k, "serviceKey") {
			q.Del(k)
		}
	}
	q.Set("serviceKey", u.serviceKey)

	req, err := http.NewRequestWithContext(c.Request.Context(), http.MethodGet, u.baseURL+path+"?"+q.Encode(), nil)
	if err != nil {
		slog.Error("build upstream request", "err", "invalid URL", "target", "[redacted]")
		abortJSON(c, http.StatusInternalServerError, "Failed to build upstream request")
		return
	}
	req.Header.Set("User-Agent", randomUA())

	start := time.Now()
	resp, attempts, failure := u.fetchWithRetry(req)
	outcome := "exhausted"
	if attempts > 1 {
		// Deferred so that an aborted partial response is logged too.
		defer func() {
			if errors.Is(req.Context().Err(), context.Canceled) {
				outcome = "canceled"
			}
			slog.Info("upstream retry outcome", "api", api, "attempts", attempts,
				"duration_ms", time.Since(start).Milliseconds(), "outcome", outcome)
		}()
	}
	if failure != nil {
		abortJSON(c, failure.status, failure.message)
		return
	}
	outcome = "body_interrupted"
	defer func() {
		if err := resp.Body.Close(); err != nil {
			slog.Error("upstream failure", "target", safeTarget(req), "phase", "close", "err", failureReason(err))
		}
	}()

	// Error pages may echo the entire request URI, including the service key.
	var body io.Reader = resp.Body
	if resp.StatusCode >= 400 {
		const maxError = 64 << 10
		data, readErr := io.ReadAll(io.LimitReader(body, maxError+1))
		if readErr != nil {
			abortBodyRead(c, req, readErr)
			return
		}
		if len(data) > maxError || u.containsKey(string(data)) {
			c.AbortWithStatusJSON(resp.StatusCode, gin.H{"error": "Upstream request rejected"})
			outcome = "delivered"
			return
		}
		body = bytes.NewReader(data)
	}
	ct := resp.Header.Get("Content-Type")
	if ct == "" || u.containsKey(ct) {
		ct = "application/xml"
	}
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Content-Security-Policy", "default-src 'none'; sandbox")
	c.Header("Content-Type", ct)
	c.Status(resp.StatusCode)

	if _, err := io.Copy(c.Writer, body); err != nil {
		abortBodyRead(c, req, err)
		return
	}
	// Otherwise Gin's NoRoute handler replaces an empty upstream 404 with its own page.
	c.Writer.WriteHeaderNow()
	outcome = "delivered"
}

func abortBodyRead(c *gin.Context, req *http.Request, err error) {
	slog.Warn("upstream failure", "target", safeTarget(req), "phase", "body", "err", failureReason(err))
	if c.Writer.Written() {
		// The status is committed. Abort instead of completing a truncated response.
		panic(http.ErrAbortHandler)
	}
	c.Header("Content-Type", "application/json")
	c.AbortWithStatusJSON(gatewayFailure(err).status, gin.H{"error": "Failed to read upstream response"})
}

func (u *Upstream) containsKey(value string) bool {
	return u.serviceKey != "" && u.keyPattern.MatchString(value)
}

// compileKeyPattern matches key with each character written literally or in an
// equivalent encoded form, so partial and mixed encodings match as well.
func compileKeyPattern(key string) *regexp.Regexp {
	var b strings.Builder
	for _, r := range key {
		b.WriteString(encodedForms(r, 2))
	}
	return regexp.MustCompile(b.String() + "|" + regexp.QuoteMeta(url.QueryEscape(key)))
}

var namedReferences = map[rune]string{'&': "amp", '%': "percnt", '\\': "bsol", '+': "plus", '/': "sol", '=': "equals"}

// encodedForms returns a pattern for r as is, percent-encoded, backslash-escaped
// or as a character reference. The character that starts an escape may itself be
// encoded, up to depth layers in total. Only escapes ignore case, never r itself.
func encodedForms(r rune, depth int) string {
	literal := regexp.QuoteMeta(string(r))
	if depth == 0 {
		return literal
	}
	percent, backslash, amp := encodedForms('%', depth-1), encodedForms('\\', depth-1), encodedForms('&', depth-1)
	forms := []string{
		literal,
		fmt.Sprintf(`%s(?i:(?:u00)?%02x)`, percent, r),
		fmt.Sprintf(`%s+(?i:(?:u00|x)%02x)`, backslash, r),
		fmt.Sprintf(`%s#(?i:0*%d|x0*%x);`, amp, r, r),
	}
	if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
		forms = append(forms, backslash+"+"+literal) // Before a letter or digit, a backslash means something else.
	}
	if name, ok := namedReferences[r]; ok {
		forms = append(forms, amp+name+";")
	}
	if r == ' ' {
		forms = append(forms, `\+`) // As in a query string.
	}
	return "(?:" + strings.Join(forms, "|") + ")"
}
