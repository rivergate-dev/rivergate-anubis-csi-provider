module github.com/rivergate-dev/rivergate-anubis-csi-provider

go 1.27.0

require (
	github.com/rivergate-dev/rivergate-sdk-go v0.1.0
	google.golang.org/grpc v1.85.0
	sigs.k8s.io/secrets-store-csi-driver v1.6.2
)

require (
	golang.org/x/net v0.62.0 // indirect
	golang.org/x/sys v0.50.0 // indirect
	golang.org/x/text v0.44.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20261026165753-2ffab32bce7e // indirect
	google.golang.org/protobuf v1.36.12 // indirect
)

replace github.com/rivergate-dev/rivergate-sdk-go => ../rivergate-sdk-go
