package console

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// mockMSMP is a minimal MSMP server for the tests: it upgrades the connection,
// records the subprotocol token and answers JSON-RPC command requests.
type mockMSMP struct {
	secret string
	// answer builds the JSON-RPC response text of one request.
	answer func(id json.RawMessage, method string) string
	// notifyFirst pushes a server notification before the answer.
	notifyFirst bool
	// pingFirst sends a ping frame before the answer.
	pingFirst bool
	// silent accepts requests without ever answering.
	silent bool

	mu        sync.Mutex
	methods   []string
	commands  []string
	protocols []string
	ln        net.Listener
}

func startMockMSMP(t *testing.T, srv *mockMSMP) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv.ln = ln
	t.Cleanup(func() { _ = ln.Close() })
	go srv.serve()
	return "ws://" + ln.Addr().String() + "/"
}

func (s *mockMSMP) serve() {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		go s.handle(conn)
	}
}

func (s *mockMSMP) handle(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	br := bufio.NewReader(conn)
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	key := req.Header.Get("Sec-WebSocket-Key")
	s.mu.Lock()
	s.protocols = append(s.protocols, req.Header.Get("Sec-WebSocket-Protocol"))
	s.mu.Unlock()
	if req.Header.Get("Upgrade") != "websocket" || key == "" {
		return
	}

	var handshake strings.Builder
	handshake.WriteString("HTTP/1.1 101 Switching Protocols\r\n")
	handshake.WriteString("Upgrade: websocket\r\n")
	handshake.WriteString("Connection: Upgrade\r\n")
	handshake.WriteString("Sec-WebSocket-Accept: " + wsAcceptKey(key) + "\r\n")
	handshake.WriteString("Sec-WebSocket-Protocol: " + MSMPSubprotocol + "\r\n\r\n")
	if _, err := conn.Write([]byte(handshake.String())); err != nil {
		return
	}

	for {
		frame, err := readWSFrame(br)
		if err != nil {
			return
		}
		switch frame.opcode {
		case wsOpClose:
			return
		case wsOpPong:
			continue
		case wsOpText:
		default:
			continue
		}
		var rpc struct {
			JSONRPC string          "json:\"jsonrpc\""
			ID      json.RawMessage "json:\"id\""
			Method  string          "json:\"method\""
			Params  map[string]any  "json:\"params\""
		}
		if err := json.Unmarshal(frame.payload, &rpc); err != nil {
			return
		}
		command, _ := rpc.Params["command"].(string)
		s.mu.Lock()
		s.methods = append(s.methods, rpc.Method)
		s.commands = append(s.commands, command)
		s.mu.Unlock()

		if s.pingFirst {
			if err := writeServerFrame(conn, wsOpPing, []byte("hb")); err != nil {
				return
			}
		}
		if s.notifyFirst {
			note := "{\"jsonrpc\":\"2.0\",\"method\":\"minecraft:server/status\",\"params\":{}}"
			if err := writeServerFrame(conn, wsOpText, []byte(note)); err != nil {
				return
			}
		}
		if s.silent {
			continue
		}
		if err := writeServerFrame(conn, wsOpText, []byte(s.answer(rpc.ID, rpc.Method))); err != nil {
			return
		}
	}
}

func (s *mockMSMP) recorded() (methods, commands, protocols []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.methods...),
		append([]string(nil), s.commands...),
		append([]string(nil), s.protocols...)
}

// writeServerFrame writes one unmasked server frame.
func writeServerFrame(w io.Writer, opcode byte, payload []byte) error {
	head := []byte{0x80 | opcode}
	n := len(payload)
	switch {
	case n < 126:
		head = append(head, byte(n))
	case n <= 0xFFFF:
		head = append(head, 126, byte(n>>8), byte(n))
	default:
		head = append(head, 127, 0, 0, 0, 0, byte(n>>24), byte(n>>16), byte(n>>8), byte(n))
	}
	if _, err := w.Write(head); err != nil {
		return err
	}
	if n == 0 {
		return nil
	}
	_, err := w.Write(payload)
	return err
}

// outputAnswer answers a command with the given console output.
func outputAnswer(output string) func(json.RawMessage, string) string {
	return func(id json.RawMessage, _ string) string {
		return "{\"jsonrpc\":\"2.0\",\"id\":" + string(id) + ",\"result\":{\"output\":\"" + output + "\"}}"
	}
}

func newMSMPExecutor(t *testing.T, url, secret string) *MSMPExecutor {
	t.Helper()
	exec, err := NewMSMPExecutor(MSMPOptions{URL: url, Secret: secret, Timeout: 2 * time.Second})
	if err != nil {
		t.Fatalf("NewMSMPExecutor: %v", err)
	}
	return exec
}

func TestMSMPExecutorRunsCommand(t *testing.T) {
	srv := &mockMSMP{secret: "s3cret", answer: outputAnswer("Froze the tick loop")}
	url := startMockMSMP(t, srv)
	exec := newMSMPExecutor(t, url, "s3cret")

	res, err := exec.Exec(context.Background(), ExecRequest{Command: "/tick freeze", Timeout: 2 * time.Second})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if res.Transport != string(TransportMSMP) || res.Command != "tick freeze" {
		t.Fatalf("result = %+v", res)
	}
	if res.Output != "Froze the tick loop" {
		t.Fatalf("output = %q", res.Output)
	}
	methods, commands, protocols := srv.recorded()
	if len(methods) != 1 || methods[0] != DefaultMSMPMethod {
		t.Fatalf("methods = %q", methods)
	}
	if len(commands) != 1 || commands[0] != "tick freeze" {
		t.Fatalf("commands = %q", commands)
	}
	if len(protocols) != 1 || protocols[0] != MSMPSubprotocol+", s3cret" {
		t.Fatalf("subprotocol = %q", protocols)
	}
}

func TestMSMPExecutorSkipsNotificationsAndPings(t *testing.T) {
	srv := &mockMSMP{secret: "s3cret", answer: outputAnswer("Stepped 5 ticks"), notifyFirst: true, pingFirst: true}
	url := startMockMSMP(t, srv)
	exec := newMSMPExecutor(t, url, "s3cret")

	res, err := exec.Exec(context.Background(), ExecRequest{Command: "tick step 5", Timeout: 2 * time.Second})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if res.Output != "Stepped 5 ticks" {
		t.Fatalf("output = %q", res.Output)
	}
}

func TestMSMPExecutorReadsStringResult(t *testing.T) {
	srv := &mockMSMP{
		secret: "s3cret",
		answer: func(id json.RawMessage, _ string) string {
			return "{\"jsonrpc\":\"2.0\",\"id\":" + string(id) + ",\"result\":\"plain output\"}"
		},
	}
	url := startMockMSMP(t, srv)
	exec := newMSMPExecutor(t, url, "s3cret")

	res, err := exec.Exec(context.Background(), ExecRequest{Command: "list", Timeout: 2 * time.Second})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if res.Output != "plain output" {
		t.Fatalf("output = %q", res.Output)
	}
}

func TestMSMPExecutorReportsServerError(t *testing.T) {
	srv := &mockMSMP{
		secret: "s3cret",
		answer: func(id json.RawMessage, _ string) string {
			return "{\"jsonrpc\":\"2.0\",\"id\":" + string(id) +
				",\"error\":{\"code\":-32601,\"message\":\"Method not found\"}}"
		},
	}
	url := startMockMSMP(t, srv)
	exec := newMSMPExecutor(t, url, "s3cret")

	_, err := exec.Exec(context.Background(), ExecRequest{Command: "list", Timeout: 2 * time.Second})
	if err == nil || !strings.Contains(err.Error(), "Method not found") {
		t.Fatalf("Exec error = %v, want the server error", err)
	}
}

func TestMSMPExecutorTimesOut(t *testing.T) {
	srv := &mockMSMP{secret: "s3cret", answer: outputAnswer("never"), silent: true}
	url := startMockMSMP(t, srv)
	exec := newMSMPExecutor(t, url, "s3cret")

	start := time.Now()
	_, err := exec.Exec(context.Background(), ExecRequest{Command: "list", Timeout: 80 * time.Millisecond})
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("Exec error = %v, want ErrTimeout", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("exec outlived its timeout: %v", elapsed)
	}
}

func TestMSMPExecutorRejectsEmptyCommand(t *testing.T) {
	srv := &mockMSMP{secret: "s3cret", answer: outputAnswer("ok")}
	url := startMockMSMP(t, srv)
	exec := newMSMPExecutor(t, url, "s3cret")

	if _, err := exec.Exec(context.Background(), ExecRequest{Command: "   "}); !errors.Is(err, ErrEmptyCommand) {
		t.Fatalf("Exec error = %v, want ErrEmptyCommand", err)
	}
	if _, err := NewMSMPExecutor(MSMPOptions{}); err == nil {
		t.Fatal("NewMSMPExecutor accepted an empty url")
	}
}

func TestWSKeyAndAccept(t *testing.T) {
	key, err := wsKey()
	if err != nil {
		t.Fatalf("wsKey: %v", err)
	}
	if key == "" {
		t.Fatal("wsKey returned an empty key")
	}
	// The example of RFC 6455 section 1.3.
	if got := wsAcceptKey("dGhlIHNhbXBsZSBub25jZQ=="); got != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" {
		t.Fatalf("wsAcceptKey = %q", got)
	}
}

func TestWSFrameRoundTrip(t *testing.T) {
	for _, payload := range [][]byte{nil, []byte("short"), []byte(strings.Repeat("x", 300))} {
		var buf strings.Builder
		if err := writeWSFrame(&buf, wsOpText, payload); err != nil {
			t.Fatalf("writeWSFrame: %v", err)
		}
		frame, err := readWSFrame(strings.NewReader(buf.String()))
		if err != nil {
			t.Fatalf("readWSFrame: %v", err)
		}
		if !frame.fin || frame.opcode != wsOpText {
			t.Fatalf("frame header = %+v", frame)
		}
		if string(frame.payload) != string(payload) {
			t.Fatalf("payload = %q, want %q", frame.payload, payload)
		}
	}
}
