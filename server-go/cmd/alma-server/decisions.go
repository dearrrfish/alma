package main

import (
	"log"
	"net/http"

	"github.com/yetone/alma/server-go/internal/decision"
	"github.com/yetone/alma/server-go/internal/router"
	"github.com/yetone/alma/server-go/internal/server"
)

func openDecisions(daemon bool, routes, dataDir string, port int) (http.Handler, func()) {
	if !router.New(routes).Enabled(server.DecisionGroup) {
		decision.DropParent()
		return nil, func() {}
	}
	if daemon {
		decision.DropParent()
		h, cleanup, err := decision.OpenDaemon(dataDir, port)
		if err != nil {
			log.Printf("[alma-server] daemon decisions off: %v", err)
		}
		return h, cleanup
	}
	svc, cleanup, err := decision.OpenParent(dataDir, port)
	if err != nil {
		log.Printf("[alma-server] decisions off: %v", err)
	}
	if svc == nil {
		cleanup()
		return nil, func() {}
	}
	return svc, cleanup
}
