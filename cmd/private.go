package cmd

import "os"

// createPrivate opens path for writing, truncated, readable by the owner only:
// heap snapshots and recordings hold whatever the page held. An existing file
// is tightened too.
func createPrivate(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, err
	}
	_ = f.Chmod(0o600)
	return f, nil
}
