package update

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
)

// VerifyRestoredGroup proves that a rollback restored the whole program group to the saved previous
// images. Every replaced target must be byte-identical to its preimage, and a program that had no
// preimage (a program the update added) must have been removed. It is the identity half of the
// retired-rollback cleanup gate: a durable rollback receipt says which direction was taken, while
// this says the programs currently on disk are actually that previous group.
func VerifyRestoredGroup(p Pending) error {
	if p.Prev == "" {
		return errors.New("restored group is missing the hub preimage")
	}
	if err := identicalFiles(p.Target, p.Prev); err != nil {
		return fmt.Errorf("hub program is not the saved previous image: %w", err)
	}
	for _, s := range p.Programs {
		if s.Target == "" {
			continue
		}
		if s.Prev == "" {
			if _, err := os.Lstat(s.Target); err == nil {
				return fmt.Errorf("added program still present after rollback: %s", s.Target)
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
			continue
		}
		if err := identicalFiles(s.Target, s.Prev); err != nil {
			return fmt.Errorf("program %s is not the saved previous image: %w", s.Target, err)
		}
	}
	return nil
}

// identicalFiles compares two files by their SHA-256 digest without loading either into memory.
func identicalFiles(a, b string) error {
	ha, err := fileSHA256(a)
	if err != nil {
		return err
	}
	hb, err := fileSHA256(b)
	if err != nil {
		return err
	}
	if ha != hb {
		return errors.New("content differs from the preimage")
	}
	return nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
