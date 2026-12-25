package console

import (
	"bytes"
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"time"
)

// mockRCON is a Source RCON server for the tests. It answers authentication
// like a Minecraft server does: an empty response-value packet
// followed by the auth response.
type mockRCON struct {
	password string
	replies  map[string][]string

	mu           sync.Mutex
	commands     []string
	noTerminator bool
	silent       bool

	ln net.Listener
}

func startMockRCON(t *testing.T, srv *mockRCON) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv.ln = ln
	t.Cleanup(func() { _ = ln.Close() })
	go srv.serve()
	return ln.Addr().String()
}

func (s *mockRCON) serve() {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		go s.handle(conn)
	}
}

func (s *mockRCON) handle(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	for {
		pkt, err := readRCONPacket(conn)
		if err != nil {
			return
		}
		switch pkt.Type {
		case rconTypeAuth:
			if pkt.Body != s.password {
				_, _ = conn.Write(encodeRCONPacket(rconPacket{ID: -1, Type: rconTypeAuthResponse}))
				continue
			}
			_, _ = conn.Write(encodeRCONPacket(rconPacket{ID: pkt.ID, Type: rconTypeResponse}))
			_, _ = conn.Write(encodeRCONPacket(rconPacket{ID: pkt.ID, Type: rconTypeAuthResponse}))
		case rconTypeCommand:
			s.mu.Lock()
			s.commands = append(s.commands, pkt.Body)
			silent, noTerminator := s.silent, s.noTerminator
			chunks := s.replies[pkt.Body]
			s.mu.Unlock()
			if silent {
				continue
			}
			for _, chunk := range chunks {
				_, _ = conn.Write(encodeRCONPacket(rconPacket{ID: pkt.ID, Type: rconTypeResponse, Body: chunk}))
			}
			if !noTerminator {
				_, _ = conn.Write(encodeRCONPacket(rconPacket{ID: pkt.ID, Type: rconTypeResponse}))
			}
		}
	}
}

func (s *mockRCON) recorded() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.commands...)
}

func newMockRCON(t *testing.T) (*mockRCON, string) {
	t.Helper()
	srv := &mockRCON{
		password: "s3cret",
		replies: map[string][]string{
			"list":        {"There are 0 of a max of 20 players online"},
			"help":        {"line one\n", "line two"},
			"tick step 5": {"Stepped 5 ticks"},
		},
	}
	addr := startMockRCON(t, srv)
	return srv, addr
}

func newRCONExecutor(t *testing.T, addr, password string) *RCONExecutor {
	t.Helper()
	exec, err := NewRCONExecutor(RCONOptions{
		Addr:       addr,
		Password:   password,
		Timeout:    2 * time.Second,
		IdleWindow: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewRCONExecutor: %v", err)
	}
	return exec
}

func TestRCONExecutorRunsCommand(t *testing.T) {
	srv, addr := newMockRCON(t)
	exec := newRCONExecutor(t, addr, srv.password)

	res, err := exec.Exec(context.Background(), ExecRequest{Command: "/list", Timeout: 2 * time.Second})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if res.Transport != string(TransportRcon) || res.Command != "list" {
		t.Fatalf("result = %+v", res)
	}
	if res.Output != "There are 0 of a max of 20 players online" {
		t.Fatalf("output = %q", res.Output)
	}
	if got := srv.recorded(); len(got) != 1 || got[0] != "list" {
		t.Fatalf("server received %q", got)
	}
}

func TestRCONExecutorJoinsMultiPacketResponse(t *testing.T) {
	srv, addr := newMockRCON(t)
	exec := newRCONExecutor(t, addr, srv.password)

	res, err := exec.Exec(context.Background(), ExecRequest{Command: "help", Timeout: 2 * time.Second})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if res.Output != "line one\nline two" {
		t.Fatalf("output = %q", res.Output)
	}
}

func TestRCONExecutorReturnsOutputWithoutTerminator(t *testing.T) {
	srv, addr := newMockRCON(t)
	srv.noTerminator = true
	exec := newRCONExecutor(t, addr, srv.password)

	start := time.Now()
	res, err := exec.Exec(context.Background(), ExecRequest{Command: "list", Timeout: 2 * time.Second})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if res.Output != "There are 0 of a max of 20 players online" {
		t.Fatalf("output = %q", res.Output)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("exec waited %v for a terminator that never came", elapsed)
	}
}

func TestRCONExecutorRejectsWrongPassword(t *testing.T) {
	_, addr := newMockRCON(t)
	exec := newRCONExecutor(t, addr, "wrong")

	if _, err := exec.Exec(context.Background(), ExecRequest{Command: "list"}); !errors.Is(err, ErrAuthFailed) {
		t.Fatalf("Exec error = %v, want ErrAuthFailed", err)
	}
}

func TestRCONExecutorTimesOut(t *testing.T) {
	srv, addr := newMockRCON(t)
	srv.silent = true
	exec := newRCONExecutor(t, addr, srv.password)

	start := time.Now()
	_, err := exec.Exec(context.Background(), ExecRequest{Command: "list", Timeout: 80 * time.Millisecond})
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("Exec error = %v, want ErrTimeout", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("exec outlived its timeout: %v", elapsed)
	}
}

func TestRCONExecutorRejectsEmptyCommand(t *testing.T) {
	_, addr := newMockRCON(t)
	exec := newRCONExecutor(t, addr, "s3cret")

	if _, err := exec.Exec(context.Background(), ExecRequest{Command: "/"}); !errors.Is(err, ErrEmptyCommand) {
		t.Fatalf("Exec error = %v, want ErrEmptyCommand", err)
	}
	if _, err := NewRCONExecutor(RCONOptions{}); err == nil {
		t.Fatal("NewRCONExecutor accepted an empty address")
	}
}

func TestRCONPacketRoundTrip(t *testing.T) {
	packet := rconPacket{ID: 42, Type: rconTypeCommand, Body: "tick freeze"}
	encoded := encodeRCONPacket(packet)

	decoded, err := readRCONPacket(bytes.NewReader(encoded))
	if err != nil {
		t.Fatalf("readRCONPacket: %v", err)
	}
	if decoded.ID != packet.ID || decoded.Type != packet.Type || decoded.Body != packet.Body {
		t.Fatalf("decoded = %+v, want %+v", decoded, packet)
	}

	if _, err := readRCONPacket(bytes.NewReader([]byte{0xff, 0xff, 0xff, 0xff})); err == nil {
		t.Fatal("readRCONPacket accepted an oversized packet")
	}
}
