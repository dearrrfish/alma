package decision

import (
	"testing"

	"golang.org/x/sys/unix"
)

func TestDecisionIdleInterrupted(t *testing.T) {
	for _, events := range []int16{unix.POLLIN, unix.POLLIN | unix.POLLRDHUP} {
		for _, tc := range []struct {
			n    int
			err  error
			idle bool
		}{{0, nil, true}, {1, nil, false}, {-1, unix.EBADF, false}, {-1, unix.EIO, false}} {
			calls := 0
			got := decisionIdle(42, events, func(fds []unix.PollFd, timeout int) (int, error) {
				calls++
				if calls > 3 || len(fds) != 1 || fds[0].Fd != 42 || fds[0].Events != events || timeout != 0 {
					t.Fatal("unexpected poll or changed descriptor, events or timeout")
				}
				if calls < 3 {
					return -1, unix.EINTR
				}
				return tc.n, tc.err
			})
			if calls != 3 || got != tc.idle {
				t.Fatalf("poll %+v: calls=%d idle=%t", tc, calls, got)
			}
		}
	}
}
