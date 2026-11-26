//go:build !darwin && !linux

package session

import "errors"

func renameExclusive(src, dest string) error {
	return errors.ErrUnsupported
}
