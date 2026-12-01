//go:build !windows

package selfupgrade

import (
	"fmt"
	"os"
	"syscall"
)

// ReExecSelf replaces the current process image in-place with newExePath,
// preserving PID, arguments, and environment under systemd/Docker.
func ReExecSelf(newExePath string) error {
	if newExePath == "" {
		return fmt.Errorf("selfupgrade: new executable path is required")
	}
	argv := append([]string(nil), os.Args...)
	if len(argv) == 0 {
		argv = []string{newExePath}
	} else {
		argv[0] = newExePath
	}
	return syscall.Exec(newExePath, argv, os.Environ())
}
