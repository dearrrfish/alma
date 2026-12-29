package decision

import (
	"errors"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

var errPeer = errors.New("unverified decision desktop or installation")

// Walk from / downwards. Each directory must be trusted before looking
// up its child. Both leaf names must denote the running executable inodes.
func trustedExecutable(path, proc string) bool {
	file := trustedFile(path)
	if file == nil {
		return false
	}
	actual, err := os.Stat(proc)
	return err == nil && os.SameFile(file, actual)
}

func trustedFile(path string) os.FileInfo {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil
	}
	name := "/"
	for _, part := range strings.Split(path, "/") {
		name = filepath.Join(name, part)
		info, err := os.Lstat(name)
		if err != nil || info.Sys().(*syscall.Stat_t).Uid != 0 || !trustedPermissions(name, info) {
			return nil
		}
		if name == path && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0 {
			return info
		}
		if !info.IsDir() {
			return nil
		}
	}
	return nil
}

func trustedPermissions(name string, info os.FileInfo) bool {
	if info.Mode().Perm()&0022 == 0 {
		return true
	}
	if name != "/nix/store" || info.Mode() != os.ModeDir|os.ModeSticky|0775 {
		return false
	}
	group, err := user.LookupGroupId(strconv.Itoa(int(info.Sys().(*syscall.Stat_t).Gid)))
	return err == nil && group.Name == "nixbld"
}

func desktopPath(server string) (string, error) {
	const suffix = "/go/alma-server"
	base, ok := strings.CutSuffix(server, suffix)
	if !ok || !strings.HasSuffix(base, "/alma-server") || !trustedExecutable(server, "/proc/self/exe") {
		return "", errPeer
	}
	desktop := filepath.Join(filepath.Dir(base), "alma")
	if trustedFile(desktop) == nil {
		return "", errPeer
	}
	return desktop, nil
}

type desktopPeer struct {
	pid int
	fd  int
}

func (p desktopPeer) alive() bool {
	if p.pid <= 0 || p.fd < 0 {
		return false
	}
	return decisionIdle(p.fd, unix.POLLIN, unix.Poll)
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

// Probe the socket option itself, since pidfd_open support alone is insufficient.
func peerPIDFDSupported() bool {
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return false
	}
	defer unix.Close(pair[0])
	defer unix.Close(pair[1])
	fd, err := unix.GetsockoptInt(pair[0], unix.SOL_SOCKET, unix.SO_PEERPIDFD)
	if err != nil || fd < 0 {
		return false
	}
	defer unix.Close(fd)
	return (desktopPeer{pid: os.Getpid(), fd: fd}).alive()
}

// SO_PEERPIDFD binds the socket's original peer, even across PID reuse.
// Check liveness after /proc lookup as well, before trusting the numeric PID.
func verifyDesktop(c *net.UnixConn, expected string) (desktopPeer, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return desktopPeer{}, err
	}
	p := desktopPeer{fd: -1}
	err = raw.Control(func(fd uintptr) {
		cred, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		if err != nil || cred.Pid <= 0 || cred.Uid != uint32(os.Geteuid()) {
			return
		}
		pidfd, err := unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_PEERPIDFD)
		if err == nil {
			p = desktopPeer{int(cred.Pid), pidfd}
		}
	})
	if p.fd < 0 {
		return desktopPeer{}, errPeer
	}
	exe := "/proc/" + strconv.Itoa(p.pid) + "/exe"
	path, readErr := os.Readlink(exe)
	if err != nil || readErr != nil || path != expected || !trustedExecutable(expected, exe) || !p.alive() {
		unix.Close(p.fd)
		return desktopPeer{}, errPeer
	}
	return p, nil
}
