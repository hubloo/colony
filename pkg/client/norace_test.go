//go:build !race

package client_test

// raceEnabled tells that the tests run with the race detector, and the colony they build too, so
// that it reuses the packages the tests already built.
const raceEnabled = false
