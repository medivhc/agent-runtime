// Package errs holds sentinel errors shared by the runtime packages.
package errs

import "errors"

// ErrNotImplemented marks the W-02 skeleton stubs. Implementations replace
// these returns as the corresponding work package lands.
var ErrNotImplemented = errors.New("agent-runtime: not implemented")
