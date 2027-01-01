package protocol

import (
	"errors"
	"regexp"
)

var snapshotHexID = regexp.MustCompile(`^[0-9a-fA-F]{1,64}$`)

// ValidateSnapshotID accepts restic hashes and prefixes, Plain marker hashes
// (16 hex digits), and the shared latest selector. Database keys are not
// selectors and must be resolved by the Master before dispatch.
func ValidateSnapshotID(id string) error {
	if id != "latest" && !snapshotHexID.MatchString(id) {
		return errors.New("invalid snapshot ID")
	}
	return nil
}
