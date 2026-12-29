package main

import (
	"debug/buildinfo"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestGs1Disabled(t *testing.T) {
	p := &packer{goos: "windows", goarch: "amd64"}
	res := filepath.Join(t.TempDir(), "resources")
	if err := p.gs1Stage(res); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(res); !os.IsNotExist(err) {
		t.Fatalf("disabled stage touched resources: %v", err)
	}
	if files := p.fa6SignPlan(); len(files) != 1 || filepath.Base(files[0]) != "alma-server.exe" {
		t.Fatalf("expected only Node: %v", files)
	}
}

// Exercise the real build and signing hooks without a server checkout or keys.
func TestGs1Stage(t *testing.T) {
	if testing.Short() {
		t.Skip("cross-compiles fixture commands")
	}
	t.Setenv("GOWORK", "off")
	repo := t.TempDir()
	src := filepath.Join(repo, "server-go")
	x4Write(t, filepath.Join(src, "go.mod"), "module example.org/server\n\ngo 1.27\n")
	for _, name := range []string{"alma-server", "alma-ask-human"} {
		x4Write(t, filepath.Join(src, "cmd", name, "main.go"), `package main
var buildVersion string
func main() { print(buildVersion) }
`)
	}
	for _, target := range []string{"linux-amd64", "darwin-arm64", "darwin-amd64", "windows-amd64"} {
		t.Run(target, func(t *testing.T) {
			goos, arch, _ := strings.Cut(target, "-")
			wt := filepath.Join(t.TempDir(), "Alma build")
			p := &packer{repo: repo, wt: wt, proj: filepath.Join(wt, "build", ".pack", target), goos: goos, goarch: arch, version: "1.2.3", gs1: gs1Opts{goServer: true}}
			res := filepath.Join(p.proj, "resources", target)
			log := filepath.Join(wt, "sign.log")
			t.Setenv("ALMA_WIN_SIGN_COMMAND", "echo %1 >> "+x4Quote(log))
			if err := p.gs1Stage(res); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"alma-server", "alma-ask-human"} {
				file := filepath.Join(res, "alma-server", "go", name)
				if goos == "windows" {
					file += ".exe"
					b, err := os.ReadFile(log)
					if err != nil || !strings.Contains(string(b), file) || !slices.Contains(p.fa6SignPlan(), file) {
						t.Fatalf("missing Windows signing target %s: %q %v", file, b, err)
					}
				} else if runtime.GOOS != "windows" {
					if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o755 {
						t.Fatalf("expected executable %s: %v %v", file, info, err)
					}
				}
				bi, err := buildinfo.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				settings := map[string]string{}
				for _, s := range bi.Settings {
					settings[s.Key] = s.Value
				}
				if bi.Path != "example.org/server/cmd/"+name || bi.GoVersion != runtime.Version() || settings["GOOS"] != goos || settings["GOARCH"] != arch || settings["CGO_ENABLED"] != "0" || settings["-trimpath"] != "true" {
					t.Fatalf("wrong build for %s: %v", file, bi)
				}
				if goos == "darwin" {
					if mins, ok := m12MinOS(file); !ok || len(mins) != 1 || m12FormatVersion(mins[0]) != macMinimumSystemVersion {
						t.Fatalf("%s minimum OS: %v", file, mins)
					}
				}
				if goos == runtime.GOOS && arch == runtime.GOARCH {
					cmd := exec.Command(file)
					cmd.Env = []string{"PATH="}
					if out, err := cmd.CombinedOutput(); err != nil || string(out) != p.version {
						t.Fatalf("absolute launch %s: %q %v", file, out, err)
					}
				}
			}
			if goos == "darwin" {
				mac := map[string]any{"infoPlist": map[string]any{}, "entitlements": "app.plist"}
				if err := p.x4Config(map[string]any{"macos": mac}); err != nil {
					t.Fatal(err)
				}
				helpers := mac["helperEntitlements"].(map[string]string)
				if len(helpers) != 1 || helpers["alma-server/go/alma-server"] != "app.plist" {
					t.Fatalf("unexpected inherited entitlements: %v", helpers)
				}
			}
		})
	}
}

func TestGs1Ldflags(t *testing.T) {
	if got := gs1Ldflags("windows", "0.4.2758"); got != "-s -w -X main.buildVersion=0.4.2758" {
		t.Fatalf("windows ldflags = %q", got)
	}
	if got := gs1Ldflags("linux", "0.4.2758"); got != "-s -w -X main.buildVersion=0.4.2758" {
		t.Fatalf("linux ldflags = %q", got)
	}
	if got := gs1Ldflags("darwin", "0.4.2758"); got != "-s -w -X main.buildVersion=0.4.2758 -macos="+macMinimumSystemVersion {
		t.Fatalf("darwin ldflags = %q", got)
	}
	if got := gs1Ldflags("windows", ""); got != "-s -w" {
		t.Fatalf("empty version ldflags = %q", got)
	}
	if got := gs1Ldflags("windows", "0.4.2758 bad"); got != "-s -w" {
		t.Fatalf("whitespace version should not inject ldflags, got %q", got)
	}
}
