module github.com/sineferro/tyto

go 1.27

toolchain go1.27.5

require (
	github.com/danielgtaylor/huma/v2 v2.41.0
	github.com/graph-gophers/graphql-go v1.11.3
	github.com/sineferro/libhootl v0.5.0
	github.com/sineferro/roost v0.12.0
	github.com/sineferro/updraft v0.3.0
	github.com/spf13/cobra v1.10.2
	github.com/stmcginnis/gofish v0.29.0
	go.yaml.in/yaml/v3 v3.0.6
	golang.org/x/crypto v0.62.0
	golang.org/x/sys v0.51.0
)

require (
	github.com/getsentry/sentry-go v0.50.1 // indirect
	github.com/inconshreveable/mousetrap v1.1.0 // indirect
	github.com/munnerz/goautoneg v0.0.0-20191010083416-a7dc8b61c822 // indirect
	github.com/pandatix/go-abnf v0.6.0 // indirect
	github.com/prometheus/client_model v0.6.3 // indirect
	github.com/prometheus/common v0.75.0 // indirect
	github.com/spf13/pflag v1.1.0 // indirect
	github.com/yuin/goldmark v1.8.8 // indirect
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/term v0.49.0 // indirect
	golang.org/x/text v0.45.0 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
)

tool (
	github.com/sineferro/libhootl/cmd/release
	github.com/sineferro/libhootl/cmd/timings
)
