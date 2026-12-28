//go:build !linux

package handoff

import (
	"errors"
	"os"
)

func Available() bool {
	return false
}

func Ready() error {
	return nil
}

func Store(_ *State) error {
	return errors.ErrUnsupported
}

func Receive() (*State, error) {
	return nil, nil
}

func statFile(_ *os.File) (inode uint64, isSocket bool, err error) {
	return 0, false, errors.ErrUnsupported
}
