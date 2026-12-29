package proxy

import "github.com/gin-gonic/gin"

// NewHandler proxies a route to one fixed upstream path.
func NewHandler(up *Upstream, path string) gin.HandlerFunc {
	return func(c *gin.Context) {
		up.forward(c, path, path)
	}
}
