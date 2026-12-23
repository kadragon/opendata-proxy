package proxy

import (
	"bytes"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// StatusClientClosedRequest mirrors nginx's 499: the client went away before
// the upstream response was ready, so any response body we write is moot.
const StatusClientClosedRequest = 499

func NewClient() *http.Client {
	transport := &http.Transport{
		MaxResponseHeaderBytes: 64 << 10,
		MaxIdleConns:           200,
		MaxIdleConnsPerHost:    200,
		IdleConnTimeout:        90 * time.Second,
		DialContext:            (&net.Dialer{Timeout: 3 * time.Second}).DialContext,
		TLSHandshakeTimeout:    3 * time.Second,
		ResponseHeaderTimeout:  10 * time.Second,
	}

	return &http.Client{
		// Includes DNS, connect, TLS, headers and reading the response body.
		Timeout:       10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport:     transport,
	}
}

func NewHandler(baseURL, upstreamPath, serviceKey string, client *http.Client) gin.HandlerFunc {
	if client == nil {
		panic("NewHandler: client must not be nil")
	}
	return func(c *gin.Context) {
		forward(c, client, baseURL+upstreamPath, serviceKey)
	}
}

func forward(c *gin.Context, client *http.Client, endpoint, serviceKey string) {
	q := c.Request.URL.Query()
	for k := range q {
		if strings.EqualFold(k, "serviceKey") {
			q.Del(k)
		}
	}
	q.Set("serviceKey", serviceKey)
	proxyTarget(c, client, endpoint+"?"+q.Encode())
}

func proxyTarget(c *gin.Context, client *http.Client, target string) {
	req, err := http.NewRequestWithContext(c.Request.Context(), http.MethodGet, target, nil)
	if err != nil {
		slog.Error("build upstream request", "err", "invalid URL", "target", "[redacted]")
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
			"error":   "Internal Server Error",
			"message": "Failed to build upstream request",
		})
		return
	}
	req.Header.Set("User-Agent", RandomUA())

	resp, failure := fetchWithRetry(client, req)
	if failure != nil {
		c.AbortWithStatusJSON(failure.status, gin.H{"error": failure.title, "message": failure.message})
		return
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			slog.Error("upstream failure", "target", safeTarget(req), "phase", "close", "err", failureReason(err))
		}
	}()

	// Error pages may echo the entire request URI, including the service key.
	var body io.Reader = resp.Body
	key := req.URL.Query().Get("serviceKey")
	if resp.StatusCode >= 400 {
		const maxError = 64 << 10
		data, readErr := io.ReadAll(io.LimitReader(body, maxError+1))
		if readErr != nil {
			abortBodyRead(c, req, readErr)
			return
		}
		if len(data) > maxError || containsKey(string(data), key) {
			c.AbortWithStatusJSON(resp.StatusCode, gin.H{"error": "Upstream request rejected"})
			return
		}
		body = bytes.NewReader(data)
	}
	ct := resp.Header.Get("Content-Type")
	if ct == "" || containsKey(ct, key) {
		ct = "application/xml"
	}
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Content-Security-Policy", "default-src 'none'; sandbox")
	c.Header("Content-Type", ct)
	c.Status(resp.StatusCode)

	if _, err := io.Copy(c.Writer, body); err != nil {
		abortBodyRead(c, req, err)
	}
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

func containsKey(value, key string) bool {
	return key != "" && (strings.Contains(value, key) || strings.Contains(value, url.QueryEscape(key)))
}
