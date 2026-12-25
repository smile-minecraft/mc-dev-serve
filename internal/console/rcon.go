package console

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"time"
)

// Source RCON packet types.
const (
	// rconTypeResponse is the SERVERDATA_RESPONSE_VALUE packet.
	rconTypeResponse = 0
	// rconTypeCommand is the SERVERDATA_EXECCOMMAND packet.
	rconTypeCommand = 2
	// rconTypeAuthResponse is the SERVERDATA_AUTH_RESPONSE packet.
	rconTypeAuthResponse = 2
	// rconTypeAuth is the SERVERDATA_AUTH packet.
	rconTypeAuth = 3

	// rconMaxPacketBytes bounds one RCON packet; the protocol caps a whole
	// packet at 4096 bytes, which leaves 4090 bytes of id, type and body.
	rconMaxPacketBytes = 4096
	// rconHeaderBytes is the little-endian length, id and type prefix.
	rconHeaderBytes = 4 + 4 + 4
	// rconTrailerBytes is the two null bytes that close every packet.
	rconTrailerBytes = 2
)

// DefaultRCONIdleWindow is how long the client waits for another response
// packet before it treats a multi-packet reply as complete.
const DefaultRCONIdleWindow = 100 * time.Millisecond

// RCONOptions configures the Source RCON backend.
type RCONOptions struct {
	// Addr is the host:port of the RCON listener; required.
	Addr string
	// Password is the RCON password from server.properties.
	Password string
	// Timeout bounds dialing and every command without its own timeout.
	Timeout time.Duration
	// IdleWindow is how long the client waits for another response packet.
	IdleWindow time.Duration
}

// RCONExecutor speaks the Source RCON protocol implemented by every JVM core.
type RCONExecutor struct {
	opts RCONOptions
	seq  atomic.Int32
}

// NewRCONExecutor builds the RCON backend.
func NewRCONExecutor(opts RCONOptions) (*RCONExecutor, error) {
	if strings.TrimSpace(opts.Addr) == "" {
		return nil, errors.New("console: rcon address is required")
	}
	if opts.IdleWindow <= 0 {
		opts.IdleWindow = DefaultRCONIdleWindow
	}
	return &RCONExecutor{opts: opts}, nil
}

// rconPacket is one decoded RCON packet.
type rconPacket struct {
	ID   int32
	Type int32
	Body string
}

// encodeRCONPacket serialises a packet: a little-endian length, id and type
// followed by the body and two null bytes.
func encodeRCONPacket(p rconPacket) []byte {
	body := []byte(p.Body)
	length := int32(4 + 4 + len(body) + rconTrailerBytes)
	buf := make([]byte, 0, 4+length)
	buf = binary.LittleEndian.AppendUint32(buf, uint32(length))
	buf = binary.LittleEndian.AppendUint32(buf, uint32(p.ID))
	buf = binary.LittleEndian.AppendUint32(buf, uint32(p.Type))
	buf = append(buf, body...)
	buf = append(buf, 0, 0)
	return buf
}

// readRCONPacket decodes one packet from r.
func readRCONPacket(r io.Reader) (rconPacket, error) {
	var sizeBuf [4]byte
	if _, err := io.ReadFull(r, sizeBuf[:]); err != nil {
		return rconPacket{}, err
	}
	length := int32(binary.LittleEndian.Uint32(sizeBuf[:]))
	if length < 4+4+rconTrailerBytes || int(length) > rconMaxPacketBytes {
		return rconPacket{}, fmt.Errorf("console: invalid rcon packet length %d", length)
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(r, payload); err != nil {
		return rconPacket{}, err
	}
	return rconPacket{
		ID:   int32(binary.LittleEndian.Uint32(payload[0:4])),
		Type: int32(binary.LittleEndian.Uint32(payload[4:8])),
		Body: string(bytes.TrimRight(payload[8:], "\x00")),
	}, nil
}

// nextID returns the id of the next request. The id is positive so it never
// collides with the -1 a failed authentication answers with.
func (e *RCONExecutor) nextID() int32 {
	return e.seq.Add(1)
}

// Exec authenticates, sends one console command and returns its response.
func (e *RCONExecutor) Exec(ctx context.Context, req ExecRequest) (res ExecResult, err error) {
	cmd := NormalizeCommand(req.Command)
	res = ExecResult{Transport: string(TransportRcon), Command: cmd}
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

	conn, err := e.dial(ctx, timeout)
	if err != nil {
		return res, fmt.Errorf("console: rcon dial %s: %w", e.opts.Addr, err)
	}
	defer func() { _ = conn.Close() }()

	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return res, fmt.Errorf("console: rcon deadline: %w", err)
		}
	}
	if err := rconAuthenticate(conn, e.nextID(), e.opts.Password); err != nil {
		return res, err
	}
	output, err := rconCommand(conn, e.nextID(), cmd, e.opts.IdleWindow)
	if err != nil {
		return res, err
	}
	res.Output = output
	return res, nil
}

// dial connects to the RCON listener within the timeout of the request.
func (e *RCONExecutor) dial(ctx context.Context, timeout time.Duration) (net.Conn, error) {
	dialer := &net.Dialer{Timeout: timeout}
	conn, err := dialer.DialContext(ctx, "tcp", e.opts.Addr)
	if err != nil {
		if isTimeout(err) {
			return nil, ErrTimeout
		}
		return nil, err
	}
	return conn, nil
}

// rconAuthenticate performs the SERVERDATA_AUTH exchange. Servers answer with
// an empty response-value packet first, so packets are skipped until the auth
// response arrives.
func rconAuthenticate(conn net.Conn, id int32, password string) error {
	if _, err := conn.Write(encodeRCONPacket(rconPacket{ID: id, Type: rconTypeAuth, Body: password})); err != nil {
		if isTimeout(err) {
			return ErrTimeout
		}
		return fmt.Errorf("console: rcon send auth: %w", err)
	}
	for {
		pkt, err := readRCONPacket(conn)
		if err != nil {
			if isTimeout(err) {
				return ErrTimeout
			}
			return fmt.Errorf("console: rcon read auth: %w", err)
		}
		if pkt.Type != rconTypeAuthResponse {
			continue
		}
		if pkt.ID != id {
			return ErrAuthFailed
		}
		return nil
	}
}

// rconCommand sends one command and collects its response packets. A server
// answers a command with one or more response-value packets; the reply ends at
// an empty packet, or when the idle window closes after the first payload.
func rconCommand(conn net.Conn, id int32, command string, idle time.Duration) (string, error) {
	if _, err := conn.Write(encodeRCONPacket(rconPacket{ID: id, Type: rconTypeCommand, Body: command})); err != nil {
		if isTimeout(err) {
			return "", ErrTimeout
		}
		return "", fmt.Errorf("console: rcon send command: %w", err)
	}

	var out strings.Builder
	for {
		if out.Len() > 0 {
			// The request deadline still bounds the whole exchange; the idle
			// window only shortens the wait for another packet.
			if err := conn.SetReadDeadline(time.Now().Add(idle)); err != nil {
				return out.String(), nil
			}
		}
		pkt, err := readRCONPacket(conn)
		if err != nil {
			if out.Len() > 0 {
				return out.String(), nil
			}
			if isTimeout(err) {
				return "", ErrTimeout
			}
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return "", errors.New("console: rcon connection closed before a response arrived")
			}
			return "", fmt.Errorf("console: rcon read response: %w", err)
		}
		if pkt.Type != rconTypeResponse || pkt.ID != id {
			continue
		}
		if pkt.Body == "" {
			break
		}
		out.WriteString(pkt.Body)
	}
	return out.String(), nil
}
