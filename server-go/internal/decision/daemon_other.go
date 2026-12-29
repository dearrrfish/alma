//go:build !linux

package decision

import "net/http"

func OpenDaemon(string, int) (http.Handler, func(), error) { return nil, func() {}, nil }
