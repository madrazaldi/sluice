package proc

import (
	"encoding/binary"
	"os"
	"unsafe"

	"github.com/madrazaldi/sluice/internal/rules"
	"golang.org/x/sys/unix"
)

// pcb is the part we need of a record group in net.inet.tcp.pcblist_n.
type pcb struct {
	local, remote uint16
	uid           uint32
	pids          []int // last and effective owner
}

// Record kinds and field offsets from xnu's bsd/sys/socketvar.h (xsocket_n) and
// bsd/netinet/in_pcb.h (xinpcb_n). Every record starts with its length and kind
// as uint32 and is padded to 8 bytes, so unknown records can be skipped.
const (
	kindSocket = 0x001
	kindInpcb  = 0x010

	inpForeignPort = 16
	inpLocalPort   = 18
	soUID          = 64
	soLastPID      = 68
	soEffectivePID = 72
)

func parsePCBs(b []byte) (out []pcb) {
	le := binary.LittleEndian // all supported Macs
	if len(b) < 4 {
		return nil
	}
	pad := func(n uint32) int { return int((n + 7) &^ 7) }
	b = b[min(len(b), pad(le.Uint32(b))):] // struct xinpgen
	var cur pcb
	for len(b) >= 8 {
		size := pad(le.Uint32(b))
		if size < 8 || size > len(b) {
			break
		}
		switch rec := b[:size]; le.Uint32(b[4:]) {
		case kindInpcb:
			if size >= inpLocalPort+2 {
				cur = pcb{
					remote: binary.BigEndian.Uint16(rec[inpForeignPort:]),
					local:  binary.BigEndian.Uint16(rec[inpLocalPort:]),
				}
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
				cur = pcb{}
			}
		}
		b = b[size:]
	}
	return out
}

func pcbs() []pcb {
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

// paths returns the executables of the owners and of the apps responsible for
// them: WebKit, for one, does Safari's networking in a shared helper process.
func (p pcb) paths() (out []string) {
	for _, pid := range p.pids {
		for _, id := range []int{pid, responsiblePID(pid)} {
			if id <= 0 {
				continue
			}
			if s := pidPath(id); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

func lookup(client, server uint16) rules.App {
	for _, p := range pcbs() {
		if p.local == client && p.remote == server {
			return rules.App{Paths: p.paths()}
		}
	}
	return rules.App{}
}

func networked() (out []string) {
	uid := uint32(os.Getuid())
	seen := map[int]bool{}
	for _, p := range pcbs() {
		if p.uid != uid || len(p.pids) == 0 || seen[p.pids[0]] {
			continue
		}
		seen[p.pids[0]] = true
		paths := p.paths()
		if len(paths) > 0 {
			out = append(out, paths[len(paths)-1]) // prefer the responsible app
		}
	}
	return out
}
