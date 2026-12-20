//go:build windows

package lan

import (
	"net"
	"syscall"

	"golang.org/x/sys/windows"
)

func mdnsReuseControl(_, _ string, c syscall.RawConn) error {
	var ctrlErr error
	_ = c.Control(func(fd uintptr) {
		ctrlErr = windows.SetsockoptInt(windows.Handle(fd), windows.SOL_SOCKET, windows.SO_REUSEADDR, 1)
	})
	return ctrlErr
}

func joinMDNSGroup(uc *net.UDPConn, group net.IP) error {
	raw, err := uc.SyscallConn()
	if err != nil {
		return err
	}
	v4 := group.To4()
	if v4 == nil {
		return nil
	}
	mreq := &windows.IPMreq{
		Multiaddr: [4]byte{v4[0], v4[1], v4[2], v4[3]},
	}
	var sockErr error
	_ = raw.Control(func(fd uintptr) {
		sockErr = windows.SetsockoptIPMreq(windows.Handle(fd), windows.IPPROTO_IP, windows.IP_ADD_MEMBERSHIP, mreq)
	})
	return sockErr
}
