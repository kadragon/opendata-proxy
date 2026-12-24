package services

import (
	"github.com/gin-gonic/gin"
)

type ServiceSpec struct {
	MountPath    string   // public prefix
	UpstreamPath string   // prefix on the upstream host
	AllowedPaths []string // operations below both prefixes
}

// HandlerFactory constructs a gin.HandlerFunc for one upstream path.
type HandlerFactory func(path string) gin.HandlerFunc

var all = []ServiceSpec{
	BidPublicInfoSpec,
	PubDataOpnStdSpec,
}

// DirectPrefixes lists services whose operations are used without a short alias.
var DirectPrefixes = []string{
	"/B553457/cultureinfo/",
}

func RegisterAll(r *gin.Engine, factory HandlerFactory) {
	for _, s := range all {
		grp := r.Group(s.MountPath)
		for _, p := range s.AllowedPaths {
			grp.GET(p, factory(s.UpstreamPath+p))
		}
	}
}
