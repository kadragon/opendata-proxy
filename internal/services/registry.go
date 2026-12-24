package services

import (
	"github.com/gin-gonic/gin"
)

type ServiceSpec struct {
	MountPath    string
	BaseURL      string
	AllowedPaths []string
}

// HandlerFactory constructs a gin.HandlerFunc for one upstream endpoint URL.
type HandlerFactory func(endpoint string) gin.HandlerFunc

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
			grp.GET(p, factory(s.BaseURL+p))
		}
	}
}
