package services

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func stubFactory(_ string) gin.HandlerFunc {
	return func(c *gin.Context) { c.Status(http.StatusOK) }
}

func newTestEngine() *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	RegisterAll(r, stubFactory)
	return r
}

func TestAllowedPathCounts(t *testing.T) {
	tests := []struct {
		name  string
		spec  ServiceSpec
		count int
	}{
		{"BidPublicInfo", BidPublicInfoSpec, 1},
		{"PubDataOpnStd", PubDataOpnStdSpec, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if len(tt.spec.AllowedPaths) != tt.count {
				t.Errorf("want %d allowed paths, got %d", tt.count, len(tt.spec.AllowedPaths))
			}
		})
	}
}

func TestUnknownPathReturns404(t *testing.T) {
	r := newTestEngine()
	req := httptest.NewRequestWithContext(context.Background(), "GET", "/BidPublicInfoService/nonexistent", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	// gin returns 404 for unregistered routes
	if rec.Code != http.StatusNotFound {
		t.Fatalf("want 404 for unknown path, got %d", rec.Code)
	}
}

func TestAllowedPathsRouted(t *testing.T) {
	r := newTestEngine()
	for _, spec := range all {
		for _, p := range spec.AllowedPaths {
			path := spec.MountPath + p
			t.Run(path, func(t *testing.T) {
				req := httptest.NewRequestWithContext(context.Background(), "GET", path, nil)
				rec := httptest.NewRecorder()
				r.ServeHTTP(rec, req)

				if rec.Code != http.StatusOK {
					t.Fatalf("route %s: want 200, got %d", path, rec.Code)
				}
			})
		}
	}
}
