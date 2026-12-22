package workspace

import (
	"errors"
	"fmt"
	"math"
)

type Revision uint64

type ErrRevisionConflict struct {
	Current  Revision
	Expected Revision
}

func (conflict *ErrRevisionConflict) Error() string {
	return fmt.Sprintf("workspace revision conflict: current %d, expected %d", conflict.Current, conflict.Expected)
}

func CheckRevision(current, expected Revision) error {
	if current != expected {
		return &ErrRevisionConflict{Current: current, Expected: expected}
	}
	return nil
}

func (current Revision) next() (Revision, error) {
	if current == math.MaxUint64 {
		return 0, errors.New("workspace revision exhausted")
	}
	return current + 1, nil
}
