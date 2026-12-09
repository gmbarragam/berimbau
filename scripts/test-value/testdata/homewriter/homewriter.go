// Package homewriter writes a marker under the user's config dir: the stand-in for a
// mutant that defeats a test's isolation and reaches the person's real files.
package homewriter

import (
	"os"
	"path/filepath"
)

// Mark writes HOME's config dir marker and says whether it wrote.
func Mark() bool {
	dir, err := os.UserConfigDir()
	if err != nil {
		return false
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false
	}
	return os.WriteFile(filepath.Join(dir, "test-value-marker"), []byte("x"), 0o644) == nil
}
