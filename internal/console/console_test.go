package console

import (
	"context"
	"errors"
	"testing"
	"time"
)

// stubExecutor records the requests it receives and answers them with fn.
type stubExecutor struct {
	transport string
	calls     []ExecRequest
	fn        func(ExecRequest) (ExecResult, error)
}

func (s *stubExecutor) Exec(_ context.Context, req ExecRequest) (ExecResult, error) {
	s.calls = append(s.calls, req)
	if s.fn != nil {
		return s.fn(req)
	}
	return ExecResult{Transport: s.transport, Command: req.Command, Output: "ok"}, nil
}

func TestNormalizeTransport(t *testing.T) {
	cases := map[Transport]Transport{
		"":       TransportAuto,
		"auto":   TransportAuto,
		"STDIN":  TransportStdin,
		" Rcon ": TransportRcon,
		"msmp":   TransportMSMP,
	}
	for in, want := range cases {
		got, err := NormalizeTransport(in)
		if err != nil {
			t.Fatalf("NormalizeTransport(%q): %v", in, err)
		}
		if got != want {
			t.Fatalf("NormalizeTransport(%q) = %q, want %q", in, got, want)
		}
	}
	if _, err := NormalizeTransport("telnet"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("expected ErrUnsupported, got %v", err)
	}
}

func TestNormalizeTimeout(t *testing.T) {
	if got := NormalizeTimeout(0); got != DefaultTimeout {
		t.Fatalf("NormalizeTimeout(0) = %v", got)
	}
	if got := NormalizeTimeout(time.Hour); got != MaxTimeout {
		t.Fatalf("NormalizeTimeout(1h) = %v, want the cap", got)
	}
	if got := NormalizeTimeout(2 * time.Second); got != 2*time.Second {
		t.Fatalf("NormalizeTimeout(2s) = %v", got)
	}
}

func TestParseTimeout(t *testing.T) {
	if got, err := ParseTimeout(""); err != nil || got != DefaultTimeout {
		t.Fatalf("ParseTimeout(\"\") = %v, %v", got, err)
	}
	if got, err := ParseTimeout("5s"); err != nil || got != 5*time.Second {
		t.Fatalf("ParseTimeout(5s) = %v, %v", got, err)
	}
	if got, err := ParseTimeout("2"); err != nil || got != 2*time.Second {
		t.Fatalf("ParseTimeout(2) = %v, %v", got, err)
	}
	if got, err := ParseTimeout("500ms"); err != nil || got != 500*time.Millisecond {
		t.Fatalf("ParseTimeout(500ms) = %v, %v", got, err)
	}
	for _, bad := range []string{"0s", "-3s", "soon"} {
		if _, err := ParseTimeout(bad); err == nil {
			t.Fatalf("ParseTimeout(%q) accepted an invalid timeout", bad)
		}
	}
}

func TestNormalizeCommand(t *testing.T) {
	cases := map[string]string{
		"  /tick freeze  ": "tick freeze",
		"tick step 5":      "tick step 5",
		"/":                "",
		"   ":              "",
	}
	for in, want := range cases {
		if got := NormalizeCommand(in); got != want {
			t.Fatalf("NormalizeCommand(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRouterPrefersRCONForJVM(t *testing.T) {
	stdin := &stubExecutor{transport: string(TransportStdin)}
	rcon := &stubExecutor{transport: string(TransportRcon)}
	router, err := NewRouter(RouteOptions{Core: "paper", Stdin: stdin, RCON: rcon})
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	order := router.Preferred()
	if len(order) != 2 || order[0] != TransportRcon || order[1] != TransportStdin {
		t.Fatalf("preferred order = %v, want [rcon stdin]", order)
	}

	res, err := router.Exec(context.Background(), ExecRequest{Command: "/list"})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if res.Transport != string(TransportRcon) {
		t.Fatalf("transport = %q, want rcon", res.Transport)
	}
	if len(rcon.calls) != 1 || rcon.calls[0].Command != "list" {
		t.Fatalf("rcon calls = %+v", rcon.calls)
	}
	if len(stdin.calls) != 0 {
		t.Fatalf("stdin should not be used: %+v", stdin.calls)
	}
}

func TestRouterPrefersMSMPForPumpkin(t *testing.T) {
	stdin := &stubExecutor{transport: string(TransportStdin)}
	msmp := &stubExecutor{transport: string(TransportMSMP)}
	router, err := NewRouter(RouteOptions{Core: CorePumpkin, Stdin: stdin, MSMP: msmp})
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	order := router.Preferred()
	if len(order) != 2 || order[0] != TransportMSMP || order[1] != TransportStdin {
		t.Fatalf("preferred order = %v, want [msmp stdin]", order)
	}
	res, err := router.Exec(context.Background(), ExecRequest{Command: "tick freeze"})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if res.Transport != string(TransportMSMP) {
		t.Fatalf("transport = %q, want msmp", res.Transport)
	}
}

func TestRouterFallsBackToStdin(t *testing.T) {
	stdin := &stubExecutor{transport: string(TransportStdin)}
	rcon := &stubExecutor{
		transport: string(TransportRcon),
		fn: func(ExecRequest) (ExecResult, error) {
			return ExecResult{}, ErrTimeout
		},
	}
	router, err := NewRouter(RouteOptions{Core: "purpur", Stdin: stdin, RCON: rcon})
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	res, err := router.Exec(context.Background(), ExecRequest{Command: "tick step 5"})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if res.Transport != string(TransportStdin) {
		t.Fatalf("transport = %q, want the stdin fallback", res.Transport)
	}
	if len(rcon.calls) != 1 || len(stdin.calls) != 1 {
		t.Fatalf("calls: rcon=%d stdin=%d", len(rcon.calls), len(stdin.calls))
	}
}

func TestRouterExplicitTransport(t *testing.T) {
	stdin := &stubExecutor{transport: string(TransportStdin)}
	rcon := &stubExecutor{transport: string(TransportRcon)}
	router, err := NewRouter(RouteOptions{Core: "paper", Stdin: stdin, RCON: rcon})
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	res, err := router.Exec(context.Background(), ExecRequest{Command: "list", Transport: TransportStdin})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if res.Transport != string(TransportStdin) || len(rcon.calls) != 0 {
		t.Fatalf("explicit stdin transport was ignored: %+v", res)
	}
	if _, err := router.Exec(context.Background(), ExecRequest{Command: "list", Transport: TransportMSMP}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("expected ErrUnsupported for a missing backend, got %v", err)
	}
	if _, err := router.Exec(context.Background(), ExecRequest{Command: "  "}); !errors.Is(err, ErrEmptyCommand) {
		t.Fatalf("expected ErrEmptyCommand, got %v", err)
	}
}

func TestNewRouterNeedsStdin(t *testing.T) {
	if _, err := NewRouter(RouteOptions{Core: "paper"}); err == nil {
		t.Fatal("NewRouter accepted a router without a stdin backend")
	}
}

func TestCoreTransportOrder(t *testing.T) {
	all := map[Transport]Executor{
		TransportStdin: &stubExecutor{},
		TransportRcon:  &stubExecutor{},
		TransportMSMP:  &stubExecutor{},
	}
	if got := CoreTransportOrder("paper", all); len(got) != 2 || got[0] != TransportRcon {
		t.Fatalf("jvm order = %v", got)
	}
	if got := CoreTransportOrder("pumpkin", all); len(got) != 2 || got[0] != TransportMSMP {
		t.Fatalf("pumpkin order = %v", got)
	}
	stdinOnly := map[Transport]Executor{TransportStdin: &stubExecutor{}}
	if got := CoreTransportOrder("paper", stdinOnly); len(got) != 1 || got[0] != TransportStdin {
		t.Fatalf("stdin only order = %v", got)
	}
	msmpOnly := map[Transport]Executor{TransportMSMP: &stubExecutor{}}
	if got := CoreTransportOrder("paper", msmpOnly); len(got) != 0 {
		t.Fatalf("paper without rcon or stdin = %v, want none", got)
	}
}

func TestIsPumpkinCore(t *testing.T) {
	for _, core := range []string{"pumpkin", "Pumpkin", " pumpkin-mc "} {
		if !IsPumpkinCore(core) {
			t.Fatalf("IsPumpkinCore(%q) = false", core)
		}
	}
	for _, core := range []string{"paper", "folia", "vanilla", ""} {
		if IsPumpkinCore(core) {
			t.Fatalf("IsPumpkinCore(%q) = true", core)
		}
	}
}
