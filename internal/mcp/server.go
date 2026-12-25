// Package mcp implements the Model Context Protocol stdio transport of
// mc-dev-serve using only the Go standard library. It exposes the same compact
// structured operations the thin CLI prints with --json.
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/smile-minecraft/mc-dev-serve/internal/cli"
)

const (
	// ProtocolVersion is the MCP revision the server answers with when the
	// client asks for one it does not know.
	ProtocolVersion = "2024-11-05"
	// ServerName is reported in serverInfo.
	ServerName = "mc-dev-serve"
	// maxMessageBytes bounds one JSON-RPC message read from stdin.
	maxMessageBytes = 8 << 20
)

// JSON-RPC 2.0 error codes used by the server.
const (
	codeParseError     = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
)

// supportedProtocolVersions are the MCP revisions the server understands. A
// client asking for one of them gets its own revision back.
var supportedProtocolVersions = map[string]bool{
	"2024-11-05": true,
	"2025-03-26": true,
	"2025-06-18": true,
}

// Options configures a stdio server.
type Options struct {
	Version string
	Ops     *cli.Ops
	In      io.Reader
	Out     io.Writer
	Err     io.Writer
}

// Server answers MCP requests read from a stdio pair. Every response is one
// newline-delimited JSON document on the output stream; diagnostics go to the
// error stream so a client never reads them as protocol traffic.
type Server struct {
	version string
	ops     *cli.Ops
	in      io.Reader
	out     io.Writer
	errOut  io.Writer

	mu sync.Mutex
}

// New builds a stdio server.
func New(opts Options) (*Server, error) {
	if opts.Ops == nil {
		return nil, errors.New("mcp: an operation layer is required")
	}
	if opts.In == nil {
		return nil, errors.New("mcp: an input reader is required")
	}
	if opts.Out == nil {
		return nil, errors.New("mcp: an output writer is required")
	}
	if opts.Err == nil {
		opts.Err = io.Discard
	}
	if opts.Version == "" {
		opts.Version = "0.0.1-dev"
	}
	return &Server{
		version: opts.Version,
		ops:     opts.Ops,
		in:      opts.In,
		out:     opts.Out,
		errOut:  opts.Err,
	}, nil
}

// rpcRequest is one inbound JSON-RPC message.
type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// rpcSuccess is one successful JSON-RPC response.
type rpcSuccess struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result"`
}

// rpcError is one JSON-RPC error object.
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// rpcFailure is one failed JSON-RPC response.
type rpcFailure struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Error   *rpcError       `json:"error"`
}

// Serve reads messages until the input stream ends or ctx is canceled.
func (s *Server) Serve(ctx context.Context) error {
	lines := make(chan string)
	readErr := make(chan error, 1)

	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(s.in)
		scanner.Buffer(make([]byte, 0, 64*1024), maxMessageBytes)
		for scanner.Scan() {
			select {
			case lines <- scanner.Text():
			case <-ctx.Done():
				readErr <- ctx.Err()
				return
			}
		}
		readErr <- scanner.Err()
	}()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case line, ok := <-lines:
			if !ok {
				if err := <-readErr; err != nil && !errors.Is(err, context.Canceled) {
					return err
				}
				return nil
			}
			if strings.TrimSpace(line) == "" {
				continue
			}
			s.handleMessage(ctx, line)
		}
	}
}

// handleMessage dispatches one JSON-RPC message.
func (s *Server) handleMessage(ctx context.Context, line string) {
	var req rpcRequest
	if err := json.Unmarshal([]byte(line), &req); err != nil {
		s.writeFailure(json.RawMessage("null"), codeParseError, "invalid JSON: "+err.Error())
		return
	}
	if strings.TrimSpace(req.Method) == "" {
		s.writeFailure(idOrNull(req.ID), codeInvalidRequest, "method is required")
		return
	}
	if len(req.ID) == 0 {
		// A notification never carries a response, not even an error.
		s.handleNotification(req.Method)
		return
	}

	switch req.Method {
	case "initialize":
		s.writeResult(req.ID, s.initializeResult(req.Params))
	case "ping":
		s.writeResult(req.ID, struct{}{})
	case "tools/list":
		s.writeResult(req.ID, toolsListResult{Tools: s.toolDefinitions()})
	case "tools/call":
		s.handleToolCall(ctx, req)
	default:
		s.writeFailure(req.ID, codeMethodNotFound, "unknown method "+req.Method)
	}
}

// handleNotification logs a notification and never answers it.
func (s *Server) handleNotification(method string) {
	switch method {
	case "notifications/initialized", "notifications/cancelled":
		return
	default:
		fmt.Fprintf(s.errOut, "mc-dev-serve mcp: ignoring notification %q\n", method)
	}
}

// initializeResult negotiates the protocol revision and reports the tools
// capability.
func (s *Server) initializeResult(params json.RawMessage) any {
	var initParams struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(params, &initParams)

	version := ProtocolVersion
	if supportedProtocolVersions[initParams.ProtocolVersion] {
		version = initParams.ProtocolVersion
	}
	return map[string]any{
		"protocolVersion": version,
		"capabilities": map[string]any{
			"tools": map[string]any{"listChanged": false},
		},
		"serverInfo": map[string]any{
			"name":    ServerName,
			"version": s.version,
		},
	}
}

// handleToolCall runs one tool and answers with its compact structured result.
func (s *Server) handleToolCall(ctx context.Context, req rpcRequest) {
	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &params); err != nil {
			s.writeFailure(req.ID, codeInvalidParams, "invalid params: "+err.Error())
			return
		}
	}
	if strings.TrimSpace(params.Name) == "" {
		s.writeFailure(req.ID, codeInvalidParams, "tool name is required")
		return
	}

	result, err := s.callTool(ctx, params.Name, params.Arguments)
	if err != nil {
		var paramErr *paramError
		if errors.As(err, &paramErr) {
			s.writeFailure(req.ID, codeInvalidParams, paramErr.Error())
			return
		}
		// A tool that fails at runtime reports the failure inside the result,
		// so the caller can hand the message back to the model.
		s.writeResult(req.ID, callToolResult{
			Content: []textContent{{Type: "text", Text: err.Error()}},
			IsError: true,
		})
		return
	}

	payload, err := json.Marshal(result)
	if err != nil {
		s.writeFailure(req.ID, codeInvalidParams, "encode tool result: "+err.Error())
		return
	}
	s.writeResult(req.ID, callToolResult{
		Content:           []textContent{{Type: "text", Text: string(payload)}},
		StructuredContent: result,
	})
}

// writeResult writes one successful response line.
func (s *Server) writeResult(id json.RawMessage, result any) {
	s.write(rpcSuccess{JSONRPC: "2.0", ID: idOrNull(id), Result: result})
}

// writeFailure writes one error response line.
func (s *Server) writeFailure(id json.RawMessage, code int, message string) {
	s.write(rpcFailure{JSONRPC: "2.0", ID: idOrNull(id), Error: &rpcError{Code: code, Message: message}})
}

// write emits one newline-delimited JSON message on the output stream.
func (s *Server) write(message any) {
	data, err := json.Marshal(message)
	if err != nil {
		fmt.Fprintf(s.errOut, "mc-dev-serve mcp: encode response: %v\n", err)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.out.Write(append(data, '\n')); err != nil {
		fmt.Fprintf(s.errOut, "mc-dev-serve mcp: write response: %v\n", err)
	}
}

// idOrNull keeps a missing id explicit in a response.
func idOrNull(id json.RawMessage) json.RawMessage {
	if len(id) == 0 {
		return json.RawMessage("null")
	}
	return id
}
