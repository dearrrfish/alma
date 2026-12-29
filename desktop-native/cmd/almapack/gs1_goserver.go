package main

import (
	"flag"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// The Go server (server-go's cmd/alma-server) is packaged as
// alma-server/go/alma-server[.exe]. The app starts it in front of the
// bundled Node, which it runs as its child (internal/sidecar
// resolveBundle; ALMA_GO_SERVER=0 at run time starts Node alone). It is
// pure Go (SQLite through a WebAssembly build), so it cross-compiles with
// CGO_ENABLED=0 for every target (macOS: linked for macMinimumSystemVersion,
// m12). macOS signs it with the other code among
// the resources (mygo signNestedCode); Windows signs it as the bundled Node.

// gs1Opts are the gs1 flags.
type gs1Opts struct {
	goServer bool
}

// gs1Flags registers the gs1 flags (before flag.Parse).
func (p *packer) gs1Flags() {
	flag.BoolVar(&p.gs1.goServer, "go-server", os.Getenv("ALMA_PACK_GO_SERVER") != "0", "package alma-server and its alma-ask-human stdio adapter (default on; ALMA_PACK_GO_SERVER=0 turns both off)")
}

const gs1Adapter = "alma-ask-human"

func (p *packer) gs1Commands() []string {
	if !p.gs1.goServer {
		return nil
	}
	return []string{"alma-server", gs1Adapter}
}

func gs1Rel(goos, name string) string {
	if goos == "windows" {
		name += ".exe"
	}
	return "alma-server/go/" + name
}

// gs1Ldflags returns the linker flags for server-go's alma-server binary:
// stripped symbols, the stamped release version in main.buildVersion (so
// /api/health and desktop sidecar can detect a stale binary left behind by a
// partial update), and macMinimumSystemVersion on macOS.
func gs1Ldflags(goos, version string) string {
	ldflags := "-s -w"
	if v := strings.TrimSpace(version); v != "" && !strings.ContainsAny(v, " \t\r\n'\"") {
		ldflags += " -X main.buildVersion=" + v
	}
	if goos == "darwin" {
		// The app starts it, so it runs where the app does (m12): Go's
		// linker otherwise writes its own floor (13.0), newer than
		// LSMinimumSystemVersion, as mygo does for the app's executable.
		ldflags += " -macos=" + macMinimumSystemVersion
	}
	return ldflags
}

// gs1Stage builds the server and its sibling adapter from the same module.
func (p *packer) gs1Stage(res string) error {
	src := filepath.Join(p.repo, "server-go")
	// The -macos link flag requires almapack's Go 1.27 toolchain.
	env := []string{"GOOS=" + p.goos, "GOARCH=" + p.goarch, "CGO_ENABLED=0", "GOTOOLCHAIN=" + runtime.Version()}
	ldflags := gs1Ldflags(p.goos, p.version)
	for _, name := range p.gs1Commands() {
		out := filepath.Join(res, filepath.FromSlash(gs1Rel(p.goos, name)))
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			return err
		}
		logf("Building %s for %s/%s", name, p.goos, p.goarch)
		if err := command(src, env, "go", "build", "-trimpath", "-ldflags="+ldflags, "-o", out, "./cmd/"+name); err != nil {
			return err
		}
		if p.goos == "windows" {
			if err := p.fa6SignServer(out); err != nil {
				return err
			}
		} else if err := os.Chmod(out, 0o755); err != nil {
			return err
		}
	}
	return nil
}
