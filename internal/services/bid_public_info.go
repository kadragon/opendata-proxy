package services

var BidPublicInfoSpec = ServiceSpec{
	MountPath:    "/BidPublicInfoService",
	UpstreamPath: "/1230000/ad/BidPublicInfoService",
	AllowedPaths: []string{
		"/getBidPblancListInfoServc",
	},
}
