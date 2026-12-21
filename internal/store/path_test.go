package store

import (
	"path/filepath"
	"testing"
)

func TestPathSeparatesSimulatorDatabase(t *testing.T) {
	realPath := Path("/data", false)
	simPath := Path("/data", true)
	if realPath != filepath.Join("/data", "vitawatt.db") {
		t.Errorf("real path = %q", realPath)
	}
	if simPath != filepath.Join("/data", "vitawatt-sim.db") {
		t.Errorf("simulator path = %q", simPath)
	}
	if realPath == simPath {
		t.Error("simulator and real databases must be different files")
	}
}
