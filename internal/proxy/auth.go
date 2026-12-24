package proxy

import (
	"crypto/subtle"
	"net/http"

	"github.com/gin-gonic/gin"
)

func AuthMiddleware(expectedKey string) gin.HandlerFunc {
	expected := []byte(expectedKey)
	return func(c *gin.Context) {
		got := []byte(c.GetHeader("x-api-key"))
		if subtle.ConstantTimeCompare(got, expected) != 1 {
			abortJSON(c, http.StatusUnauthorized, "Invalid or missing x-api-key header")
			return
		}
		c.Next()
	}
}
