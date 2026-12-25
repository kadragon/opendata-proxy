package proxy

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// statusClientClosedRequest mirrors nginx's 499: the client went away before
// the upstream response was ready, so any response body we write is moot.
const statusClientClosedRequest = 499

// abortJSON ends the request with the proxy's own error body. Callers pass
// only client-safe text: message reaches the client unchanged.
func abortJSON(c *gin.Context, status int, message string) {
	title := http.StatusText(status)
	if status == statusClientClosedRequest {
		title = "Client Closed Request" // not a registered status, so net/http has no text
	}
	c.AbortWithStatusJSON(status, gin.H{"error": title, "message": message})
}
