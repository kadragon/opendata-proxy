package services

import "testing"

// Routing is tested on the real router, by TestWorkerRoutes in cmd/server.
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
