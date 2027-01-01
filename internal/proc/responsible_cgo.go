//go:build darwin && cgo

package proc

/*
#include <dlfcn.h>
#include <sys/types.h>

// Not in any public header; Chromium and Firefox look it up the same way.
static pid_t responsible_pid(pid_t pid) {
	static pid_t (*fn)(pid_t);
	static int looked;
	if (!looked) {
		fn = (pid_t (*)(pid_t))dlsym(RTLD_DEFAULT, "responsibility_get_pid_responsible_for_pid");
		looked = 1;
	}
	return fn ? fn(pid) : -1;
}
*/
import "C"

// responsiblePID returns the app that macOS holds responsible for pid, e.g. in
// privacy prompts, or -1.
func responsiblePID(pid int) int { return int(C.responsible_pid(C.pid_t(pid))) }
