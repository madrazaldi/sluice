package proc

import (
	"encoding/binary"
	"net/netip"
	"os"
	"unsafe"

	"github.com/madrazaldi/sluice/internal/rules"
	"golang.org/x/sys/unix"
)

// Record kinds and field offsets from xnu's bsd/sys/socketvar.h (xsocket_n) and
// bsd/netinet/in_pcb.h (xinpcb_n). Every record starts with its length and kind
// as uint32 and is padded to 8 bytes, so unknown records can be skipped.
const (
	kindSocket = 0x001
	kindInpcb  = 0x010

	inpForeignPort = 16
	inpLocalPort   = 18
	inpVersion     = 44 // 1: IPv4
	inpForeignAddr = 48 // 16 bytes; IPv4 addresses are in the last 4
	inpLocalAddr   = 64
	soUID          = 64
	soLastPID      = 68
	soEffectivePID = 72
)

// parsePCBs reads net.inet.tcp.pcblist_n.
func parsePCBs(b []byte) (out []socket) {
	le := binary.LittleEndian // all supported Macs
	if len(b) < 4 {
		return nil
	}
	pad := func(n uint32) int { return int((n + 7) &^ 7) }
	b = b[min(len(b), pad(le.Uint32(b))):] // struct xinpgen
	var cur socket
	for len(b) >= 8 {
		size := pad(le.Uint32(b))
		if size < 8 || size > len(b) {
			break
		}
		switch rec := b[:size]; le.Uint32(b[4:]) {
		case kindInpcb:
			if size >= inpLocalAddr+16 {
				addr := func(ip, port int) netip.AddrPort {
					a := netip.AddrFrom16([16]byte(rec[ip:]))
					if rec[inpVersion]&1 != 0 {
						a = netip.AddrFrom4([4]byte(rec[ip+12:]))
					}
					return netip.AddrPortFrom(a.Unmap(), binary.BigEndian.Uint16(rec[port:]))
				}
				cur = socket{remote: addr(inpForeignAddr, inpForeignPort), local: addr(inpLocalAddr, inpLocalPort)}
			}
		case kindSocket: // follows its xinpcb_n
			if size >= soEffectivePID+4 {
				cur.uid = le.Uint32(rec[soUID:])
				for _, off := range []int{soLastPID, soEffectivePID} {
					pid := int(le.Uint32(rec[off:]))
					if pid > 0 && (len(cur.pids) == 0 || cur.pids[0] != pid) {
						cur.pids = append(cur.pids, pid)
					}
				}
				out = append(out, cur)
				cur = socket{}
			}
		}
		b = b[size:]
	}
	return out
}

func pcbs() []socket {
	b, err := unix.SysctlRaw("net.inet.tcp.pcblist_n")
	if err != nil {
		return nil
	}
	return parsePCBs(b)
}

// pidPath is proc_pidpath(3).
func pidPath(pid int) string {
	const callPIDInfo, pidPathInfo = 2, 11
	buf := make([]byte, 4096)
	_, _, errno := unix.Syscall6(unix.SYS_PROC_INFO, callPIDInfo, uintptr(pid), pidPathInfo, 0,
		uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if errno != 0 {
		return ""
	}
	return unix.ByteSliceToString(buf)
}

// app returns the executables of the owners and of the apps responsible for
// them: WebKit, for one, does Safari's networking in a shared helper process.
func (s socket) app() (a rules.App) {
	for _, pid := range s.pids {
		for _, id := range []int{pid, responsiblePID(pid)} {
			if id <= 0 {
				continue
			}
			if p := pidPath(id); p != "" {
				a.Paths = append(a.Paths, p)
				a.Name = p // prefer the responsible app
			}
		}
	}
	return a
}

func lookup(client, server netip.AddrPort) rules.App {
	for _, s := range pcbs() {
		if s.local == client && s.remote == server {
			return s.app()
		}
	}
	return rules.App{}
}

func networked(match func(socket) bool) (out []rules.App) {
	uid := uint32(os.Getuid())
	seen := map[int]bool{}
	for _, s := range pcbs() {
		if s.uid != uid || len(s.pids) == 0 || seen[s.pids[0]] || !match(s) {
			continue
		}
		seen[s.pids[0]] = true
		if a := s.app(); len(a.Paths) > 0 {
			out = append(out, a)
		}
	}
	return out
}
