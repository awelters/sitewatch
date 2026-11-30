package planet

import (
	"os"
	"path/filepath"
)

// ContainerFixturesDir is where the container image is expected to ship the fixtures.
const ContainerFixturesDir = "/app/fixtures/planet"

// ResolveFixturesDir returns the configured directory, else fixtures/planet found by walking up
// from the working directory and the executable, else the container path.
func ResolveFixturesDir(configured string) string {
	if configured != "" {
		return configured
	}
	var starts []string
	if wd, err := os.Getwd(); err == nil {
		starts = append(starts, wd)
	}
	if exe, err := os.Executable(); err == nil {
		starts = append(starts, filepath.Dir(exe))
	}
	for _, start := range starts {
		dir := start
		for range 8 {
			candidate := filepath.Join(dir, "fixtures", "planet")
			if info, err := os.Stat(filepath.Join(candidate, "scenes.json")); err == nil && !info.IsDir() {
				return candidate
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	return ContainerFixturesDir
}
