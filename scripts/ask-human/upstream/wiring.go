// wiring.go checks the wiring points this fork adds on top of upstream, using
// nothing but the Go standard library AST. It is a cheap guard for the places
// where a rebase or an upstream refactor can delete one call, or move it to
// the wrong side of another, without any test noticing:
//
//   - ServeHTTP: the Origin Guard, the ask_human decision paths and the
//     idempotent replay layer, in that order;
//   - the decision service's own refusal of an idempotency key;
//   - the team host's HTTP/WebSocket dispatch and its decision refusal;
//   - the relay responder's HTTP request, cancel and WebSocket frames;
//   - the MCP bridge's cancellation and session (thread) binding;
//   - the desktop sidecar's start and stop order;
//   - the Quick Chat entry points.
//
// Usage (from the repository root):
//
//	go run scripts/ask-human/upstream/wiring.go -root .
//	go run scripts/ask-human/upstream/wiring.go -root . -rule serve-http-order
//
// Exit codes: 0 every rule holds, 1 a rule is broken, 2 usage or read error.
// -rule narrows the run to one rule, so a rule can be exercised on a fixture
// that holds only the files that rule reads.
//
// Limits, on purpose: the check reads call names and their order inside one
// function body. It does not type-check, does not follow data flow across
// functions and does not know what the arguments mean. A rule written
// `*.Name` matches the method name on any receiver, so renaming a receiver
// does not break it, while a call that keeps its name but stops meaning the
// same thing is not detected. Calls inside nested closures count as calls of
// the enclosing function, in source order. Positions are AST offsets, never
// line numbers, so edits above a rule's function do not affect the result.
package main

import (
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// step is one call a rule requires, in source order.
type step struct {
	// call is the callee as written: "pkg.Func" for a package function,
	// "*.<Method>" for a method on any receiver, "Func" for a plain call.
	call string
	// whenSym, when set, makes the step required only once the package in
	// whenDir declares that symbol. It keeps a rule honest about a baseline
	// that does not have the call yet.
	whenSym string
	whenDir string
}

// rule is one function whose calls must appear in this order.
type rule struct {
	name  string
	file  string // repository-relative path
	fn    string // "Func" or "Type.Method"
	steps []step
}

const originguardDir = "server-go/internal/originguard"

var rules = []rule{
	{
		name: "serve-http-order",
		file: "server-go/internal/server/server.go",
		fn:   "Server.ServeHTTP",
		steps: []step{
			{call: "originguard.Refuse"},
			// The baseline has no Seal: the step stays dormant until the
			// package declares it, and is required from then on.
			{call: "originguard.Seal", whenSym: "Seal", whenDir: originguardDir},
			{call: "*.serveDecisions"},
			{call: "idempotent.Applies"},
			{call: "internalPrefix.MatchString"},
			{call: "idempotent.Default.Serve"},
			{call: "*.serve"},
		},
	},
	{
		name: "decision-key-refusal",
		file: "server-go/internal/server/decisions.go",
		fn:   "Server.serveDecisions",
		steps: []step{
			{call: "decision.IsPath"},
			{call: "*.Values"}, // the idempotency header is refused, never replayed
			{call: "httpx.Error"},
			{call: "*.ServeHTTP"},
		},
	},
	{
		name: "team-http-ws",
		file: "server-go/internal/teamhost/listener.go",
		fn:   "listener.ServeHTTP",
		steps: []step{
			{call: "decisionPath"},
			{call: "sendError"},
			{call: "isUpgrade"},
			{call: "*.upgrade"},
			{call: "*.serveNative"},
			{call: "*.awaitBackend"},
			{call: "*.ServeHTTP"},
		},
	},
	{
		name: "relay-http-ws",
		file: "server-go/internal/mobilerelay/responder.go",
		fn:   "Responder.onInnerFrame",
		steps: []step{
			{call: "*.openHTTPRequestLocked"},
			{call: "*.cancel"},
			{call: "*.openSocket"},
		},
	},
	{
		name: "relay-socket",
		file: "server-go/internal/mobilerelay/responder.go",
		fn:   "Responder.openSocket",
		steps: []step{
			{call: "wsURLError"},
			{call: "decision.IsPath"},
			{call: "*.send"},
			{call: "newLocalSocket"},
			{call: "*.HandoffWS"},
			{call: "websocket.Dial"},
		},
	},
	{
		name: "relay-destroy",
		file: "server-go/internal/mobilerelay/responder.go",
		fn:   "Responder.Destroy",
		steps: []step{
			{call: "*.Stop"},
			{call: "*.cancel"},
			{call: "*.close"},
			{call: "*.destroyedClose"},
			{call: "*.fail"},
		},
	},
	{
		name: "mcp-bridge-cancel",
		file: "server-go/internal/mcpclient/bridge.go",
		fn:   "Manager.ServeBridge",
		steps: []step{
			{call: "context.WithoutCancel"},
			{call: "*.isDecisionCall"},
			// WithSession is an argument of CallTool, so it starts later.
			{call: "*.CallTool"},
			{call: "WithSession"},
		},
	},
	{
		name: "mcp-rpc-cancel",
		file: "server-go/internal/mcpclient/rpc.go",
		fn:   "rpc.request",
		steps: []step{
			{call: "*.Done"},
			{call: "cancelPending"},
			{call: "*.cancelled"},
		},
	},
	{
		name: "sidecar-start",
		file: "desktop-native/internal/sidecar/sidecar.go",
		fn:   "StartWith",
		steps: []step{
			{call: "fa6ReapOrphan"},
			{call: "fa6ClaimInfo"},
			{call: "attachServer"},
			{call: "fa6Held"},
			{call: "*.fa6Spawn"},
			{call: "*.fa6WaitHealthy"},
			{call: "*.checkServerVersion"},
			{call: "*.fa6Supervise"},
		},
	},
	{
		name: "sidecar-decision-attach",
		file: "desktop-native/internal/sidecar/decision_server.go",
		fn:   "attachServer",
		steps: []step{
			{call: "*.AttachDaemonDecisions"},
		},
	},
	{
		name: "sidecar-stop",
		file: "desktop-native/internal/sidecar/sidecar.go",
		fn:   "Server.Stop",
		steps: []step{
			{call: "*.stopDecisionsLocked"}, // decision_server.go
			{call: "*.fa6Stop"},
		},
	},
	{
		// The in-lock cleanup Stop hands off to: the daemon watch is
		// cancelled, its control connection closed and the private pipe
		// lease revoked, in that order, before the process is stopped.
		name: "sidecar-decision-stop",
		file: "desktop-native/internal/sidecar/decision_server.go",
		fn:   "Server.stopDecisionsLocked",
		steps: []step{
			{call: "*.cancel"},
			{call: "*.Close"},
			{call: "*.revokeDecisionLocked"},
		},
	},
	{
		name: "quickchat-toggle",
		file: "desktop-native/internal/app/qw_qc.go",
		fn:   "App.qwQcToggle",
		steps: []step{
			{call: "*.decisionManual"},
			{call: "*.qwQcCreate"},
			{call: "*.showChat"},
		},
	},
	{
		name: "quickchat-create",
		file: "desktop-native/internal/app/qw_qc.go",
		fn:   "App.qwQcCreate",
		steps: []step{
			{call: "*.qwQcCreateHidden"},
			{call: "*.showChat"},
		},
	},
	{
		name: "quickchat-capture",
		file: "desktop-native/internal/app/decision_quickchat.go",
		fn:   "qwQc.showChat",
		steps: []step{
			{call: "*.hbCaptureThen"},
			{call: "*.panelCallback"},
			{call: "*.Show"},
			{call: "*.Focus"},
			{call: "*.qwQcFocusSoon"},
		},
	},
	{
		name: "quickchat-decision",
		file: "desktop-native/internal/app/decision_window.go",
		fn:   "App.decisionShow",
		steps: []step{
			{call: "*.qwQcCreateHidden"},
			{call: "*.enterDecision"},
			{call: "*.Show"},
		},
	},
	{
		name: "quickchat-close",
		file: "desktop-native/internal/app/qw_qc.go",
		fn:   "App.qwQcCreateHidden",
		steps: []step{
			{call: "*.OnClose"},
			{call: "*.decisionClosing"},
			{call: "qwQcSaveSize"},
			{call: "*.OnBlur"},
			{call: "*.qwQcBlur"},
		},
	},
	{
		name: "quickchat-blur",
		file: "desktop-native/internal/app/decision_quickchat.go",
		fn:   "App.decisionBlur",
		steps: []step{
			{call: "*.panelCallback"},
			{call: "*.IsFocused"},
			{call: "*.dismissDecision"},
		},
	},
	{
		name: "quickchat-show",
		file: "desktop-native/internal/app/qw_a3.go",
		fn:   "App.qwQcShow",
		steps: []step{
			{call: "*.decisionManual"},
			{call: "*.qwQcToggle"},
		},
	},
	{
		name: "quickchat-palette",
		file: "desktop-native/internal/app/qw_qc.go",
		fn:   "init",
		steps: []step{{call: "*.qwQcToggle"}},
	},
}

// calleeName is the call target as the source writes it, so a rule reads like
// the line it guards. Expressions the check has no name for get a placeholder
// instead of a guess.
func calleeName(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		if base := calleeName(x.X); base != "" {
			return base + "." + x.Sel.Name
		}
		return x.Sel.Name
	case *ast.ParenExpr:
		return calleeName(x.X)
	case *ast.StarExpr:
		return calleeName(x.X)
	case *ast.IndexExpr:
		return calleeName(x.X)
	case *ast.IndexListExpr:
		return calleeName(x.X)
	case *ast.CallExpr:
		return calleeName(x.Fun) + "()"
	case *ast.FuncLit:
		return "<func>"
	}
	return "<expr>"
}

// matches reports whether a call satisfies a rule step. `*.Name` accepts any
// receiver chain; a plain name also accepts a longer chain, so a qualified
// call still matches after its package qualifier grows a level.
func matches(want, got string) bool {
	if strings.HasPrefix(want, "*.") {
		return strings.HasSuffix(got, want[1:])
	}
	return got == want || strings.HasSuffix(got, "."+want)
}

type site struct {
	pos  token.Pos
	name string
}

// callsIn lists every call in the function body in source order, nested
// closures included. Order comes from the AST position, not from a line
// number, so the rules survive edits elsewhere in the file.
func callsIn(body *ast.BlockStmt) []site {
	var sites []site
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sites = append(sites, site{call.Pos(), calleeName(call.Fun)})
		return true
	})
	sort.SliceStable(sites, func(i, j int) bool { return sites[i].pos < sites[j].pos })
	return sites
}

func funcKey(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	return recvName(fn.Recv.List[0].Type) + "." + fn.Name.Name
}

func recvName(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.StarExpr:
		return recvName(x.X)
	case *ast.IndexExpr:
		return recvName(x.X)
	case *ast.IndexListExpr:
		return recvName(x.X)
	case *ast.Ident:
		return x.Name
	}
	return ""
}

func findFunc(file *ast.File, key string) *ast.FuncDecl {
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		if funcKey(fn) == key {
			return fn
		}
	}
	return nil
}

// declares reports whether the package directory defines sym at the top
// level. Test files and build tags are ignored: only the declaration's
// existence matters, not the platform it is built for.
func declares(dir, sym string) (bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, err
	}
	fset := token.NewFileSet()
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			return false, fmt.Errorf("%s: %w", filepath.Join(dir, name), err)
		}
		for _, decl := range file.Decls {
			switch x := decl.(type) {
			case *ast.FuncDecl:
				if x.Name.Name == sym {
					return true, nil
				}
			case *ast.GenDecl:
				for _, spec := range x.Specs {
					switch s := spec.(type) {
					case *ast.ValueSpec:
						for _, ident := range s.Names {
							if ident.Name == sym {
								return true, nil
							}
						}
					case *ast.TypeSpec:
						if s.Name.Name == sym {
							return true, nil
						}
					}
				}
			}
		}
	}
	return false, nil
}

// check runs one rule and returns the problems it found, plus the notes for
// steps that are dormant because the symbol they wait for is not declared.
func check(root string, r rule) (problems, notes []string, err error) {
	path := filepath.Join(root, r.file)
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, nil, err
	}
	fn := findFunc(file, r.fn)
	if fn == nil {
		return []string{fmt.Sprintf("%s: 找不到函数 %s", r.file, r.fn)}, nil, nil
	}
	sites := callsIn(fn.Body)
	at := -1
	prev := ""
	for _, st := range r.steps {
		if st.whenSym != "" {
			declared, err := declares(filepath.Join(root, st.whenDir), st.whenSym)
			if err != nil {
				return nil, nil, err
			}
			if !declared {
				notes = append(notes, fmt.Sprintf("%s 未声明，%s 这一步暂不要求", st.whenSym, st.call))
				continue
			}
		}
		next := -1
		for i := at + 1; i < len(sites); i++ {
			if matches(st.call, sites[i].name) {
				next = i
				break
			}
		}
		if next >= 0 {
			at = next
			prev = st.call
			continue
		}
		// Not found after the previous step: either the call is gone or it
		// slipped to the wrong side of that step.
		earlier := false
		for i := 0; i <= at; i++ {
			if matches(st.call, sites[i].name) {
				earlier = true
				break
			}
		}
		if earlier && prev != "" {
			problems = append(problems, fmt.Sprintf("次序错：%s 必须排在 %s 之后", st.call, prev))
		} else {
			problems = append(problems, fmt.Sprintf("缺少调用：%s", st.call))
		}
	}
	return problems, notes, nil
}

func main() {
	root := flag.String("root", ".", "repository root to check")
	only := flag.String("rule", "", "check only this rule (default: every rule)")
	flag.Parse()
	if flag.NArg() != 0 {
		fmt.Fprintf(os.Stderr, "wiring: 多余的参数：%s\n", strings.Join(flag.Args(), " "))
		os.Exit(2)
	}

	selected := rules
	if *only != "" {
		selected = nil
		for _, r := range rules {
			if r.name == *only {
				selected = append(selected, r)
			}
		}
		if len(selected) == 0 {
			fmt.Fprintf(os.Stderr, "wiring: 没有这条规则：%s\n", *only)
			os.Exit(2)
		}
	}

	failed := 0
	for _, r := range selected {
		problems, notes, err := check(*root, r)
		if err != nil {
			fmt.Fprintf(os.Stderr, "wiring: %v\n", err)
			os.Exit(2)
		}
		if len(problems) == 0 {
			fmt.Printf("PASS %s  (%s %s)\n", r.name, r.file, r.fn)
		} else {
			failed++
			fmt.Printf("FAIL %s  (%s %s)\n", r.name, r.file, r.fn)
			for _, p := range problems {
				fmt.Printf("  - %s\n", p)
			}
		}
		for _, note := range notes {
			fmt.Printf("  note %s: %s\n", r.name, note)
		}
	}

	fmt.Printf("wiring: %d 条规则，%d 条失败\n", len(selected), failed)
	fmt.Println("范围：只按调用名与函数体内的先后次序判断，不做类型检查、不跟踪跨函数数据流；")
	fmt.Println("      `*.Name` 只认方法名，嵌套闭包里的调用算在外层函数里。")
	if failed > 0 {
		os.Exit(1)
	}
}
