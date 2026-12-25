package console

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// RFC 6455 opcodes.
const (
	wsOpContinuation = 0x0
	wsOpText         = 0x1
	wsOpBinary       = 0x2
	wsOpClose        = 0x8
	wsOpPing         = 0x9
	wsOpPong         = 0xA
)

// wsGUID is the fixed key suffix of the RFC 6455 handshake.
const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

// wsMaxMessageBytes bounds one inbound message so a hostile or broken peer
// cannot make the daemon allocate without limit.
const wsMaxMessageBytes = 4 << 20

// errWSClosed reports that the peer closed the WebSocket.
var errWSClosed = errors.New("console: websocket closed by peer")

// wsConn is a minimal RFC 6455 client connection: text frames, ping/pong and
// close, which is all the MSMP control plane needs.
type wsConn struct {
	conn net.Conn
	br   *bufio.Reader
	mu   sync.Mutex
}

// dialWS upgrades an HTTP connection to a WebSocket. extra carries additional
// handshake headers, for example the MSMP subprotocol token.
func dialWS(ctx context.Context, rawURL string, extra http.Header) (*wsConn, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("console: parse websocket url %q: %w", rawURL, err)
	}
	if u.Scheme != "ws" && u.Scheme != "wss" {
		return nil, fmt.Errorf("console: unsupported websocket scheme %q", u.Scheme)
	}
	port := u.Port()
	if port == "" {
		if u.Scheme == "wss" {
			port = "443"
		} else {
			port = "80"
		}
	}
	addr := net.JoinHostPort(u.Hostname(), port)

	dialer := &net.Dialer{}
	var conn net.Conn
	if u.Scheme == "wss" {
		tlsDialer := &tls.Dialer{
			NetDialer: dialer,
			Config:    &tls.Config{ServerName: u.Hostname(), MinVersion: tls.VersionTLS12},
		}
		conn, err = tlsDialer.DialContext(ctx, "tcp", addr)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		if isTimeout(err) {
			return nil, ErrTimeout
		}
		return nil, fmt.Errorf("console: dial websocket %s: %w", addr, err)
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}

	key, err := wsKey()
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	br, err := wsHandshake(conn, u, key, extra)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	// The reader that parsed the upgrade response stays in front of the frame
	// stream: it may already hold bytes of the first frame.
	return &wsConn{conn: conn, br: br}, nil
}

// wsKey returns a fresh Sec-WebSocket-Key value.
func wsKey() (string, error) {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", fmt.Errorf("console: websocket nonce: %w", err)
	}
	return base64.StdEncoding.EncodeToString(nonce[:]), nil
}

// wsAcceptKey derives the Sec-WebSocket-Accept value of a key.
func wsAcceptKey(key string) string {
	sum := sha1.Sum([]byte(key + wsGUID))
	return base64.StdEncoding.EncodeToString(sum[:])
}

// wsHandshake writes the upgrade request, validates the 101 response and
// returns the reader that must keep reading the frame stream.
func wsHandshake(conn net.Conn, u *url.URL, key string, extra http.Header) (*bufio.Reader, error) {
	path := u.RequestURI()
	if path == "" {
		path = "/"
	}
	var req strings.Builder
	fmt.Fprintf(&req, "GET %s HTTP/1.1\r\n", path)
	fmt.Fprintf(&req, "Host: %s\r\n", u.Host)
	req.WriteString("Upgrade: websocket\r\n")
	req.WriteString("Connection: Upgrade\r\n")
	fmt.Fprintf(&req, "Sec-WebSocket-Key: %s\r\n", key)
	req.WriteString("Sec-WebSocket-Version: 13\r\n")
	for name, values := range extra {
		for _, value := range values {
			fmt.Fprintf(&req, "%s: %s\r\n", name, value)
		}
	}
	req.WriteString("\r\n")
	if _, err := io.WriteString(conn, req.String()); err != nil {
		if isTimeout(err) {
			return nil, ErrTimeout
		}
		return nil, fmt.Errorf("console: websocket handshake write: %w", err)
	}

	// The upgrade response is an ordinary HTTP response.
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		if isTimeout(err) {
			return nil, ErrTimeout
		}
		return nil, fmt.Errorf("console: websocket handshake: %w", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		return nil, fmt.Errorf("console: websocket handshake failed: %s", resp.Status)
	}
	if got := resp.Header.Get("Sec-WebSocket-Accept"); got != wsAcceptKey(key) {
		return nil, errors.New("console: websocket handshake returned a bad accept key")
	}
	return br, nil
}

// setDeadline bounds the next read or write.
func (c *wsConn) setDeadline(t time.Time) error {
	return c.conn.SetDeadline(t)
}

// close sends a close frame and closes the connection.
func (c *wsConn) close() error {
	_ = c.writeFrame(wsOpClose, nil)
	return c.conn.Close()
}

// writeText sends one masked text frame.
func (c *wsConn) writeText(payload []byte) error {
	return c.writeFrame(wsOpText, payload)
}

// writeFrame sends one masked frame; RFC 6455 requires client frames to be
// masked.
func (c *wsConn) writeFrame(opcode byte, payload []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return writeWSFrame(c.conn, opcode, payload)
}

// writeWSFrame serialises one masked frame.
func writeWSFrame(w io.Writer, opcode byte, payload []byte) error {
	head := make([]byte, 0, 14)
	head = append(head, 0x80|opcode) // FIN is always set: messages are sent whole.
	n := len(payload)
	switch {
	case n < 126:
		head = append(head, byte(0x80|n))
	case n <= 0xFFFF:
		head = append(head, 0x80|126)
		head = binary.BigEndian.AppendUint16(head, uint16(n))
	default:
		head = append(head, 0x80|127)
		head = binary.BigEndian.AppendUint64(head, uint64(n))
	}
	var mask [4]byte
	if _, err := rand.Read(mask[:]); err != nil {
		return fmt.Errorf("console: websocket mask: %w", err)
	}
	head = append(head, mask[:]...)

	masked := make([]byte, n)
	for i := range payload {
		masked[i] = payload[i] ^ mask[i%4]
	}
	if _, err := w.Write(head); err != nil {
		return err
	}
	if n == 0 {
		return nil
	}
	_, err := w.Write(masked)
	return err
}

// wsFrame is one decoded frame.
type wsFrame struct {
	fin     bool
	opcode  byte
	payload []byte
}

// readWSFrame decodes one frame from r.
func readWSFrame(r io.Reader) (wsFrame, error) {
	var head [2]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return wsFrame{}, err
	}
	frame := wsFrame{fin: head[0]&0x80 != 0, opcode: head[0] & 0x0F}
	masked := head[1]&0x80 != 0
	length := int64(head[1] & 0x7F)
	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			return frame, err
		}
		length = int64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			return frame, err
		}
		length = int64(binary.BigEndian.Uint64(ext[:]))
	}
	if length < 0 || length > wsMaxMessageBytes {
		return frame, fmt.Errorf("console: websocket frame of %d bytes exceeds the %d byte limit", length, wsMaxMessageBytes)
	}
	var mask [4]byte
	if masked {
		if _, err := io.ReadFull(r, mask[:]); err != nil {
			return frame, err
		}
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(r, payload); err != nil {
		return frame, err
	}
	if masked {
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
	}
	frame.payload = payload
	return frame, nil
}

// readMessage returns the next data message. Control frames are handled here:
// pings are answered with a pong and a close frame ends the conversation.
func (c *wsConn) readMessage() (byte, []byte, error) {
	var (
		opcode byte
		buf    []byte
	)
	for {
		frame, err := readWSFrame(c.br)
		if err != nil {
			return 0, nil, err
		}
		switch frame.opcode {
		case wsOpPing:
			if err := c.writeFrame(wsOpPong, frame.payload); err != nil {
				return 0, nil, err
			}
			continue
		case wsOpPong:
			continue
		case wsOpClose:
			_ = c.writeFrame(wsOpClose, nil)
			return 0, nil, errWSClosed
		case wsOpContinuation:
			buf = append(buf, frame.payload...)
		case wsOpText, wsOpBinary:
			opcode = frame.opcode
			buf = append(buf, frame.payload...)
		default:
			continue
		}
		if len(buf) > wsMaxMessageBytes {
			return 0, nil, errors.New("console: websocket message exceeds the size limit")
		}
		if frame.fin {
			return opcode, buf, nil
		}
	}
}
