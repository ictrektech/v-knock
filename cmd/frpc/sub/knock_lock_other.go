//go:build !linux

package sub

import "errors"

func lockKnockKeys(string) (func(), error) {
	return nil, errors.New("managed Knock SSH sessions require Linux")
}
