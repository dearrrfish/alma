package decision

import (
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/yetone/alma/server-go/internal/idempotent"
	"golang.org/x/sys/unix"
)

type daemon struct {
	dataDir string
	port    int
	verify  func(*net.UnixConn) (desktopPeer, error)
	mu      sync.Mutex
	active  *lease
	closed  bool
	conns   map[*net.UnixConn]*lease
	wg      sync.WaitGroup
}

type lease struct {
	*Service
	peer    desktopPeer
	control *net.UnixConn
}

// OpenDaemon exposes only the adapter handler to the public listener.
func OpenDaemon(dataDir string, port int) (http.Handler, func(), error) {
	server, err := os.Readlink("/proc/self/exe")
	if err != nil {
		return nil, func() {}, err
	}
	desktop, err := desktopPath(server)
	if err != nil {
		return nil, func() {}, err
	}
	if !peerPIDFDSupported() {
		return nil, func() {}, errPeer
	}
	return openDaemon(dataDir, port, func(c *net.UnixConn) (desktopPeer, error) {
		if !trustedExecutable(server, "/proc/self/exe") {
			return desktopPeer{}, errPeer
		}
		return verifyDesktop(c, desktop)
	})
}

func openDaemon(dataDir string, port int, verify func(*net.UnixConn) (desktopPeer, error)) (http.Handler, func(), error) {
	if port < 1 || port > 65535 {
		return nil, func() {}, errPeer
	}
	name := fmt.Sprintf("@alma.decisions.v1.%d.%d", os.Geteuid(), port)
	control, err := net.ListenUnix("unix", &net.UnixAddr{Name: name, Net: "unix"})
	if err != nil {
		return nil, func() {}, err
	}
	private, err := net.ListenUnix("unix", &net.UnixAddr{Name: name + ".http", Net: "unix"})
	if err != nil {
		control.Close()
		return nil, func() {}, err
	}
	d := &daemon{dataDir: dataDir, port: port, verify: verify, conns: make(map[*net.UnixConn]*lease)}
	d.wg.Go(func() { d.accept(control, false) })
	d.wg.Go(func() { d.accept(private, true) })
	return d, sync.OnceFunc(func() {
		control.Close()
		private.Close()
		d.mu.Lock()
		d.closed = true
		for c := range d.conns {
			c.Close()
		}
		d.mu.Unlock()
		d.wg.Wait()
	}), nil
}

func (d *daemon) accept(l *net.UnixListener, desktop bool) {
	for {
		c, err := l.AcceptUnix()
		if err != nil {
			return
		}
		d.mu.Lock()
		current := d.active
		if d.closed || desktop != (current != nil) {
			d.mu.Unlock()
			c.Close()
			continue
		}
		d.conns[c] = current
		d.mu.Unlock()
		d.wg.Go(func() {
			defer func() {
				c.Close()
				d.mu.Lock()
				delete(d.conns, c)
				d.mu.Unlock()
			}()
			peer, err := d.verify(c)
			if err != nil {
				return
			}
			defer unix.Close(peer.fd)
			if current == nil {
				d.claim(c, peer)
			} else if current.peer.pid == peer.pid {
				d.serveDesktop(c, peer, current)
			}
		})
	}
}

// Any readable byte (including EOF), socket error or process exit ends the lease.
func (l *lease) live() bool {
	raw, err := l.control.SyscallConn()
	if err != nil {
		return false
	}
	idle := false
	err = raw.Control(func(fd uintptr) {
		idle = decisionIdle(int(fd), unix.POLLIN|unix.POLLRDHUP, unix.Poll)
	})
	return err == nil && idle && l.peer.alive()
}

func (d *daemon) claim(c *net.UnixConn, peer desktopPeer) {
	var line [66]byte
	if c.SetDeadline(time.Now().Add(2*time.Second)) != nil {
		return
	}
	n, err := io.ReadAtLeast(c, line[:], 65)
	if err != nil || n != 65 || line[64] != '\n' || strings.ToLower(string(line[:64])) != string(line[:64]) {
		return
	}
	var digest [32]byte
	if _, err := hex.Decode(digest[:], line[:64]); err != nil || digest == [32]byte{} {
		return
	}

	d.mu.Lock()
	if d.closed || d.active != nil {
		d.mu.Unlock()
		return
	}
	l := &lease{peer: peer, control: c}
	if !l.live() {
		d.mu.Unlock()
		return
	}
	svc, remove, err := publishService(d.dataDir, d.port, digest, true)
	if err != nil {
		d.mu.Unlock()
		return
	}
	l.Service = svc
	d.active = l
	// A slow competing handshake must not become the next owner when this
	// lease ends, even if it finishes verification after revocation.
	for conn, owner := range d.conns {
		if owner == nil && conn != c {
			conn.Close()
		}
	}
	defer func() {
		d.mu.Lock()
		d.active = nil
		l.Close()
		for conn, owner := range d.conns {
			if owner == l {
				conn.Close()
			}
		}
		remove()
		d.mu.Unlock()
	}()
	_, err = io.WriteString(c, l.InstanceID()+"\n")
	d.mu.Unlock()
	if err != nil {
		return
	}
	// A passed or inherited socket can outlive the desktop process.
	for l.peer.alive() {
		if c.SetReadDeadline(time.Now().Add(100*time.Millisecond)) != nil {
			return
		}
		var b [1]byte
		if _, err := c.Read(b[:]); !os.IsTimeout(err) {
			return
		}
	}
}

func adapterPath(path string) bool {
	return path == "/api/decisions/ask" || path == "/api/decisions/capabilities"
}

func (d *daemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if len(r.Header.Values(idempotent.Header)) != 0 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if !adapterPath(r.URL.Path) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	d.mu.Lock()
	l := d.active
	live := l != nil && l.live()
	d.mu.Unlock()
	if !live {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	l.ServeHTTP(w, r)
}

// A private HTTP connection stays bound to the lease observed at accept,
// including keep-alive requests and hijacked WebSockets.
func (d *daemon) serveDesktop(c *net.UnixConn, peer desktopPeer, l *lease) {
	addr := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: d.port}
	conn := &desktopConn{UnixConn: c, addr: addr, done: make(chan struct{})}
	defer conn.Close()
	srv := http.Server{ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.Header.Values(idempotent.Header)) != 0 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		d.mu.Lock()
		valid := d.active == l && l.live() && peer.alive()
		d.mu.Unlock()
		if !valid || !IsPath(r.URL.Path) || adapterPath(r.URL.Path) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		l.ServeHTTP(w, r)
	})}
	_ = srv.Serve(&oneDesktop{conn: conn})
}

type desktopConn struct {
	*net.UnixConn
	addr net.Addr
	done chan struct{}
	once sync.Once
}

func (c *desktopConn) LocalAddr() net.Addr  { return c.addr }
func (c *desktopConn) RemoteAddr() net.Addr { return c.addr }
func (c *desktopConn) Close() error {
	c.once.Do(func() { close(c.done) })
	return c.UnixConn.Close()
}

type oneDesktop struct {
	conn     *desktopConn
	accepted bool
}

func (l *oneDesktop) Addr() net.Addr { return l.conn.addr }
func (l *oneDesktop) Close() error   { return l.conn.Close() }
func (l *oneDesktop) Accept() (net.Conn, error) {
	if !l.accepted {
		l.accepted = true
		return l.conn, nil
	}
	<-l.conn.done
	return nil, net.ErrClosed
}
