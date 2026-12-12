// Package buildinfo carries release metadata injected at build time.
//
// The defaults keep `go build ./cmd/agent-runtime` useful for local
// development. Release builds override the variables with:
//
//	go build -ldflags "\
//	  -X github.com/medivhc/agent-runtime/internal/buildinfo.Version=0.7.0 \
//	  -X github.com/medivhc/agent-runtime/internal/buildinfo.Commit=$(git rev-parse --short HEAD) \
//	  -X github.com/medivhc/agent-runtime/internal/buildinfo.BuildDate=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
package buildinfo

// These variables are intentionally vars so -ldflags -X can replace them.
var (
	Version   = "0.7.0-dev"
	Commit    = "unknown"
	BuildDate = "unknown"
)

// String returns a human-readable version line for the `version` subcommand.
func String() string {
	s := Version
	if Commit != "" && Commit != "unknown" {
		s += " (" + Commit + ")"
	}
	if BuildDate != "" && BuildDate != "unknown" {
		s += " built " + BuildDate
	}
	return s
}
