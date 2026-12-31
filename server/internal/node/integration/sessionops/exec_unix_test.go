//go:build unix

package sessionops_test

import "syscall"

func execProcess(argv0 string, argv, envv []string) int {
	_ = syscall.Exec(argv0, argv, envv)
	return 1
}
