package decision

import (
	"net"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestDaemonUntrustedInstall(t *testing.T) {
	base := t.TempDir()
	server := filepath.Join(base, "alma-server", "go", "alma-server")
	if err := os.MkdirAll(filepath.Dir(server), 0755); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{server, filepath.Join(base, "alma")} {
		if err := os.WriteFile(file, []byte("test"), 0555); err != nil {
			t.Fatal(err)
		}
		if trustedExecutable(file, file) {
			t.Fatal("accepted executable under writable or unowned ancestor")
		}
	}
	if _, err := desktopPath(server); err == nil {
		t.Fatal("accepted untrusted installation")
	}
	if h, stop, err := OpenDaemon(base, 21991); err == nil || h != nil {
		stop()
		t.Fatal("unpackaged test binary started daemon")
	}
	if (desktopPeer{pid: os.Getpid(), fd: -1}).alive() {
		t.Fatal("invalid pidfd accepted")
	}
	if info, err := os.Lstat("/nix/store"); err == nil && info.Mode().Perm()&0022 != 0 {
		if trustedPermissions("/nix/store/subdir", info) || trustedPermissions("/nix", info) {
			t.Fatal("store exception escaped its directory")
		}
	}
}

func TestDaemonKernelPeer(t *testing.T) {
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(t.TempDir(), "peer.sock"), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	client, err := net.Dial("unix", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	c, err := ln.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if p, err := verifyDesktop(c, "/wrong/bundle/alma"); err == nil {
		unix.Close(p.fd)
		t.Fatal("unexpected path accepted")
	}
	raw, err := c.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var pid int
	var fd = -1
	var optionErr error
	err = raw.Control(func(sock uintptr) {
		cred, e := unix.GetsockoptUcred(int(sock), unix.SOL_SOCKET, unix.SO_PEERCRED)
		if e != nil || cred.Uid != uint32(os.Geteuid()) {
			return
		}
		pid = int(cred.Pid)
		fd, optionErr = unix.GetsockoptInt(int(sock), unix.SOL_SOCKET, unix.SO_PEERPIDFD)
	})
	if err != nil || pid != os.Getpid() {
		t.Fatalf("peer credentials: %d %v", pid, err)
	}
	if optionErr != nil {
		if peerPIDFDSupported() {
			t.Fatal("inconsistent pidfd probe")
		}
		t.Logf("kernel refused peer pidfd, verified disabled: %v", optionErr)
		return
	}
	defer unix.Close(fd)
	if !peerPIDFDSupported() || !(desktopPeer{pid: pid, fd: fd}).alive() {
		t.Fatal("kernel peer pidfd not live")
	}
}
