module github.com/medivhc/agent-runtime

go 1.22

require (
	github.com/santhosh-tekuri/jsonschema/v6 v6.0.3
	golang.org/x/sys v0.22.0
	medivhc/tracekit v0.2.0
	modernc.org/sqlite v1.34.5
)

require (
	github.com/dustin/go-humanize v1.0.1 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/mattn/go-isatty v0.0.20 // indirect
	github.com/ncruces/go-strftime v0.1.9 // indirect
	github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect
	golang.org/x/text v0.14.0 // indirect
	modernc.org/libc v1.55.3 // indirect
	modernc.org/mathutil v1.6.0 // indirect
	modernc.org/memory v1.8.0 // indirect
)

// tracekit's module path has no domain, so it cannot be fetched directly.
// Resolve the pinned release from its GitHub module instead of a sibling
// checkout; this keeps a standalone clone buildable.
replace medivhc/tracekit => github.com/medivhc/tracekit v0.2.0
