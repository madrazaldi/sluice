// Package sandbox runs programs whose entire network access is the Mullvad
// tunnel, including programs that ignore proxy settings and UDP traffic.
//
// On Linux the program runs in its own network namespace, created without
// privileges through a user namespace. The only way out is a TUN device whose
// other end is a userspace network stack in the main sluice process, which
// forwards every flow through the tunnel. If sluice exits, the program is
// offline; it can never fall back to the host's network.
//
// Other systems have no unprivileged equivalent; see [Supported].
package sandbox

// InitArg, as the first argument, makes the sluice binary act as the process
// that sets up a sandbox from the inside. See [Init].
const InitArg = "__sandbox-init"

// SocketName is the unix socket, in the config directory, on which the main
// process accepts TUN devices.
const SocketName = "sandbox.sock"
