package api

import "time"

// SetSendTimeout sets the bound of the write of a line of a stream until the test ends.
func SetSendTimeout(d time.Duration) func() {
	before := sendTimeout
	sendTimeout = d
	return func() { sendTimeout = before }
}
