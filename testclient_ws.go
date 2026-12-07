package gofast

import (
	"bufio"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// TestWebSocketOptions configura o handshake do cliente WebSocket de teste.
type TestWebSocketOptions struct {
	// Headers adicionais enviados no handshake (ex: Authorization).
	Headers http.Header
	// Subprotocols oferecidos pelo cliente, em ordem de preferência.
	Subprotocols []string
	// DialTimeout padrão é 5 segundos.
	DialTimeout time.Duration
}

// TestWebSocketConn é um cliente WebSocket para testes de integração. Ele fala
// o protocolo diretamente sobre a conexão de loopback, mascarando os frames
// como um cliente real.
type TestWebSocketConn struct {
	conn           net.Conn
	reader         *bufio.Reader
	resp           *http.Response
	subprotocol    string
	writeMu        sync.Mutex
	readMu         sync.Mutex
	closeOnce      sync.Once
	closeMu        sync.Mutex
	closeSent      bool
	maxMessageSize int64
}

// WebSocket abre uma conexão WebSocket contra o servidor de teste.
func (c *TestClient) WebSocket(path string, opts ...TestWebSocketOptions) (*TestWebSocketConn, error) {
	if c == nil || c.server == nil {
		return nil, errors.New("testclient: closed")
	}
	var cfg TestWebSocketOptions
	if len(opts) > 0 {
		cfg = opts[0]
	}
	req, err := c.NewRequest(http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	timeout := cfg.DialTimeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	conn, err := net.DialTimeout("tcp", req.URL.Host, timeout)
	if err != nil {
		return nil, fmt.Errorf("testclient: websocket dial: %w", err)
	}
	// Limita o handshake para que um servidor que aceita a conexão mas não
	// responde não bloqueie o teste indefinidamente.
	if err := conn.SetDeadline(time.Now().Add(timeout)); err != nil {
		conn.Close()
		return nil, err
	}

	keyBytes := make([]byte, 16)
	if _, err := rand.Read(keyBytes); err != nil {
		conn.Close()
		return nil, err
	}
	key := base64.StdEncoding.EncodeToString(keyBytes)

	var handshake strings.Builder
	fmt.Fprintf(&handshake, "GET %s HTTP/1.1\r\nHost: %s\r\n", req.URL.RequestURI(), req.URL.Host)
	handshake.WriteString("Upgrade: websocket\r\nConnection: Upgrade\r\n")
	fmt.Fprintf(&handshake, "Sec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n", key)
	if len(cfg.Subprotocols) > 0 {
		fmt.Fprintf(&handshake, "Sec-WebSocket-Protocol: %s\r\n", strings.Join(cfg.Subprotocols, ", "))
	}
	for name, values := range cfg.Headers {
		for _, value := range values {
			fmt.Fprintf(&handshake, "%s: %s\r\n", name, value)
		}
	}
	handshake.WriteString("\r\n")

	if _, err := conn.Write([]byte(handshake.String())); err != nil {
		conn.Close()
		return nil, fmt.Errorf("testclient: websocket handshake: %w", err)
	}

	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, req)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("testclient: websocket response: %w", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		resp.Body.Close()
		conn.Close()
		return nil, fmt.Errorf("testclient: websocket upgrade failed with status %d", resp.StatusCode)
	}
	if got, want := resp.Header.Get("Sec-WebSocket-Accept"), computeWebSocketAccept(key); got != want {
		resp.Body.Close()
		conn.Close()
		return nil, errors.New("testclient: invalid Sec-WebSocket-Accept")
	}
	_ = conn.SetDeadline(time.Time{})

	return &TestWebSocketConn{
		conn:           conn,
		reader:         reader,
		resp:           resp,
		subprotocol:    resp.Header.Get("Sec-WebSocket-Protocol"),
		maxMessageSize: 1 << 20,
	}, nil
}

// Response retorna a resposta HTTP do handshake (status 101).
func (c *TestWebSocketConn) Response() *http.Response { return c.resp }

// Subprotocol retorna o subprotocolo negociado, ou "" quando nenhum.
func (c *TestWebSocketConn) Subprotocol() string { return c.subprotocol }

// WriteMessage envia uma mensagem WebSocket mascarada.
func (c *TestWebSocketConn) WriteMessage(messageType int, data []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.writeFrameLocked(true, messageType, data)
}

// WriteText envia uma mensagem de texto.
func (c *TestWebSocketConn) WriteText(text string) error {
	return c.WriteMessage(1, []byte(text))
}

// WriteBinary envia uma mensagem binária.
func (c *TestWebSocketConn) WriteBinary(data []byte) error {
	return c.WriteMessage(2, data)
}

// WriteJSON serializa v como JSON e envia como mensagem de texto.
func (c *TestWebSocketConn) WriteJSON(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.WriteMessage(1, data)
}

// ReadMessage lê uma mensagem completa, remontando frames fragmentados e
// respondendo a ping com pong.
func (c *TestWebSocketConn) ReadMessage() (int, []byte, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()

	var (
		messageType int
		message     []byte
		fragmented  bool
	)
	for {
		fin, opcode, data, err := c.readRawFrame()
		if err != nil {
			return 0, nil, err
		}
		switch opcode {
		case 8:
			_ = c.sendClosePayload(data)
			return 8, data, parseWebSocketClose(data)
		case 9:
			if err := c.writeFrame(10, data); err != nil {
				return 0, nil, err
			}
			continue
		case 10:
			continue
		case 0:
			if !fragmented {
				return 0, nil, errors.New("testclient: unexpected websocket continuation frame")
			}
			message = append(message, data...)
			if c.maxMessageSize > 0 && int64(len(message)) > c.maxMessageSize {
				return 0, nil, errors.New("testclient: websocket message exceeds limit")
			}
			if fin {
				return messageType, message, nil
			}
		case 1, 2:
			if fragmented {
				return 0, nil, errors.New("testclient: new data frame during fragmented message")
			}
			if fin {
				return opcode, data, nil
			}
			fragmented = true
			messageType = opcode
			message = append(message[:0], data...)
			if c.maxMessageSize > 0 && int64(len(message)) > c.maxMessageSize {
				return 0, nil, errors.New("testclient: websocket message exceeds limit")
			}
		default:
			return 0, nil, fmt.Errorf("testclient: unsupported websocket opcode %d", opcode)
		}
	}
}

// ReadText lê uma mensagem de texto.
func (c *TestWebSocketConn) ReadText() (string, error) {
	_, data, err := c.ReadMessage()
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// ReadBinary lê uma mensagem binária.
func (c *TestWebSocketConn) ReadBinary() ([]byte, error) {
	_, data, err := c.ReadMessage()
	if err != nil {
		return nil, err
	}
	return data, nil
}

// ReadJSON lê uma mensagem de texto e a decodifica como JSON.
func (c *TestWebSocketConn) ReadJSON(v any) error {
	_, data, err := c.ReadMessage()
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

// Close envia um close normal (1000) e encerra a conexão.
func (c *TestWebSocketConn) Close() error {
	return c.CloseWithCode(1000, "")
}

// CloseWithCode envia um close com código/motivo e encerra a conexão.
func (c *TestWebSocketConn) CloseWithCode(code int, reason string) error {
	if c == nil || c.conn == nil {
		return nil
	}
	var err error
	c.closeOnce.Do(func() {
		if code == 0 {
			code = 1000
		}
		payload := make([]byte, 2+len(reason))
		binary.BigEndian.PutUint16(payload[:2], uint16(code))
		copy(payload[2:], reason)
		_ = c.sendClosePayload(payload)
		err = c.conn.Close()
	})
	return err
}

// SetDeadline define o prazo para leitura e escrita.
func (c *TestWebSocketConn) SetDeadline(t time.Time) error { return c.conn.SetDeadline(t) }

// SetReadDeadline define o prazo para leitura.
func (c *TestWebSocketConn) SetReadDeadline(t time.Time) error { return c.conn.SetReadDeadline(t) }

// SetWriteDeadline define o prazo para escrita.
func (c *TestWebSocketConn) SetWriteDeadline(t time.Time) error { return c.conn.SetWriteDeadline(t) }

func (c *TestWebSocketConn) sendClosePayload(payload []byte) error {
	c.closeMu.Lock()
	if c.closeSent {
		c.closeMu.Unlock()
		return nil
	}
	c.closeSent = true
	c.closeMu.Unlock()
	return c.writeFrame(8, payload)
}

func (c *TestWebSocketConn) writeFrame(opcode int, data []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.writeFrameLocked(true, opcode, data)
}

func (c *TestWebSocketConn) writeFrameLocked(fin bool, opcode int, data []byte) error {
	var header [14]byte
	header[0] = byte(opcode)
	if fin {
		header[0] |= 0x80
	}
	headerLen := 2
	switch length := len(data); {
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
	var mask [4]byte
	if _, err := rand.Read(mask[:]); err != nil {
		return err
	}
	copy(header[headerLen:headerLen+4], mask[:])
	frame := make([]byte, 0, headerLen+4+len(data))
	frame = append(frame, header[:headerLen+4]...)
	for i, b := range data {
		frame = append(frame, b^mask[i%4])
	}
	_, err := c.conn.Write(frame)
	return err
}

func (c *TestWebSocketConn) readRawFrame() (fin bool, opcode int, data []byte, err error) {
	var header [2]byte
	if _, err := io.ReadFull(c.reader, header[:]); err != nil {
		return false, 0, nil, err
	}
	fin = header[0]&0x80 != 0
	opcode = int(header[0] & 0x0f)
	masked := header[1]&0x80 != 0
	length := uint64(header[1] & 0x7f)
	if length == 126 {
		var ext [2]byte
		if _, err := io.ReadFull(c.reader, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	} else if length == 127 {
		var ext [8]byte
		if _, err := io.ReadFull(c.reader, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
	}
	if c.maxMessageSize > 0 && length > uint64(c.maxMessageSize) {
		return false, 0, nil, errors.New("testclient: websocket message exceeds limit")
	}
	var mask [4]byte
	if masked {
		if _, err := io.ReadFull(c.reader, mask[:]); err != nil {
			return false, 0, nil, err
		}
	}
	data = make([]byte, int(length))
	if length > 0 {
		if _, err := io.ReadFull(c.reader, data); err != nil {
			return false, 0, nil, err
		}
	}
	if masked {
		for i := range data {
			data[i] ^= mask[i%4]
		}
	}
	return fin, opcode, data, nil
}
