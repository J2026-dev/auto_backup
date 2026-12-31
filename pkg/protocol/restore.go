package protocol

import (
	"errors"
	"path"
	"strings"
)

// ValidateRestorePaths applies Linux path rules on both sides of the queue.
// Restic interprets the destination as a root, not a single output file.
func ValidateRestorePaths(target string, includes []string) error {
	if !restorePath(target) || strings.TrimSpace(target) != target {
		return errors.New("restore destination must be an absolute, non-root directory without . or .. components")
	}
	for _, item := range includes {
		if !restorePath(item) || strings.ContainsAny(item, "*?[") {
			return errors.New("restore selection must contain exact absolute paths without wildcard patterns")
		}
	}
	return nil
}

func restorePath(p string) bool {
	if !path.IsAbs(p) || path.Clean(p) == "/" || strings.ContainsAny(p, "\x00\r\n") {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		if part == ".." || part == "." {
			return false
		}
	}
	return true
}
