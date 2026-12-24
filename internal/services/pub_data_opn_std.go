package services

var PubDataOpnStdSpec = ServiceSpec{
	MountPath:    "/PubDataOpnStdService",
	UpstreamPath: "/1230000/ao/PubDataOpnStdService",
	AllowedPaths: []string{
		"/getDataSetOpnStdBidPblancInfo",
	},
}
