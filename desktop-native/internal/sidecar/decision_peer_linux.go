package sidecar

import (
	"context"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// Walk from / down. Once checked, a directory cannot be replaced by an
// unprivileged installer. Only the Nix store itself gets a sticky exception.
func trustedDecisionNode(path string, mode os.FileMode, uid, gid uint32, file bool) bool {
	if uid != 0 {
		return false
	}
	if file {
		return mode.IsRegular() && mode.Perm()&0111 != 0 && mode.Perm()&0022 == 0
	}
	if !mode.IsDir() {
		return false
	}
	if mode.Perm()&0022 == 0 {
		return true
	}
	if path != "/nix/store" || mode != os.ModeDir|os.ModeSticky|0775 {
		return false
	}
	g, err := user.LookupGroupId(strconv.FormatUint(uint64(gid), 10))
	return err == nil && g.Name == "nixbld"
}

func trustedDecisionBinary(path, proc string) bool {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return false
	}
	parts := strings.Split(path, "/")
	current := "/"
	for i, p := range parts {
		current = filepath.Join(current, p)
		info, err := os.Lstat(current)
		if err != nil {
			return false
		}
		st := info.Sys().(*syscall.Stat_t)
		last := i == len(parts)-1
		if !trustedDecisionNode(current, info.Mode(), st.Uid, st.Gid, last) {
			return false
		}
		if last {
			actual, err := os.Stat(proc)
			return err == nil && os.SameFile(actual, info)
		}
	}
	return false
}

func decisionBundlePeer(pid int) bool {
	// Do not use argv, health's execPath, PATH, or a resolved symlink.
	self, err := os.Readlink("/proc/self/exe")
	if err != nil || filepath.Base(self) != "alma" || !trustedDecisionBinary(self, "/proc/self/exe") {
		return false
	}
	want := filepath.Join(filepath.Dir(self), "alma-server", "go", "alma-server")
	proc := "/proc/" + strconv.Itoa(pid) + "/exe"
	got, err := os.Readlink(proc)
	return err == nil && got == want && trustedDecisionBinary(want, proc)
}

// SO_PEERPIDFD pins the socket's actual peer, even across PID recycling.
// Opening a new pidfd by numeric PID after SO_PEERCRED would race exit.
type decisionPeer struct {
	*os.File
	pid int
}

// The control socket establishes the PID. All private HTTP sockets must match it.
func decisionPeerFD(conn *net.UnixConn, pid int) (*decisionPeer, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return nil, err
	}
	var fd *decisionPeer
	err = raw.Control(func(sock uintptr) {
		cred, e := unix.GetsockoptUcred(int(sock), unix.SOL_SOCKET, unix.SO_PEERCRED)
		if e != nil || cred.Pid <= 0 || (pid != 0 && int(cred.Pid) != pid) || cred.Uid != uint32(os.Geteuid()) {
			return
		}
		n, e := unix.GetsockoptInt(int(sock), unix.SOL_SOCKET, unix.SO_PEERPIDFD)
		if e == nil && n >= 0 {
			unix.CloseOnExec(n)
			fd = &decisionPeer{File: os.NewFile(uintptr(n), "decision-peer"), pid: int(cred.Pid)}
		}
	})
	if err != nil || fd == nil || !decisionPeerLive(fd) {
		if fd != nil {
			fd.Close()
		}
		return nil, unix.EACCES
	}
	return fd, nil
}

func decisionPeerLive(fd *decisionPeer) bool {
	raw, err := fd.SyscallConn()
	if err != nil {
		return false
	}
	live := false
	err = raw.Control(func(n uintptr) {
		live = decisionIdle(int(n), unix.POLLIN, unix.Poll)
	})
	return err == nil && live
}

// An interrupted poll gives no liveness result. Repeat the nonblocking
// check on the same pinned descriptor. Only a successful idle poll passes.
func decisionIdle(fd int, events int16, poll func([]unix.PollFd, int) (int, error)) bool {
	fds := []unix.PollFd{{Fd: int32(fd), Events: events}}
	for {
		n, err := poll(fds, 0)
		if err != unix.EINTR {
			return err == nil && n == 0
		}
	}
}

func dialDecisionPeer(ctx context.Context, address string, pid int) (*net.UnixConn, *decisionPeer, error) {
	c, err := new(net.Dialer).DialContext(ctx, "unix", address)
	if err != nil {
		return nil, nil, err
	}
	fd, err := decisionPeerFD(c.(*net.UnixConn), pid)
	if err != nil || !decisionBundlePeer(fd.pid) || !decisionPeerLive(fd) || ctx.Err() != nil {
		c.Close()
		if fd != nil {
			fd.Close()
		}
		return nil, nil, unix.EACCES
	}
	return c.(*net.UnixConn), fd, nil
}
