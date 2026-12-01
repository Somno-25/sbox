//go:build windows

package selfupgrade

import "errors"

// ErrUnsupportedPlatform is returned when ReExecSelf is invoked on Windows.
var ErrUnsupportedPlatform = errors.New("selfupgrade: in-place self-exec restart is not supported on Windows")

// ReExecSelf returns a clean unsupported error on Windows where execve is unavailable.
func ReExecSelf(_ string) error {
	return ErrUnsupportedPlatform
}
