//go:build race

package cli

// The race detector makes a full load of writers too slow to finish in time.
const raceDetector = true
