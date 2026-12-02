//go:build !linux

package sub

func lockKnockSession() (func(), bool) { return func() {}, true }
