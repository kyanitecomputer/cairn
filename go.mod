module src.kyanite.computer/cairn

go 1.27.2

require (
	github.com/soypat/lneto v0.4.1-0.20261222195253-4a1a0a057bc1
	github.com/usbarmory/tamago v0.0.0-00010101000000-000000000000
	golang.org/x/sys v0.51.0
	google.golang.org/protobuf v1.36.12
	src.kyanite.computer/aspeed-go v0.0.0-20261226112955-8ece443be73a
	src.kyanite.computer/core v0.0.0-20261226133623-c3a3569e9545
	src.kyanite.computer/dmtf v0.0.0-20261226104045-ec2b051b1170
	src.kyanite.computer/embedded-go-hal v0.0.0-20261217200635-1a06b9d8f0f1
	src.kyanite.computer/redfish v0.0.0-20261225152540-ca0394563bd9
	src.kyanite.computer/schema/gen/go v0.0.0-20261225162420-d7907658d023
	src.kyanite.computer/scree v0.0.0-20261225152653-db10a46eca59
)

require (
	buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go v1.36.11-20260415201107-50325440f8f2.1 // indirect
	connectrpc.com/connect/v2 v2.2.0 // indirect
	github.com/antithesishq/antithesis-sdk-go v0.9.0-default-no-op // indirect
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/coder/websocket v1.8.15 // indirect
	github.com/google/go-tpm v0.9.8 // indirect
	github.com/klauspost/compress v1.21.0 // indirect
	github.com/minio/highwayhash v1.0.4 // indirect
	github.com/nats-io/jwt/v2 v2.9.1 // indirect
	github.com/nats-io/nats-server/v2 v2.15.4 // indirect
	github.com/nats-io/nats.go v1.55.0 // indirect
	github.com/nats-io/nkeys v0.5.1 // indirect
	github.com/nats-io/nuid v1.0.1 // indirect
	github.com/planetscale/vtprotobuf v0.6.0 // indirect
	go.opentelemetry.io/otel v1.48.0 // indirect
	go.opentelemetry.io/otel/trace v1.48.0 // indirect
	golang.org/x/crypto v0.62.0 // indirect
	golang.org/x/time v0.16.0 // indirect
	src.kyanite.computer/scree/jetstream v0.0.0-20261224221030-096490ba59d0 // indirect
)

// The ASPEED support is not upstream yet.
replace github.com/usbarmory/tamago => github.com/kyanitecomputer/tamago v0.0.0-20261219163926-6e5a1051bf0b

// The storage interface is not upstream yet, the same fork as in core.
replace github.com/nats-io/nats-server/v2 => github.com/kyanitecomputer/nats-server/v2 v2.0.0-20261217133753-9d4ff6715d84
