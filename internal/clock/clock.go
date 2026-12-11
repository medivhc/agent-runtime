// Package clock provides the injectable time source used by the runtime.
package clock

import "time"

// Clock is the minimal time source. Tests inject a controllable clock.
type Clock interface {
	Now() time.Time
}

// System is the real clock.
type System struct{}

// Now returns the current local time.
func (System) Now() time.Time { return time.Now() }
