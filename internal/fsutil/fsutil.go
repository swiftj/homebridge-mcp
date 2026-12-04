// Package fsutil holds small file system helpers shared by the server's
// stores. All state is kept in plain files, so every write goes through
// WriteFileAtomic: a reader sees either the old file or the new one, never a
// partial write.
package fsutil

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// WriteFileAtomic replaces the file at path with data, giving it mode perm.
//
// It writes to a temporary file in the same directory, flushes it to disk,
// sets its mode, renames it over path and then flushes the directory so the
// rename itself survives a crash. The temporary file is created with mode
// 0600 and only widened to perm once the data is written, so the contents are
// never readable by more users than perm allows. On any failure the temporary
// file is removed and path is left as it was.
//
// The directory must already exist.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) (err error) {
	dir, base := filepath.Split(path)
	if dir == "" {
		dir = "."
	}
	f, err := os.CreateTemp(dir, "."+base+".tmp-*")
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	tmp := f.Name()
	renamed := false
	defer func() {
		if err != nil && !renamed {
			_ = f.Close() // may already be closed; the error is irrelevant
			_ = os.Remove(tmp)
		}
	}()

	if _, err = f.Write(data); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err = f.Sync(); err != nil {
		return fmt.Errorf("write %s: sync: %w", path, err)
	}
	if err = f.Chmod(perm.Perm()); err != nil {
		return fmt.Errorf("write %s: chmod: %w", path, err)
	}
	if err = f.Close(); err != nil {
		return fmt.Errorf("write %s: close: %w", path, err)
	}
	if err = os.Rename(tmp, path); err != nil {
		return fmt.Errorf("write %s: rename: %w", path, err)
	}
	// The file is in place under its final name, so a failure from here on
	// must not remove anything.
	renamed = true
	if derr := syncDir(dir); derr != nil {
		return fmt.Errorf("write %s: sync directory: %w", path, derr)
	}
	return nil
}

// syncDir flushes a directory's entries to disk.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
