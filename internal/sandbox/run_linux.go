package sandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"github.com/madrazaldi/sluice/internal/bypass"
	"golang.org/x/sys/unix"
)

// Supported reports whether sandboxes exist on this system.
const Supported = true

const (
	tunName = "sluice0"
	tunMTU  = 1500

	connFD = 3 // the connection to the main process, in Init

	// maxHello is the size of the message that describes the program. JSON may
	// need six bytes for one of the up to 4096 in a path.
	maxHello = 32 << 10
)

var (
	tunAddr  = netip.MustParsePrefix("10.111.0.2/24")
	tunAddr6 = netip.MustParsePrefix("fd73:6c75:6963::2/64")
)

// Run runs args in a sandbox served by the main process using dir, and returns
// the program's exit status. With follow, the user's rules apply to it.
func Run(dir string, args []string, follow bool) (int, error) {
	path, err := exec.LookPath(args[0])
	if err != nil {
		return 127, err
	}
	if path, err = filepath.Abs(path); err != nil {
		return 127, err
	}
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: filepath.Join(dir, SocketName), Net: "unix"})
	if err != nil {
		return 1, fmt.Errorf("sluice is not running: %w", err)
	}
	defer conn.Close()
	f, err := conn.File()
	if err != nil {
		return 1, err
	}
	defer f.Close()
	self, err := os.Executable()
	if err != nil {
		return 1, err
	}
	hello, err := json.Marshal(Program{Path: path, FollowRules: follow})
	if err != nil {
		return 1, err
	}
	cmd := exec.Command(self, append([]string{InitArg, dir, string(hello), path}, args...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.ExtraFiles = []*os.File{f}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags: unix.CLONE_NEWUSER | unix.CLONE_NEWNET | unix.CLONE_NEWNS,
		// The program keeps the user's identity, so files work as usual.
		UidMappings: []syscall.SysProcIDMap{{ContainerID: os.Getuid(), HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: os.Getgid(), HostID: os.Getgid(), Size: 1}},
		// Init needs these inside the namespaces; it drops them again.
		AmbientCaps: []uintptr{unix.CAP_NET_ADMIN, unix.CAP_SYS_ADMIN},
	}
	// The terminal delivers ^C to the program too; let it decide.
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, unix.SIGINT, unix.SIGTERM, unix.SIGHUP, unix.SIGQUIT)
	if err := cmd.Start(); err != nil {
		if errors.Is(err, fs.ErrPermission) || errors.Is(err, unix.ENOSPC) {
			err = fmt.Errorf("%w (unprivileged user namespaces seem to be disabled; see the README)", err)
		}
		return 1, fmt.Errorf("creating the sandbox: %w", err)
	}
	go func() {
		for s := range sigs {
			if s != unix.SIGINT && s != unix.SIGQUIT {
				cmd.Process.Signal(s)
			}
		}
	}()
	err = cmd.Wait()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if ws, ok := exit.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal()), nil
		}
		return exit.ExitCode(), nil
	}
	return 0, err
}

// Init runs inside the new namespaces. It sets up the network, then replaces
// itself with the program. args are the config directory, a description for the
// main process, the program's path and its argument vector.
func Init(args []string) error {
	if len(args) < 4 {
		return errors.New("not meant to be run by hand")
	}
	runtime.LockOSThread() // capabilities are per thread
	dir, hello, path, argv := args[0], args[1], args[2], args[3:]
	if err := setupDNS(dir); err != nil {
		return fmt.Errorf("sandbox DNS: %w", err)
	}
	tun, err := setupNetwork()
	if err != nil {
		return fmt.Errorf("sandbox network: %w", err)
	}
	if err := sendTUN(tun, hello); err != nil {
		return fmt.Errorf("sandbox handover: %w", err)
	}
	unix.Close(tun)
	// The program inherits connFD: the main process serves the TUN device until
	// the last process of the sandbox is gone.
	if err := unix.Prctl(unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_CLEAR_ALL, 0, 0, 0); err != nil {
		return err
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return err
	}
	return unix.Exec(path, argv, cleanEnv(os.Environ()))
}

// cleanEnv removes proxy settings. They usually point at a loopback address,
// which is a different one in here.
func cleanEnv(env []string) (out []string) {
	for _, e := range env {
		k, _, _ := strings.Cut(strings.ToLower(e), "=")
		switch k {
		case "http_proxy", "https_proxy", "all_proxy", "ftp_proxy", "auto_proxy", "no_proxy":
		default:
			out = append(out, e)
		}
	}
	return append(out, "SLUICE_SANDBOX=1")
}

// setupDNS makes name lookups go through the TUN device. Without this they would
// use the exit node, through the unix sockets of systemd-resolved or nscd.
func setupDNS(dir string) error {
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("making mounts private: %w", err)
	}
	for _, sock := range []string{
		"/run/systemd/resolve/io.systemd.Resolve",
		"/run/systemd/resolve/io.systemd.Resolve.Monitor",
		"/run/nscd/socket", "/var/run/nscd/socket",
	} {
		if _, err := os.Stat(sock); err != nil {
			continue
		}
		if err := unix.Mount("/dev/null", sock, "", unix.MS_BIND, ""); err != nil {
			return fmt.Errorf("masking %s: %w", sock, err)
		}
	}
	for name, content := range map[string]string{
		"/etc/resolv.conf":   "nameserver " + bypass.DNSAddr.Addr().String() + "\noptions edns0\n",
		"/etc/nsswitch.conf": nsswitch(),
	} {
		target, err := filepath.EvalSymlinks(name)
		if errors.Is(err, fs.ErrNotExist) && name == "/etc/nsswitch.conf" {
			continue // musl
		}
		if err != nil {
			return err
		}
		tmp, err := os.CreateTemp(dir, "sandbox-*")
		if err != nil {
			return err
		}
		_, err = tmp.WriteString(content)
		if err == nil {
			err = tmp.Chmod(0o644)
		}
		tmp.Close()
		if err == nil {
			err = unix.Mount(tmp.Name(), target, "", unix.MS_BIND, "")
		}
		os.Remove(tmp.Name()) // the mount keeps the content
		if err != nil {
			return fmt.Errorf("replacing %s: %w", target, err)
		}
	}
	return nil
}

// nsswitch returns the host's configuration with plain DNS for host names.
func nsswitch() string {
	b, _ := os.ReadFile("/etc/nsswitch.conf")
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(strings.TrimSpace(l), "hosts:") {
			out = append(out, l)
		}
	}
	return strings.Join(append(out, "hosts: files myhostname dns", ""), "\n")
}

// setupNetwork creates the TUN device and returns its descriptor.
func setupNetwork() (int, error) {
	tun, err := unix.Open("/dev/net/tun", unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		return 0, fmt.Errorf("/dev/net/tun: %w", err)
	}
	ifr, err := unix.NewIfreq(tunName)
	if err != nil {
		return 0, err
	}
	ifr.SetUint16(unix.IFF_TUN | unix.IFF_NO_PI)
	if err := unix.IoctlIfreq(tun, unix.TUNSETIFF, ifr); err != nil {
		return 0, fmt.Errorf("creating the TUN device: %w", err)
	}

	s, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return 0, err
	}
	defer unix.Close(s)
	up := func(name string) error {
		ifr, _ := unix.NewIfreq(name)
		ifr.SetUint16(unix.IFF_UP | unix.IFF_RUNNING)
		return unix.IoctlIfreq(s, unix.SIOCSIFFLAGS, ifr)
	}
	setAddr := func(req uint, ip netip.Addr) error {
		ifr, _ := unix.NewIfreq(tunName)
		if err := ifr.SetInet4Addr(ip.AsSlice()); err != nil {
			return err
		}
		return unix.IoctlIfreq(s, req, ifr)
	}
	mtu, _ := unix.NewIfreq(tunName)
	mtu.SetUint32(tunMTU)
	for _, step := range []struct {
		name string
		fn   func() error
	}{
		{"loopback", func() error { return up("lo") }},
		{"address", func() error { return setAddr(unix.SIOCSIFADDR, tunAddr.Addr()) }},
		{"netmask", func() error { return setAddr(unix.SIOCSIFNETMASK, netip.MustParseAddr("255.255.255.0")) }},
		{"mtu", func() error { return unix.IoctlIfreq(s, unix.SIOCSIFMTU, mtu) }},
		{"link", func() error { return up(tunName) }},
		{"route", func() error { return defaultRoute(s) }},
	} {
		if err := step.fn(); err != nil {
			return 0, fmt.Errorf("%s: %w", step.name, err)
		}
	}
	setupIPv6() // the system may have it disabled, which is fine
	// Let ping work without privileges, as most systems do.
	os.WriteFile("/proc/sys/net/ipv4/ping_group_range", fmt.Appendf(nil, "%d %[1]d", os.Getgid()), 0)
	return tun, nil
}

// setupIPv6 gives the TUN device an address and the default route.
func setupIPv6() error {
	ifi, err := net.InterfaceByName(tunName)
	if err != nil {
		return err
	}
	s, err := unix.Socket(unix.AF_INET6, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(s)
	// struct in6_ifreq and struct in6_rtmsg.
	addr := struct {
		ip     [16]byte
		prefix uint32
		index  int32
	}{tunAddr6.Addr().As16(), uint32(tunAddr6.Bits()), int32(ifi.Index)}
	if _, _, e := unix.Syscall(unix.SYS_IOCTL, uintptr(s), unix.SIOCSIFADDR, uintptr(unsafe.Pointer(&addr))); e != 0 {
		return e
	}
	route := struct {
		dst, src, gateway [16]byte
		kind              uint32
		dstLen, srcLen    uint16
		metric            uint32
		info              uint64
		flags             uint32
		index             int32
	}{metric: 1, flags: unix.RTF_UP, index: int32(ifi.Index)}
	if _, _, e := unix.Syscall(unix.SYS_IOCTL, uintptr(s), unix.SIOCADDRT, uintptr(unsafe.Pointer(&route))); e != 0 {
		return e
	}
	return nil
}

// defaultRoute adds 0.0.0.0/0 dev sluice0 with the SIOCADDRT ioctl.
func defaultRoute(s int) error {
	// struct rtentry, 64-bit.
	type rtentry struct {
		_       uint64
		dst     unix.RawSockaddrInet4
		gateway unix.RawSockaddrInet4
		genmask unix.RawSockaddrInet4
		flags   uint16
		_       int16
		_       uint64
		_       uint64 // tos, class, padding
		metric  int16
		dev     *byte
		mtu     uint64
		window  uint64
		irtt    uint16
	}
	dev, err := unix.BytePtrFromString(tunName)
	if err != nil {
		return err
	}
	in := unix.RawSockaddrInet4{Family: unix.AF_INET}
	rt := rtentry{dst: in, gateway: in, genmask: in, flags: unix.RTF_UP, dev: dev}
	if _, _, e := unix.Syscall(unix.SYS_IOCTL, uintptr(s), unix.SIOCADDRT, uintptr(unsafe.Pointer(&rt))); e != 0 {
		return e
	}
	return nil
}

// sendTUN passes the device to the main process and waits until it is served.
func sendTUN(tun int, hello string) error {
	if err := unix.Sendmsg(connFD, []byte(hello), unix.UnixRights(tun), nil, 0); err != nil {
		return err
	}
	b := make([]byte, 1)
	for {
		n, err := unix.Read(connFD, b)
		switch {
		case err == unix.EINTR:
			continue
		case err == unix.EAGAIN: // the descriptor shares the parent's non-blocking mode
			unix.Poll([]unix.PollFd{{Fd: connFD, Events: unix.POLLIN}}, -1)
			continue
		case err != nil:
			return err
		case n != 1:
			return errors.New("sluice refused the sandbox")
		}
		return nil
	}
}
