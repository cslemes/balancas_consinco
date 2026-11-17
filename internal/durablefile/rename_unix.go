//go:build !windows

package durablefile

import (
	"os"
	"path/filepath"
)

// Rename publishes a synced temporary file in the same directory.
func Rename(source, destination string) error {
	dir, err := os.Open(filepath.Dir(destination))
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := os.Rename(source, destination); err != nil {
		return err
	}
	return dir.Sync()
}
