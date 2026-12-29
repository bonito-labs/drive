//go:build race

package merge

// The race detector makes a merge several times slower, and its memory says nothing about the real one.
const raceDetector = true
