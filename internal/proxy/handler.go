package proxy

import "github.com/gin-gonic/gin"

// NewHandler proxies a route to one fixed upstream endpoint.
func NewHandler(up *Upstream, endpoint string) gin.HandlerFunc {
	return func(c *gin.Context) {
		up.forward(c, endpoint)
	}
}
