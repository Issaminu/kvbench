package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// directoryStats adds the sizes of all files of a database that is a directory. logExtension selects the log files.
func directoryStats(dir, logExtension string) (StorageStats, error) {
	stats := StorageStats{HasAllocatedBytes: true}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if errors.Is(err, os.ErrNotExist) {
			// A compaction can delete a file at any time.
			return nil
		}
		if err != nil || entry.IsDir() {
			return err
		}
		size, err := fileSize(path)
		if err != nil {
			return err
		}
		allocated, ok, err := fileAllocatedBytes(path)
		if err != nil {
			return err
		}
		if ok {
			// Badger makes large files with holes. Only the used part is a size of the database.
			size = min(size, allocated)
		}
		stats.HasAllocatedBytes = stats.HasAllocatedBytes && ok
		stats.AllocatedBytes += allocated
		if filepath.Ext(path) == logExtension {
			stats.LogBytes += size
		} else {
			stats.PrimaryBytes += size
		}
		return nil
	})
	return stats, err
}
