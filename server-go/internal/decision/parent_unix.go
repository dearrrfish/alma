//go:build linux || darwin

package decision

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"
)

// Discovery intentionally has no field for the desktop capability.
type Discovery struct {
	InstanceID string `json:"instance_id"`
	Port       int    `json:"port"`
	AskToken   string `json:"ask_token"`
	PID        int    `json:"pid"`
	Daemon     bool   `json:"daemon,omitempty"`
}

var errParent = errors.New("decision desktop handshake unavailable")
var errDiscovery = errors.New("invalid decision discovery file or directory")

func discoveryPath(dataDir string) (string, error) {
	if file, ok := os.LookupEnv("ALMA_DECISION_DISCOVERY_FILE"); ok {
		if !filepath.IsAbs(file) || filepath.Clean(file) != file || file == "/" {
			return "", errDiscovery
		}
		return file, nil
	}
	if !filepath.IsAbs(dataDir) {
		return "", errDiscovery
	}
	return filepath.Join(dataDir, "decisions", "instance.json"), nil
}

func private(info os.FileInfo, dir bool) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Geteuid()) {
		return false
	}
	if dir {
		return info.IsDir() && info.Mode().Perm() == 0700
	}
	return info.Mode().IsRegular() && info.Mode().Perm() == 0600 && stat.Nlink == 1
}

func ReadDiscovery(dataDir string) (Discovery, error) {
	name, err := discoveryPath(dataDir)
	if err != nil {
		return Discovery{}, err
	}
	parent, err := os.Lstat(filepath.Dir(name))
	if err != nil || !private(parent, true) {
		return Discovery{}, errDiscovery
	}
	f, err := os.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return Discovery{}, errDiscovery
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !private(info, false) || info.Size() > 4096 {
		return Discovery{}, errDiscovery
	}
	var d Discovery
	dec := json.NewDecoder(io.LimitReader(f, 4097))
	dec.DisallowUnknownFields()
	if dec.Decode(&d) != nil || dec.Decode(new(any)) != io.EOF || d.Port < 1 || d.Port > 65535 || d.PID <= 0 || len(d.AskToken) != 26 || len(d.InstanceID) != 28 || d.InstanceID[:4] != "ins_" {
		return Discovery{}, errDiscovery
	}
	if _, err := hex.DecodeString(d.InstanceID[4:]); err != nil {
		return Discovery{}, errDiscovery
	}
	for _, c := range d.AskToken {
		if !(c >= 'A' && c <= 'Z' || c >= '2' && c <= '7') {
			return Discovery{}, errDiscovery
		}
	}
	return d, nil
}

// Serialize publishers for this directory for the lifetime of the service.
// A second instance must never silently redirect an existing adapter.
func publishDiscovery(dataDir string, d Discovery) (func(), error) {
	name, err := discoveryPath(dataDir)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(name)
	if _, override := os.LookupEnv("ALMA_DECISION_DISCOVERY_FILE"); !override {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, errDiscovery
		}
	}
	lock, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, errDiscovery
	}
	success := false
	defer func() {
		if !success {
			lock.Close()
		}
	}()
	info, err := lock.Stat()
	if err != nil || !private(info, true) || syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return nil, errDiscovery
	}
	if _, err := os.Lstat(name); err == nil {
		if _, err := ReadDiscovery(dataDir); err != nil {
			return nil, errDiscovery
		}
	} else if !os.IsNotExist(err) {
		return nil, errDiscovery
	}
	tmp, err := os.CreateTemp(dir, ".decision-*")
	if err != nil {
		return nil, errDiscovery
	}
	defer os.Remove(tmp.Name())
	err = json.NewEncoder(tmp).Encode(d)
	original, statErr := tmp.Stat()
	closeErr := tmp.Close()
	if err != nil || statErr != nil || closeErr != nil || !private(original, false) || os.Rename(tmp.Name(), name) != nil {
		return nil, errDiscovery
	}
	success = true
	return func() {
		defer lock.Close()
		if info, err := os.Lstat(name); err == nil && os.SameFile(original, info) {
			_ = os.Remove(name)
		}
	}, nil
}

func publishService(dataDir string, port int, verifier [32]byte, daemon bool) (*Service, func(), error) {
	s := NewService()
	s.desktopToken = ""
	s.desktopHash = verifier
	remove, err := publishDiscovery(dataDir, Discovery{
		InstanceID: s.InstanceID(), Port: port, AskToken: s.AskToken(), PID: os.Getpid(), Daemon: daemon,
	})
	if err != nil {
		s.Close()
		return nil, nil, err
	}
	return s, remove, nil
}

func takePipe() (int, error) {
	raw, ok := os.LookupEnv("ALMA_DECISION_FD")
	if !ok {
		return -1, nil
	}
	_ = os.Unsetenv("ALMA_DECISION_FD")
	fd, err := strconv.Atoi(raw)
	if err != nil || fd < 3 || fd > 1<<20 {
		return -1, errParent
	}
	var st syscall.Stat_t
	if syscall.Fstat(fd, &st) != nil || st.Mode&syscall.S_IFMT != syscall.S_IFIFO {
		return -1, errParent
	}
	syscall.CloseOnExec(fd)
	return fd, nil
}

// DropParent releases the descriptor when the route group is disabled.
func DropParent() {
	if fd, err := takePipe(); err == nil && fd >= 0 {
		_ = syscall.Close(fd)
	}
}

// OpenParent consumes an inherited pipe. Only a verifier crosses it.
// EOF revokes the lease, including outstanding waits and sockets.
func OpenParent(dataDir string, port int) (*Service, func(), error) {
	noop := func() {}
	fd, err := takePipe()
	if err != nil || fd < 0 {
		return nil, noop, err
	}
	if syscall.SetNonblock(fd, true) != nil {
		syscall.Close(fd)
		return nil, noop, errParent
	}
	pipe := os.NewFile(uintptr(fd), "decision-parent")
	return openPipe(pipe, dataDir, port)
}

func openPipe(pipe *os.File, dataDir string, port int) (*Service, func(), error) {
	noop := func() {}
	success := false
	defer func() {
		if !success {
			pipe.Close()
		}
	}()
	if port < 1 || port > 65535 || pipe.SetReadDeadline(time.Now().Add(2*time.Second)) != nil {
		return nil, noop, errParent
	}
	var line [65]byte
	if _, err := io.ReadFull(pipe, line[:]); err != nil || line[64] != '\n' || pipe.SetReadDeadline(time.Time{}) != nil {
		return nil, noop, errParent
	}
	var verifier [32]byte
	if _, err := hex.Decode(verifier[:], line[:64]); err != nil || bytes.Equal(verifier[:], make([]byte, 32)) {
		return nil, noop, errParent
	}
	s, remove, err := publishService(dataDir, port, verifier, false)
	if err != nil {
		return nil, noop, err
	}
	cleanup := sync.OnceFunc(func() { s.Close(); pipe.Close(); remove() })
	success = true
	go func() { var b [1]byte; _, _ = pipe.Read(b[:]); cleanup() }()
	return s, cleanup, nil
}
