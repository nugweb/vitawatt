package store

import "path/filepath"

// Path returns the database file path for the instance's mode. Simulated data
// lives in its own file so it can never mix with real measurements (PRD D14).
func Path(dataDir string, simulator bool) string {
	if simulator {
		return filepath.Join(dataDir, "vitawatt-sim.db")
	}
	return filepath.Join(dataDir, "vitawatt.db")
}

// PathMode tells whether path names a simulator or real database file.
func PathMode(path string) (simulator, known bool) {
	switch filepath.Base(path) {
	case "vitawatt-sim.db":
		return true, true
	case "vitawatt.db":
		return false, true
	default:
		return false, false
	}
}
