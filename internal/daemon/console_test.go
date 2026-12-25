package daemon

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smile-minecraft/mc-dev-serve/internal/api"
	"github.com/smile-minecraft/mc-dev-serve/internal/world"
)

// testRCONServer is a minimal Source RCON server for the HTTP tests. It
// authenticates like a JVM core: an empty response packet followed by the auth
// response, then one response packet plus a terminator per command.
type testRCONServer struct {
	password string
	reply    func(command string) string

	mu       sync.Mutex
	commands []string
	ln       net.Listener
}

func startTestRCONServer(t *testing.T, password string, reply func(string) string) *testRCONServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen rcon: %v", err)
	}
	srv := &testRCONServer{password: password, reply: reply, ln: ln}
	t.Cleanup(func() { _ = ln.Close() })
	go srv.serve()
	return srv
}

func (s *testRCONServer) port() int {
	return s.ln.Addr().(*net.TCPAddr).Port
}

func (s *testRCONServer) recorded() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.commands...)
}

func (s *testRCONServer) serve() {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		go s.handle(conn)
	}
}

func (s *testRCONServer) handle(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	for {
		id, typ, body, err := readTestRCONPacket(conn)
		if err != nil {
			return
		}
		switch typ {
		case 3:
			if body != s.password {
				_, _ = conn.Write(testRCONPacket(-1, 2, ""))
				continue
			}
			_, _ = conn.Write(testRCONPacket(id, 0, ""))
			_, _ = conn.Write(testRCONPacket(id, 2, ""))
		case 2:
			s.mu.Lock()
			s.commands = append(s.commands, body)
			s.mu.Unlock()
			text := ""
			if s.reply != nil {
				text = s.reply(body)
			}
			_, _ = conn.Write(testRCONPacket(id, 0, text))
			_, _ = conn.Write(testRCONPacket(id, 0, ""))
		}
	}
}

func testRCONPacket(id, typ int32, body string) []byte {
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.LittleEndian, int32(len(body)+10))
	_ = binary.Write(&buf, binary.LittleEndian, id)
	_ = binary.Write(&buf, binary.LittleEndian, typ)
	buf.WriteString(body)
	buf.Write([]byte{0, 0})
	return buf.Bytes()
}

func readTestRCONPacket(r io.Reader) (int32, int32, string, error) {
	var size int32
	if err := binary.Read(r, binary.LittleEndian, &size); err != nil {
		return 0, 0, "", err
	}
	if size < 10 || size > 4096 {
		return 0, 0, "", fmt.Errorf("unexpected rcon packet size %d", size)
	}
	payload := make([]byte, size)
	if _, err := io.ReadFull(r, payload); err != nil {
		return 0, 0, "", err
	}
	id := int32(binary.LittleEndian.Uint32(payload[0:4]))
	typ := int32(binary.LittleEndian.Uint32(payload[4:8]))
	body := strings.TrimRight(string(payload[8:]), "\x00")
	return id, typ, body, nil
}

// execViaAPI posts one console command to the exec endpoint.
func execViaAPI(t *testing.T, srv *Server, id string, body api.ExecRequest) *httptest.ResponseRecorder {
	t.Helper()
	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode exec request: %v", err)
	}
	return doRequest(t, srv.handleInstance, http.MethodPost, api.InstanceActionPath(id, api.InstanceExecAction), "application/json", payload)
}

func TestExecAPIOverStdin(t *testing.T) {
	srv, _ := newTestServerWithInstances(t)
	view := startViaAPI(t, srv, `{"id":"paper-1","core":"paper","version":"1.21.4"}`)

	rec := execViaAPI(t, srv, view.ID, api.ExecRequest{Command: "/tick freeze", Transport: api.TransportStdin, Timeout: "3s"})
	if rec.Code != http.StatusOK {
		t.Fatalf("exec status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var res api.ExecResponse
	decodeBody(t, rec, &res)
	if res.Instance != view.ID || res.Transport != api.TransportStdin {
		t.Fatalf("response = %+v", res)
	}
	if res.Command != "tick freeze" {
		t.Fatalf("command = %q, want the normalised command", res.Command)
	}
	if !strings.Contains(res.Output, "helper: command tick freeze") {
		t.Fatalf("output = %q, want the console echo of the command", res.Output)
	}
	if res.DurationMs <= 0 {
		t.Fatalf("durationMs = %v, want a measured duration", res.DurationMs)
	}
}

func TestExecAPIDeterministicPrimitives(t *testing.T) {
	srv, _ := newTestServerWithInstances(t)
	view := startViaAPI(t, srv, `{"id":"paper-1","core":"paper"}`)

	for _, command := range []string{"tick freeze", "tick step 20", "tick unfreeze", "op Steve", "tp Steve 10 64.5 -3"} {
		rec := execViaAPI(t, srv, view.ID, api.ExecRequest{Command: command, Timeout: "3s"})
		if rec.Code != http.StatusOK {
			t.Fatalf("exec %q status = %d, body = %s", command, rec.Code, rec.Body.String())
		}
		var res api.ExecResponse
		decodeBody(t, rec, &res)
		if res.Command != command {
			t.Fatalf("command = %q, want %q", res.Command, command)
		}
		if !strings.Contains(res.Output, "helper: command "+command) {
			t.Fatalf("output of %q = %q", command, res.Output)
		}
	}
}

func TestExecAPIRCONTransport(t *testing.T) {
	srv, _ := newTestServerWithInstances(t)
	rcon := startTestRCONServer(t, world.DefaultRconPassword, func(cmd string) string {
		return "rcon reply to " + cmd
	})
	body := fmt.Sprintf(`{"id":"paper-1","core":"paper","rconPort":%d}`, rcon.port())
	view := startViaAPI(t, srv, body)
	if view.RconPort != rcon.port() {
		t.Fatalf("rcon port = %d, want %d", view.RconPort, rcon.port())
	}

	rec := execViaAPI(t, srv, view.ID, api.ExecRequest{Command: "list", Transport: api.TransportRcon, Timeout: "3s"})
	if rec.Code != http.StatusOK {
		t.Fatalf("exec status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var res api.ExecResponse
	decodeBody(t, rec, &res)
	if res.Transport != api.TransportRcon {
		t.Fatalf("transport = %q, want rcon", res.Transport)
	}
	if !strings.Contains(res.Output, "rcon reply to list") {
		t.Fatalf("output = %q", res.Output)
	}
	if got := rcon.recorded(); len(got) != 1 || got[0] != "list" {
		t.Fatalf("rcon commands = %v", got)
	}
}

func TestExecAPIAutoPrefersRCONAndFallsBackToStdin(t *testing.T) {
	srv, _ := newTestServerWithInstances(t)
	rcon := startTestRCONServer(t, world.DefaultRconPassword, func(string) string {
		return "auto rcon reply"
	})
	body := fmt.Sprintf(`{"id":"paper-1","core":"paper","rconPort":%d}`, rcon.port())
	withRCON := startViaAPI(t, srv, body)

	rec := execViaAPI(t, srv, withRCON.ID, api.ExecRequest{Command: "list", Timeout: "3s"})
	if rec.Code != http.StatusOK {
		t.Fatalf("exec status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var res api.ExecResponse
	decodeBody(t, rec, &res)
	if res.Transport != api.TransportRcon {
		t.Fatalf("transport = %q, want rcon on the auto path", res.Transport)
	}

	// The pumpkin core has no RCON backend, so the auto path stays on stdin.
	pumpkin := startViaAPI(t, srv, `{"id":"pumpkin-1","core":"pumpkin"}`)
	rec = execViaAPI(t, srv, pumpkin.ID, api.ExecRequest{Command: "tick freeze", Timeout: "3s"})
	if rec.Code != http.StatusOK {
		t.Fatalf("exec status = %d, body = %s", rec.Code, rec.Body.String())
	}
	res = api.ExecResponse{}
	decodeBody(t, rec, &res)
	if res.Transport != api.TransportStdin {
		t.Fatalf("transport = %q, want the stdin fallback", res.Transport)
	}
	if !strings.Contains(res.Output, "helper: command tick freeze") {
		t.Fatalf("output = %q", res.Output)
	}
}

func TestExecAPIMSMSPUnreachableFallsBackToStdin(t *testing.T) {
	srv, _ := newTestServerWithInstances(t)
	// Point the pumpkin core at a closed port: the MSMP backend must be wired
	// and the auto path must survive its failure.
	dead := freeAddr(t)
	srv.cfg.MSMPURL = func(id string) string { return "ws://" + dead + "/" }
	srv.cfg.MSMPSecret = func(string) string { return "secret" }
	view := startViaAPI(t, srv, `{"id":"pumpkin-1","core":"pumpkin"}`)

	rec := execViaAPI(t, srv, view.ID, api.ExecRequest{Command: "tick step 5", Timeout: "3s"})
	if rec.Code != http.StatusOK {
		t.Fatalf("exec status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var res api.ExecResponse
	decodeBody(t, rec, &res)
	if res.Transport != api.TransportStdin {
		t.Fatalf("transport = %q, want the stdin fallback", res.Transport)
	}
	if !strings.Contains(res.Output, "helper: command tick step 5") {
		t.Fatalf("output = %q", res.Output)
	}
}

func TestExecAPIErrors(t *testing.T) {
	srv, mgr := newTestServerWithInstances(t)
	view := startViaAPI(t, srv, `{"id":"paper-1","core":"paper"}`)

	cases := []struct {
		name string
		id   string
		req  api.ExecRequest
		code int
		err  string
	}{
		{name: "empty command", id: view.ID, req: api.ExecRequest{Command: "  "}, code: http.StatusBadRequest, err: "invalid_request"},
		{name: "unknown transport", id: view.ID, req: api.ExecRequest{Command: "list", Transport: "telnet"}, code: http.StatusBadRequest, err: "unsupported_transport"},
		{name: "invalid timeout", id: view.ID, req: api.ExecRequest{Command: "list", Timeout: "soon"}, code: http.StatusBadRequest, err: "invalid_request"},
		{name: "unknown instance", id: "ghost", req: api.ExecRequest{Command: "list"}, code: http.StatusNotFound, err: "instance_not_found"},
	}
	for _, tc := range cases {
		rec := execViaAPI(t, srv, tc.id, tc.req)
		if rec.Code != tc.code {
			t.Fatalf("%s: status = %d, want %d, body = %s", tc.name, rec.Code, tc.code, rec.Body.String())
		}
		var errResp api.ErrorResponse
		decodeBody(t, rec, &errResp)
		if errResp.Code != tc.err {
			t.Fatalf("%s: code = %q, want %q", tc.name, errResp.Code, tc.err)
		}
	}

	// A stopped instance cannot receive console commands.
	if _, err := mgr.Stop(t.Context(), view.ID); err != nil {
		t.Fatalf("stop: %v", err)
	}
	rec := execViaAPI(t, srv, view.ID, api.ExecRequest{Command: "list"})
	if rec.Code != http.StatusConflict {
		t.Fatalf("stopped status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var errResp api.ErrorResponse
	decodeBody(t, rec, &errResp)
	if errResp.Code != "instance_not_running" {
		t.Fatalf("code = %q", errResp.Code)
	}

	// The endpoint is POST only.
	rec = doRequest(t, srv.handleInstance, http.MethodGet, api.InstanceActionPath(view.ID, api.InstanceExecAction), "", nil)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET exec status = %d", rec.Code)
	}
}

func TestLogsAPIReturnsTopNDiagnostics(t *testing.T) {
	srv, mgr := newTestServerWithInstances(t)
	view := startViaAPI(t, srv, `{"id":"paper-1","core":"paper"}`)
	logPath, err := mgr.LogPath(view.ID)
	if err != nil {
		t.Fatalf("log path: %v", err)
	}

	appendLog(t, logPath, strings.Join([]string{
		"[12:00:01] [Server thread/ERROR]: java.lang.IllegalStateException: world state is broken",
		"	at com.example.plugin.TickHandler.run(TickHandler.java:42)",
		"[12:00:02] [Server thread/ERROR]: java.lang.NullPointerException: null",
		"	at com.example.plugin.WorldState.get(WorldState.java:88)",
		"[12:00:03] [Server thread/INFO]: Saved the game",
	}, "\n")+"\n")

	rec := doRequest(t, srv.handleInstance, http.MethodGet, api.InstanceActionPath(view.ID, api.InstanceLogsAction)+"?limit=1", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("logs status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var res api.LogsResponse
	decodeBody(t, rec, &res)
	if res.Instance != view.ID || res.RawLogPath != logPath {
		t.Fatalf("response = %+v", res)
	}
	if len(res.Diagnostics) != 1 {
		t.Fatalf("diagnostics = %+v, want the Top-1 summary", res.Diagnostics)
	}
	if res.TotalDiagnostics != 2 || !res.Truncated {
		t.Fatalf("total = %d, truncated = %v", res.TotalDiagnostics, res.Truncated)
	}
	diag := res.Diagnostics[0]
	if diag.Kind != "java-stacktrace" || diag.File != "TickHandler.java" || diag.Line != 42 {
		t.Fatalf("diagnostic = %+v", diag)
	}
	if res.Counts["java-stacktrace"] != 2 {
		t.Fatalf("counts = %+v", res.Counts)
	}
	if len(res.Tail) != 0 {
		t.Fatalf("tail = %v, want raw lines only on request", res.Tail)
	}

	// The raw tail stays opt-in and bounded.
	rec = doRequest(t, srv.handleInstance, http.MethodGet, api.InstanceActionPath(view.ID, api.InstanceLogsAction)+"?tail=2", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("tail status = %d, body = %s", rec.Code, rec.Body.String())
	}
	res = api.LogsResponse{}
	decodeBody(t, rec, &res)
	if len(res.Tail) != 2 {
		t.Fatalf("tail = %v", res.Tail)
	}
	if !strings.Contains(strings.Join(res.Tail, "\n"), "Saved the game") {
		t.Fatalf("tail = %v, want the last lines of the log", res.Tail)
	}
}

func TestLogsAPISinceFilter(t *testing.T) {
	srv, mgr := newTestServerWithInstances(t)
	view := startViaAPI(t, srv, `{"id":"paper-1","core":"paper"}`)
	logPath, err := mgr.LogPath(view.ID)
	if err != nil {
		t.Fatalf("log path: %v", err)
	}

	now := time.Now().UTC()
	appendLog(t, logPath, strings.Join([]string{
		now.Add(-2*time.Hour).Format(time.RFC3339) + " [Server thread/ERROR]: java.lang.IllegalStateException: old failure",
		now.Add(-2*time.Hour).Format(time.RFC3339) + "	at com.example.Old.run(Old.java:1)",
		now.Format(time.RFC3339) + " [Server thread/ERROR]: java.lang.NullPointerException: fresh failure",
		now.Format(time.RFC3339) + "	at com.example.Fresh.run(Fresh.java:9)",
	}, "\n")+"\n")

	rec := doRequest(t, srv.handleInstance, http.MethodGet, api.InstanceActionPath(view.ID, api.InstanceLogsAction)+"?since=5m", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("logs status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var res api.LogsResponse
	decodeBody(t, rec, &res)
	if res.Since == "" {
		t.Fatalf("since = empty, want the resolved cutoff")
	}
	if len(res.Diagnostics) != 1 {
		t.Fatalf("diagnostics = %+v", res.Diagnostics)
	}
	if res.Diagnostics[0].File != "Fresh.java" || res.Diagnostics[0].Line != 9 {
		t.Fatalf("diagnostic = %+v", res.Diagnostics[0])
	}
	if res.FilteredLines >= res.TotalLines {
		t.Fatalf("filtered lines = %d of %d, want the old lines dropped", res.FilteredLines, res.TotalLines)
	}

	// A malformed since and a malformed limit are rejected.
	for _, query := range []string{"?since=yesterday", "?limit=abc", "?tail=-1"} {
		rec = doRequest(t, srv.handleInstance, http.MethodGet, api.InstanceActionPath(view.ID, api.InstanceLogsAction)+query, "", nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s status = %d, body = %s", query, rec.Code, rec.Body.String())
		}
	}

	// The endpoint is GET only.
	rec = doRequest(t, srv.handleInstance, http.MethodPost, api.InstanceActionPath(view.ID, api.InstanceLogsAction), "application/json", []byte("{}"))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST logs status = %d", rec.Code)
	}

	// A missing log file is reported as such.
	if err := os.Remove(logPath); err != nil {
		t.Fatalf("remove log: %v", err)
	}
	rec = doRequest(t, srv.handleInstance, http.MethodGet, api.InstanceActionPath(view.ID, api.InstanceLogsAction), "", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing log status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var errResp api.ErrorResponse
	decodeBody(t, rec, &errResp)
	if errResp.Code != "log_not_found" {
		t.Fatalf("code = %q", errResp.Code)
	}
}

func TestDiagnosticsParseAPITextAndPath(t *testing.T) {
	srv, _ := newTestServerWithInstances(t)

	build := strings.Join([]string{
		"e: file:///work/proj/src/main/kotlin/Foo.kt:42:13: unresolved reference: bar",
		"[ERROR] /work/proj/src/main/java/com/example/Bar.java:[42,13] cannot find symbol",
		"error[E0308]: mismatched types",
		" --> src/main.rs:42:13",
	}, "\n")
	payload, err := json.Marshal(api.DiagnosticsParseRequest{Text: build, TopN: 2})
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	rec := doRequest(t, srv.handleDiagnosticsParse, http.MethodPost, api.DiagnosticsParsePath, "application/json", payload)
	if rec.Code != http.StatusOK {
		t.Fatalf("parse status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var res api.DiagnosticsParseResponse
	decodeBody(t, rec, &res)
	if len(res.Diagnostics) != 2 || !res.Truncated || res.TotalDiagnostics != 3 {
		t.Fatalf("response = %+v", res)
	}
	if res.Diagnostics[0].Kind == "" || res.Diagnostics[0].File == "" || res.Diagnostics[0].Line == 0 {
		t.Fatalf("diagnostic = %+v", res.Diagnostics[0])
	}

	// A log file inside the work directory is parsed by path.
	logPath := filepath.Join(srv.cfg.WorkDir, "paper-1", "logs", "console.log")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(logPath, []byte("thread 'main' panicked at src/foo.rs:42:5:\nboom\n"), 0o644); err != nil {
		t.Fatalf("write log: %v", err)
	}
	payload, err = json.Marshal(api.DiagnosticsParseRequest{Path: logPath, TailLines: 1})
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	rec = doRequest(t, srv.handleDiagnosticsParse, http.MethodPost, api.DiagnosticsParsePath, "application/json", payload)
	if rec.Code != http.StatusOK {
		t.Fatalf("parse status = %d, body = %s", rec.Code, rec.Body.String())
	}
	res = api.DiagnosticsParseResponse{}
	decodeBody(t, rec, &res)
	if res.SourcePath != logPath {
		t.Fatalf("sourcePath = %q", res.SourcePath)
	}
	if len(res.Diagnostics) != 1 || res.Diagnostics[0].Kind != "rust-panic" {
		t.Fatalf("diagnostics = %+v", res.Diagnostics)
	}
	if res.Diagnostics[0].File != "src/foo.rs" || res.Diagnostics[0].Line != 42 {
		t.Fatalf("diagnostic = %+v", res.Diagnostics[0])
	}
	if len(res.Tail) != 1 {
		t.Fatalf("tail = %v", res.Tail)
	}

	// A path outside the work and cache directories is refused.
	outside := filepath.Join(t.TempDir(), "outside.log")
	if err := os.WriteFile(outside, []byte("error[E0308]: mismatched types\n"), 0o644); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	payload, err = json.Marshal(api.DiagnosticsParseRequest{Path: outside})
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	rec = doRequest(t, srv.handleDiagnosticsParse, http.MethodPost, api.DiagnosticsParsePath, "application/json", payload)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("outside status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var errResp api.ErrorResponse
	decodeBody(t, rec, &errResp)
	if errResp.Code != "invalid_path" {
		t.Fatalf("code = %q", errResp.Code)
	}

	// An empty request and a non-POST method are rejected.
	rec = doRequest(t, srv.handleDiagnosticsParse, http.MethodPost, api.DiagnosticsParsePath, "application/json", []byte("{}"))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty status = %d", rec.Code)
	}
	rec = doRequest(t, srv.handleDiagnosticsParse, http.MethodGet, api.DiagnosticsParsePath, "", nil)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET status = %d", rec.Code)
	}
}

// appendLog appends text to a log file, creating it when it is missing.
func appendLog(t *testing.T, path, text string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatalf("open log: %v", err)
	}
	defer func() { _ = file.Close() }()
	if _, err := file.WriteString(text); err != nil {
		t.Fatalf("append log: %v", err)
	}
}
