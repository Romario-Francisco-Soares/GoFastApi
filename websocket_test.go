package gofast

import (
	"bufio"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

type wsTestClient struct {
	conn   net.Conn
	reader *bufio.Reader
	resp   *http.Response
}

func dialWebSocketTestClient(t *testing.T, serverURL string, protocols []string) *wsTestClient {
	t.Helper()
	u, err := url.Parse(serverURL)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("tcp", u.Host)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))

	key := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef"))
	var request strings.Builder
	fmt.Fprintf(&request,
		"GET /ws HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"+
			"Sec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n",
		u.Host, key)
	if len(protocols) > 0 {
		fmt.Fprintf(&request, "Sec-WebSocket-Protocol: %s\r\n", strings.Join(protocols, ", "))
	}
	request.WriteString("\r\n")
	if _, err := conn.Write([]byte(request.String())); err != nil {
		t.Fatal(err)
	}

	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, &http.Request{Method: http.MethodGet})
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("status=%d, want 101", resp.StatusCode)
	}
	return &wsTestClient{conn: conn, reader: reader, resp: resp}
}

func (c *wsTestClient) writeFrame(t *testing.T, fin bool, opcode int, payload []byte) {
	t.Helper()
	var header [14]byte
	header[0] = byte(opcode)
	if fin {
		header[0] |= 0x80
	}
	headerLen := 2
	switch length := len(payload); {
	case length < 126:
		header[1] = 0x80 | byte(length)
	case length <= 0xffff:
		header[1] = 0x80 | 126
		binary.BigEndian.PutUint16(header[2:4], uint16(length))
		headerLen = 4
	default:
		header[1] = 0x80 | 127
		binary.BigEndian.PutUint64(header[2:10], uint64(length))
		headerLen = 10
	}
	mask := [4]byte{0x11, 0x22, 0x33, 0x44}
	copy(header[headerLen:headerLen+4], mask[:])
	frame := make([]byte, 0, headerLen+4+len(payload))
	frame = append(frame, header[:headerLen+4]...)
	for i, b := range payload {
		frame = append(frame, b^mask[i%4])
	}
	if _, err := c.conn.Write(frame); err != nil {
		t.Fatal(err)
	}
}

func (c *wsTestClient) readFrame(t *testing.T) (fin bool, opcode int, payload []byte) {
	t.Helper()
	var header [2]byte
	if _, err := io.ReadFull(c.reader, header[:]); err != nil {
		t.Fatalf("read frame header: %v", err)
	}
	fin = header[0]&0x80 != 0
	opcode = int(header[0] & 0x0f)
	masked := header[1]&0x80 != 0
	length := uint64(header[1] & 0x7f)
	if length == 126 {
		var ext [2]byte
		if _, err := io.ReadFull(c.reader, ext[:]); err != nil {
			t.Fatalf("read extended length: %v", err)
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	} else if length == 127 {
		var ext [8]byte
		if _, err := io.ReadFull(c.reader, ext[:]); err != nil {
			t.Fatalf("read extended length: %v", err)
		}
		length = binary.BigEndian.Uint64(ext[:])
	}
	var mask [4]byte
	if masked {
		if _, err := io.ReadFull(c.reader, mask[:]); err != nil {
			t.Fatalf("read mask: %v", err)
		}
	}
	payload = make([]byte, int(length))
	if length > 0 {
		if _, err := io.ReadFull(c.reader, payload); err != nil {
			t.Fatalf("read payload: %v", err)
		}
	}
	if masked {
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
	}
	return fin, opcode, payload
}

func TestWebSocketFragmentedMessageReassembly(t *testing.T) {
	app := New()
	app.WebSocket("/ws", func(conn *WebSocketConn) error {
		message, err := conn.ReadText()
		if err != nil {
			return err
		}
		return conn.WriteText("echo:" + message)
	})
	srv := httptest.NewServer(app.Handler())
	defer srv.Close()

	client := dialWebSocketTestClient(t, srv.URL, nil)
	client.writeFrame(t, false, 1, []byte("hel"))
	client.writeFrame(t, false, 0, []byte("lo "))
	client.writeFrame(t, true, 0, []byte("world"))

	fin, opcode, payload := client.readFrame(t)
	if !fin || opcode != 1 {
		t.Fatalf("frame inesperado: fin=%v opcode=%d", fin, opcode)
	}
	if string(payload) != "echo:hello world" {
		t.Fatalf("payload=%q", payload)
	}
}

func TestWebSocketSubprotocolNegotiation(t *testing.T) {
	app := New()
	app.WebSocket("/ws", func(conn *WebSocketConn) error {
		return conn.WriteText(conn.Subprotocol())
	}, WebSocketOptions{Subprotocols: []string{"superchat", "chat"}})
	srv := httptest.NewServer(app.Handler())
	defer srv.Close()

	client := dialWebSocketTestClient(t, srv.URL, []string{"chat", "superchat"})
	if got := client.resp.Header.Get("Sec-WebSocket-Protocol"); got != "superchat" {
		t.Fatalf("subprotocolo negociado=%q, want superchat", got)
	}
	_, opcode, payload := client.readFrame(t)
	if opcode != 1 || string(payload) != "superchat" {
		t.Fatalf("frame inesperado: opcode=%d payload=%q", opcode, payload)
	}
}

func TestWebSocketPingDuringFragmentedMessage(t *testing.T) {
	app := New()
	app.WebSocket("/ws", func(conn *WebSocketConn) error {
		message, err := conn.ReadText()
		if err != nil {
			return err
		}
		return conn.WriteText(message)
	})
	srv := httptest.NewServer(app.Handler())
	defer srv.Close()

	client := dialWebSocketTestClient(t, srv.URL, nil)
	client.writeFrame(t, false, 1, []byte("a"))
	client.writeFrame(t, true, 9, []byte("ping"))
	client.writeFrame(t, true, 0, []byte("b"))

	_, opcode, payload := client.readFrame(t)
	if opcode != 10 || string(payload) != "ping" {
		t.Fatalf("pong inesperado: opcode=%d payload=%q", opcode, payload)
	}
	_, opcode, payload = client.readFrame(t)
	if opcode != 1 || string(payload) != "ab" {
		t.Fatalf("mensagem inesperada: opcode=%d payload=%q", opcode, payload)
	}
}

func TestWebSocketCloseReturnsDisconnect(t *testing.T) {
	done := make(chan error, 1)
	app := New()
	app.WebSocket("/ws", func(conn *WebSocketConn) error {
		_, err := conn.ReadText()
		done <- err
		return nil
	})
	srv := httptest.NewServer(app.Handler())
	defer srv.Close()

	client := dialWebSocketTestClient(t, srv.URL, nil)
	client.writeFrame(t, true, 8, []byte{0x03, 0xe9, 'b', 'y', 'e'}) // 1001, "bye"

	_, opcode, payload := client.readFrame(t)
	if opcode != 8 || len(payload) < 2 || binary.BigEndian.Uint16(payload[:2]) != 1001 {
		t.Fatalf("echo de close inesperado: opcode=%d payload=%v", opcode, payload)
	}

	select {
	case err := <-done:
		if !errors.Is(err, io.EOF) {
			t.Fatalf("erro=%v deveria satisfazer io.EOF", err)
		}
		var disconnect *WebSocketDisconnect
		if !errors.As(err, &disconnect) {
			t.Fatalf("erro=%T, want *WebSocketDisconnect", err)
		}
		if disconnect.Code != 1001 || disconnect.Reason != "bye" {
			t.Fatalf("disconnect=%+v", disconnect)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("handler não recebeu a desconexão")
	}
}
