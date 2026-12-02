//go:build race

package server

// raceEnabled skips allocation counts: the race runtime allocates in the
// background, so AllocsPerRun is noisy under -race.
const raceEnabled = true
