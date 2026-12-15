package cli

import (
	"context"
	"net"
	"runtime"
	"syscall"
)

type desktopPeerKey struct{}

// ContextWithDesktopPeer retains the protected CLI connection behind a desktop
// request. A client-supplied PID cannot establish which app owns a session.
func ContextWithDesktopPeer(ctx context.Context, conn net.Conn) context.Context {
	if local, ok := conn.(*net.UnixConn); ok {
		return context.WithValue(ctx, desktopPeerKey{}, local)
	}
	return ctx
}

func DesktopPeer(ctx context.Context) *net.UnixConn {
	conn, _ := ctx.Value(desktopPeerKey{}).(*net.UnixConn)
	return conn
}

// DesktopPeerPID returns zero for a disconnected bridge or a headless service.
// On macOS the kernel supplies the PID for this exact Unix socket.
func DesktopPeerPID(conn *net.UnixConn) int {
	if runtime.GOOS != "darwin" || conn == nil {
		return 0
	}
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0
	}
	var pid int
	if err = raw.Control(func(fd uintptr) {
		const solLocal, localPeerPID = 0, 2 // Darwin <sys/un.h>
		pid, _ = syscall.GetsockoptInt(int(fd), solLocal, localPeerPID)
	}); err != nil || pid <= 1 {
		return 0
	}
	return pid
}
