package proxy

import (
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
)

// catchAllPathRe restricts forwarded paths to ≥2 segments of URL-safe
// characters, blocking traversal and root-level probes (e.g. /favicon.ico).
var catchAllPathRe = regexp.MustCompile(`^(/[A-Za-z0-9._~-]+){2,}$`)

// NewCatchAllHandler proxies GETs below prefixes to the same path on baseURL.
func NewCatchAllHandler(up *Upstream, baseURL string, prefixes []string) gin.HandlerFunc {
	baseURL = strings.TrimRight(baseURL, "/")
	return func(c *gin.Context) {
		if c.Request.Method != http.MethodGet {
			c.AbortWithStatusJSON(http.StatusMethodNotAllowed, gin.H{
				"error":   "Method Not Allowed",
				"message": "Only GET is supported",
			})
			return
		}

		p := c.Request.URL.Path
		// path.Clean equality rejects "." / ".." segments the regexp's
		// character class would otherwise admit.
		allowed := slices.ContainsFunc(prefixes, func(prefix string) bool { return strings.HasPrefix(p, prefix) })
		if !allowed || !catchAllPathRe.MatchString(p) || path.Clean(p) != p {
			c.AbortWithStatusJSON(http.StatusNotFound, gin.H{
				"error":   "Not Found",
				"message": "Path not allowed",
			})
			return
		}

		up.forward(c, baseURL+p)
	}
}
