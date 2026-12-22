// Package securefs keeps the core's files closed to other users.
package securefs

import (
	"errors"
	"os"
)

// Dir creates path, or closes an existing folder to other users.
func Dir(path string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return err
	}
	return os.Chmod(path, 0o700)
}

// Open opens or creates path for writing, closed to other users.
func Open(path string, flags int) (*os.File, error) {
	file, err := os.OpenFile(path, flags|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

// Write replaces the contents of path.
func Write(path string, data []byte) error {
	file, err := Open(path, os.O_WRONLY|os.O_TRUNC)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	return errors.Join(err, file.Close())
}
