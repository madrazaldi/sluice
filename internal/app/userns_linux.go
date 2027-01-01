package app

import (
	"os"
	"os/exec"
	"strings"
	"syscall"
)

// sandboxProblem returns why "sluice run" cannot work on this system, or "".
func sandboxProblem() string {
	cmd := exec.Command("/proc/self/exe", "version")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNET,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
	}
	if err := cmd.Run(); err != nil {
		if b, _ := os.ReadFile("/proc/sys/kernel/apparmor_restrict_unprivileged_userns"); strings.TrimSpace(string(b)) == "1" {
			return "AppArmor restricts user namespaces"
		}
		return "the system does not allow user namespaces"
	}
	return ""
}
