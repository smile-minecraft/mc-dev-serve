package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const (
	// MSMPSubprotocol is the WebSocket subprotocol of the server management
	// protocol (MSMP).
	MSMPSubprotocol = "minecraft-v1"
	// DefaultMSMPMethod is the JSON-RPC method that runs one console command
	// when the caller does not name another one. MSMP servers prefix methods
	// without a namespace with "minecraft:".
	DefaultMSMPMethod = "minecraft:command/execute"
)

// MSMPOptions configures the PumpkinMC MSMP WebSocket backend.
type MSMPOptions struct {
	// URL is the MSMP endpoint, for example ws://127.0.0.1:25565/.
	URL string
	// Secret is the MSMP secret; it travels as the subprotocol token.
	Secret string
	// Method is the JSON-RPC method that runs one console command.
	Method string
	// Timeout bounds every command without its own timeout.
	Timeout time.Duration
}

// MSMPExecutor speaks the JSON-RPC dialect of the PumpkinMC MSMP control
// plane over a WebSocket connection.
type MSMPExecutor struct {
	opts MSMPOptions
	seq  atomic.Int64
}

// NewMSMPExecutor builds the MSMP backend.
func NewMSMPExecutor(opts MSMPOptions) (*MSMPExecutor, error) {
	if strings.TrimSpace(opts.URL) == "" {
		return nil, errors.New("console: msmp url is required")
	}
	if strings.TrimSpace(opts.Method) == "" {
		opts.Method = DefaultMSMPMethod
	}
	return &MSMPExecutor{opts: opts}, nil
}

// rpcRequest is one JSON-RPC 2.0 request.
type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

// rpcError is the error object of a JSON-RPC response.
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// rpcResponse is one JSON-RPC 2.0 response.
type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Result  json.RawMessage `json:"result"`
	Error   *rpcError       `json:"error"`
}

// Exec opens an MSMP session, runs one console command and closes the session.
func (e *MSMPExecutor) Exec(ctx context.Context, req ExecRequest) (res ExecResult, err error) {
	cmd := NormalizeCommand(req.Command)
	res = ExecResult{Transport: string(TransportMSMP), Command: cmd}
	start := time.Now()
	defer func() { res.DurationMs = millis(time.Since(start)) }()

	if cmd == "" {
		return res, ErrEmptyCommand
	}

	timeout := NormalizeTimeout(req.Timeout)
	if req.Timeout <= 0 && e.opts.Timeout > 0 {
		timeout = NormalizeTimeout(e.opts.Timeout)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	header := http.Header{}
	header.Set("Sec-WebSocket-Protocol", e.subprotocol())

	ws, err := dialWS(ctx, e.opts.URL, header)
	if err != nil {
		return res, err
	}
	defer func() { _ = ws.close() }()

	id := e.seq.Add(1)
	payload, err := json.Marshal(rpcRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  e.opts.Method,
		Params:  map[string]string{"command": cmd},
	})
	if err != nil {
		return res, fmt.Errorf("console: encode msmp request: %w", err)
	}
	if err := ws.writeText(payload); err != nil {
		if isTimeout(err) {
			return res, ErrTimeout
		}
		return res, fmt.Errorf("console: send msmp request: %w", err)
	}

	output, err := awaitRPC(ctx, ws, id)
	if err != nil {
		return res, err
	}
	res.Output = output
	return res, nil
}

// subprotocol builds the Sec-WebSocket-Protocol value of the handshake. MSMP
// carries its secret as the second token of the "minecraft-v1" subprotocol.
func (e *MSMPExecutor) subprotocol() string {
	if e.opts.Secret == "" {
		return MSMPSubprotocol
	}
	return MSMPSubprotocol + ", " + e.opts.Secret
}

// awaitRPC reads messages until the response of id arrives. Server
// notifications and answers to other requests are skipped.
func awaitRPC(ctx context.Context, ws *wsConn, id int64) (string, error) {
	for {
		if deadline, ok := ctx.Deadline(); ok {
			_ = ws.setDeadline(deadline)
		}
		opcode, payload, err := ws.readMessage()
		if err != nil {
			switch {
			case errors.Is(err, errWSClosed):
				return "", errors.New("console: msmp closed the session before answering")
			case isTimeout(err), errors.Is(err, context.DeadlineExceeded):
				return "", ErrTimeout
			case ctx.Err() != nil:
				return "", ErrTimeout
			default:
				return "", fmt.Errorf("console: read msmp response: %w", err)
			}
		}
		if opcode != wsOpText && opcode != wsOpBinary {
			continue
		}
		var resp rpcResponse
		if err := json.Unmarshal(payload, &resp); err != nil {
			continue // Not JSON: ignore whatever else the server pushed.
		}
		if resp.Method != "" && len(resp.Result) == 0 && resp.Error == nil {
			continue // A server notification, not an answer.
		}
		if !rpcIDMatches(resp.ID, id) {
			continue
		}
		if resp.Error != nil {
			return "", fmt.Errorf("console: msmp error %d: %s", resp.Error.Code, resp.Error.Message)
		}
		return msmpOutput(resp.Result), nil
	}
}

// rpcIDMatches reports whether a response id belongs to the request id. A
// server that answers without an id is accepted.
func rpcIDMatches(raw json.RawMessage, id int64) bool {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return true
	}
	var number int64
	if err := json.Unmarshal(raw, &number); err == nil {
		return number == id
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text == strconv.FormatInt(id, 10)
	}
	return false
}

// msmpOutput flattens the result of a command into console output.
func msmpOutput(result json.RawMessage) string {
	if len(result) == 0 || string(result) == "null" {
		return ""
	}
	var text string
	if err := json.Unmarshal(result, &text); err == nil {
		return text
	}
	var object map[string]any
	if err := json.Unmarshal(result, &object); err == nil {
		for _, key := range []string{"output", "message", "response", "result"} {
			if value, ok := object[key]; ok {
				if line, ok := value.(string); ok {
					return line
				}
			}
		}
	}
	var lines []any
	if err := json.Unmarshal(result, &lines); err == nil {
		parts := make([]string, 0, len(lines))
		for _, value := range lines {
			if line, ok := value.(string); ok {
				parts = append(parts, line)
			}
		}
		return strings.Join(parts, "\n")
	}
	return string(result)
}
