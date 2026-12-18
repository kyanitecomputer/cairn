module src.kyanite.computer/cairn

go 1.27

// Note: github.com/usbarmory/tamago is intentionally not listed here. It is
// supplied by the workspace (go.work -> ../tamago), the fork carrying ASPEED
// AST2700 arm64 SoC/board support, until it lands upstream. Dagger builds
// provide it via an in-container go.work. Listing it with a placeholder version
// breaks module-graph loading.
require (
	github.com/nats-io/nats-server/v2 v2.15.4
	go.opentelemetry.io/contrib/bridges/otelslog v0.21.1
	go.opentelemetry.io/otel/log v1.48.0
	go.opentelemetry.io/otel/sdk/log v1.48.0
)

require (
	github.com/antithesishq/antithesis-sdk-go v0.9.0-default-no-op // indirect
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/go-logr/logr v1.4.4 // indirect
	github.com/go-logr/stdr v1.2.2 // indirect
	github.com/google/go-tpm v0.9.8 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/klauspost/compress v1.21.0 // indirect
	github.com/minio/highwayhash v1.0.4 // indirect
	github.com/nats-io/jwt/v2 v2.9.1 // indirect
	github.com/nats-io/nats.go v1.55.0 // indirect
	github.com/nats-io/nkeys v0.5.1 // indirect
	github.com/nats-io/nuid v1.0.1 // indirect
	go.opentelemetry.io/auto/sdk v1.2.2 // indirect
	go.opentelemetry.io/otel v1.48.0 // indirect
	go.opentelemetry.io/otel/metric v1.48.0 // indirect
	go.opentelemetry.io/otel/sdk v1.48.0 // indirect
	go.opentelemetry.io/otel/trace v1.48.0 // indirect
	golang.org/x/crypto v0.61.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/time v0.16.0 // indirect
)
