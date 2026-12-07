package gofast

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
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

// WebSocketConn representa uma conexão WebSocket.
type WebSocketConn struct {
	conn           net.Conn
	rw             *bufio.ReadWriter
	readMu         sync.Mutex
	writeMu        sync.Mutex
	closeMu        sync.Mutex
	closed         bool
	closeSent      bool
	subprotocol    string
	maxMessageSize int64
}

// WebSocketDisconnect representa um erro de desconexão WebSocket. Ele também
// satisfaz errors.Is(err, io.EOF) para facilitar loops de leitura existentes.
type WebSocketDisconnect struct {
	Code   int
	Reason string
}

func (e *WebSocketDisconnect) Error() string {
	return fmt.Sprintf("websocket disconnect: code=%d reason=%s", e.Code, e.Reason)
}

// Unwrap permite tratar a desconexão como fim de stream.
func (e *WebSocketDisconnect) Unwrap() error { return io.EOF }

// WebSocketHandler é o tipo de handler para rotas WebSocket.
type WebSocketHandler func(conn *WebSocketConn) error

// ErrWebSocketOriginRejected indica que o cabeçalho Origin da requisição não
// foi aceito pela política de origem configurada.
var ErrWebSocketOriginRejected = errors.New("websocket origin rejected")

// WebSocketOptions configura o upgrade de uma conexão WebSocket.
type WebSocketOptions struct {
	// CheckOrigin valida a origem da requisição antes do upgrade. Quando nil,
	// aplica SameOriginWebSocketCheck (same-origin ou sem cabeçalho Origin).
	CheckOrigin func(*http.Request) bool
	// ReadLimit define o tamanho máximo de uma mensagem recebida, em bytes.
	// Zero usa o padrão de 1 MiB.
	ReadLimit int64
	// Subprotocols lista os subprotocolos aceitos pelo servidor, em ordem de
	// preferência. O primeiro também oferecido pelo cliente é negociado.
	Subprotocols []string
}

// SameOriginWebSocketCheck é a política de origem padrão: aceita clientes que
// não enviam Origin (CLI, testes, integrações servidor-a-servidor) e aceita
// navegadores apenas quando o Origin corresponde ao Host da requisição.
// Isso impede Cross-Site WebSocket Hijacking a partir de outra origem.
func SameOriginWebSocketCheck(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		// Cliente não-browser não envia Origin; o navegador sempre envia.
		return true
	}
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Host == "" {
		return false
	}
	return strings.EqualFold(parsed.Host, r.Host)
}

// AllowAllWebSocketOrigins desabilita a validação de origem. Use apenas quando
// a autenticação do WebSocket não depende de cookies/credenciais implícitas.
func AllowAllWebSocketOrigins(*http.Request) bool { return true }

// UpgradeWebSocket atualiza uma conexão HTTP para WebSocket usando a política
// de origem padrão (same-origin).
func UpgradeWebSocket(w http.ResponseWriter, r *http.Request) (*WebSocketConn, error) {
	return UpgradeWebSocketWithOptions(w, r, WebSocketOptions{})
}

// UpgradeWebSocketWithOptions atualiza uma conexão HTTP para WebSocket.
func UpgradeWebSocketWithOptions(w http.ResponseWriter, r *http.Request, opts WebSocketOptions) (*WebSocketConn, error) {
	checkOrigin := opts.CheckOrigin
	if checkOrigin == nil {
		checkOrigin = SameOriginWebSocketCheck
	}
	if !checkOrigin(r) {
		return nil, ErrWebSocketOriginRejected
	}
	// Verificar se é upgrade de WebSocket
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		return nil, errors.New("not a websocket request")
	}
	if r.Method != http.MethodGet {
		return nil, errors.New("websocket upgrade requires GET")
	}
	if !strings.Contains(strings.ToLower(r.Header.Get("Connection")), "upgrade") {
		return nil, errors.New("not an upgrade request")
	}
	if r.Header.Get("Sec-WebSocket-Version") != "13" {
		return nil, errors.New("unsupported WebSocket version")
	}
	key := r.Header.Get("Sec-WebSocket-Key")
	decodedKey, err := base64.StdEncoding.DecodeString(key)
	if err != nil || len(decodedKey) != 16 {
		return nil, errors.New("invalid Sec-WebSocket-Key header")
	}

	// Hijack a conexão
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		return nil, errors.New("http.Hijacker not supported")
	}

	conn, buf, err := hijacker.Hijack()
	if err != nil {
		return nil, fmt.Errorf("failed to hijack connection: %w", err)
	}

	// Enviar resposta de upgrade WebSocket
	acceptKey := computeWebSocketAccept(r.Header.Get("Sec-WebSocket-Key"))
	subprotocol := selectWebSocketSubprotocol(r.Header.Values("Sec-WebSocket-Protocol"), opts.Subprotocols)
	var response strings.Builder
	response.WriteString("HTTP/1.1 101 Switching Protocols\r\n")
	response.WriteString("Upgrade: websocket\r\n")
	response.WriteString("Connection: Upgrade\r\n")
	response.WriteString("Sec-WebSocket-Accept: ")
	response.WriteString(acceptKey)
	response.WriteString("\r\n")
	if subprotocol != "" {
		response.WriteString("Sec-WebSocket-Protocol: ")
		response.WriteString(subprotocol)
		response.WriteString("\r\n")
	}
	response.WriteString("\r\n")

	if _, err := buf.WriteString(response.String()); err != nil {
		conn.Close()
		return nil, fmt.Errorf("failed to write upgrade response: %w", err)
	}
	if err := buf.Flush(); err != nil {
		conn.Close()
		return nil, fmt.Errorf("failed to flush upgrade response: %w", err)
	}

	readLimit := opts.ReadLimit
	if readLimit <= 0 {
		readLimit = 1 << 20
	}
	return &WebSocketConn{
		conn:           conn,
		rw:             bufio.NewReadWriter(bufio.NewReader(conn), bufio.NewWriter(conn)),
		subprotocol:    subprotocol,
		maxMessageSize: readLimit,
	}, nil
}

// selectWebSocketSubprotocol escolhe o primeiro subprotocolo do servidor que
// também foi oferecido pelo cliente.
func selectWebSocketSubprotocol(clientHeaders, supported []string) string {
	if len(supported) == 0 {
		return ""
	}
	offered := make(map[string]bool)
	for _, header := range clientHeaders {
		for _, item := range strings.Split(header, ",") {
			item = strings.TrimSpace(item)
			if item != "" {
				offered[item] = true
			}
		}
	}
	for _, item := range supported {
		if offered[item] {
			return item
		}
	}
	return ""
}

// computeWebSocketAccept calcula a chave de aceitação WebSocket.
func computeWebSocketAccept(key string) string {
	const magicGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	h := sha1.Sum([]byte(key + magicGUID))
	return base64.StdEncoding.EncodeToString(h[:])
}

// ReadMessage lê uma mensagem WebSocket.
func (c *WebSocketConn) ReadMessage() (messageType int, data []byte, err error) {
	return c.readFrame()
}

// WriteMessage escreve uma mensagem WebSocket.
func (c *WebSocketConn) WriteMessage(messageType int, data []byte) error {
	return c.writeFrame(messageType, data)
}

// ReadJSON lê uma mensagem JSON do WebSocket.
func (c *WebSocketConn) ReadJSON(v any) error {
	_, data, err := c.ReadMessage()
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

// WriteJSON escreve uma mensagem JSON no WebSocket.
func (c *WebSocketConn) WriteJSON(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.WriteMessage(1, data) // 1 = text frame
}

// ReadText lê uma mensagem de texto.
func (c *WebSocketConn) ReadText() (string, error) {
	_, data, err := c.ReadMessage()
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// WriteText escreve uma mensagem de texto.
func (c *WebSocketConn) WriteText(text string) error {
	return c.WriteMessage(1, []byte(text))
}

// ReadBinary lê uma mensagem binária.
func (c *WebSocketConn) ReadBinary() ([]byte, error) {
	_, data, err := c.ReadMessage()
	if err != nil {
		return nil, err
	}
	return data, nil
}

// WriteBinary escreve uma mensagem binária.
func (c *WebSocketConn) WriteBinary(data []byte) error {
	return c.WriteMessage(2, data) // 2 = binary frame
}

// Subprotocol retorna o subprotocolo negociado, ou "" quando nenhum.
func (c *WebSocketConn) Subprotocol() string { return c.subprotocol }

// Close fecha a conexão WebSocket.
func (c *WebSocketConn) Close() error {
	c.closeMu.Lock()
	if c.closed {
		c.closeMu.Unlock()
		return nil
	}
	c.closed = true
	c.closeMu.Unlock()
	_ = c.sendClose(1000, "")
	return c.conn.Close()
}

func (c *WebSocketConn) sendClose(code int, reason string) error {
	if code == 0 {
		code = 1000
	}
	payload := make([]byte, 2+len(reason))
	binary.BigEndian.PutUint16(payload[:2], uint16(code))
	copy(payload[2:], reason)
	return c.sendClosePayload(payload)
}

func (c *WebSocketConn) sendClosePayload(payload []byte) error {
	c.closeMu.Lock()
	if c.closeSent {
		c.closeMu.Unlock()
		return nil
	}
	c.closeSent = true
	c.closeMu.Unlock()
	return c.writeFrame(8, payload)
}

// SetReadLimit configura o tamanho máximo aceito para uma mensagem.
func (c *WebSocketConn) SetReadLimit(maxBytes int64) {
	if maxBytes > 0 {
		c.maxMessageSize = maxBytes
	}
}

// SetDeadline define o prazo para leitura/escrita.
func (c *WebSocketConn) SetDeadline(t time.Time) error {
	return c.conn.SetDeadline(t)
}

// SetReadDeadline define o prazo para leitura.
func (c *WebSocketConn) SetReadDeadline(t time.Time) error {
	return c.conn.SetReadDeadline(t)
}

// SetWriteDeadline define o prazo para escrita.
func (c *WebSocketConn) SetWriteDeadline(t time.Time) error {
	return c.conn.SetWriteDeadline(t)
}

// readFrame lê uma mensagem completa, remontando frames de continuação e
// respondendo a ping/pong e close.
func (c *WebSocketConn) readFrame() (int, []byte, error) {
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
			disconnect := parseWebSocketClose(data)
			_ = c.sendClosePayload(data)
			return 8, data, disconnect
		case 9:
			if err := c.writeFrame(10, data); err != nil {
				return 0, nil, err
			}
			continue
		case 10:
			continue
		case 0:
			if !fragmented {
				return 0, nil, errors.New("unexpected WebSocket continuation frame")
			}
			message = append(message, data...)
			if c.maxMessageSize > 0 && int64(len(message)) > c.maxMessageSize {
				return 0, nil, errors.New("WebSocket message exceeds configured limit")
			}
			if fin {
				return messageType, message, nil
			}
		case 1, 2:
			if fragmented {
				return 0, nil, errors.New("new WebSocket data frame during fragmented message")
			}
			if fin {
				return opcode, data, nil
			}
			fragmented = true
			messageType = opcode
			message = append(message[:0], data...)
			if c.maxMessageSize > 0 && int64(len(message)) > c.maxMessageSize {
				return 0, nil, errors.New("WebSocket message exceeds configured limit")
			}
		default:
			return 0, nil, fmt.Errorf("unsupported WebSocket opcode %d", opcode)
		}
	}
}

// readRawFrame lê um frame individual, valida o protocolo e desmascara o payload.
func (c *WebSocketConn) readRawFrame() (fin bool, opcode int, data []byte, err error) {
	var header [2]byte
	if _, err := io.ReadFull(c.rw, header[:]); err != nil {
		return false, 0, nil, err
	}
	fin = header[0]&0x80 != 0
	opcode = int(header[0] & 0x0f)
	masked := header[1]&0x80 != 0
	length := uint64(header[1] & 0x7f)
	if !masked {
		return false, 0, nil, errors.New("client WebSocket frame must be masked")
	}
	if length == 126 {
		var ext [2]byte
		if _, err := io.ReadFull(c.rw, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	} else if length == 127 {
		var ext [8]byte
		if _, err := io.ReadFull(c.rw, ext[:]); err != nil {
			return false, 0, nil, err
		}
		if ext[0]&0x80 != 0 {
			return false, 0, nil, errors.New("invalid WebSocket payload length")
		}
		length = binary.BigEndian.Uint64(ext[:])
	}
	if c.maxMessageSize > 0 && length > uint64(c.maxMessageSize) {
		return false, 0, nil, errors.New("WebSocket message exceeds configured limit")
	}
	if opcode >= 8 {
		if !fin || length > 125 {
			return false, 0, nil, errors.New("invalid WebSocket control frame")
		}
		if opcode != 8 && opcode != 9 && opcode != 10 {
			return false, 0, nil, fmt.Errorf("unsupported WebSocket opcode %d", opcode)
		}
	}
	if opcode == 8 && length == 1 {
		return false, 0, nil, errors.New("invalid WebSocket close frame")
	}
	var mask [4]byte
	if _, err := io.ReadFull(c.rw, mask[:]); err != nil {
		return false, 0, nil, err
	}
	data = make([]byte, int(length))
	if length > 0 {
		if _, err := io.ReadFull(c.rw, data); err != nil {
			return false, 0, nil, err
		}
		for i := range data {
			data[i] ^= mask[i%4]
		}
	}
	return fin, opcode, data, nil
}

// parseWebSocketClose converte o payload de um frame close em erro tipado.
func parseWebSocketClose(data []byte) *WebSocketDisconnect {
	disconnect := &WebSocketDisconnect{Code: 1005}
	if len(data) >= 2 {
		disconnect.Code = int(binary.BigEndian.Uint16(data[:2]))
		disconnect.Reason = string(data[2:])
	}
	return disconnect
}

func (c *WebSocketConn) writeFrame(opcode int, data []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	var header [10]byte
	header[0] = 0x80 | byte(opcode)
	length := len(data)
	headerLen := 2
	header[1] = byte(length)
	if length >= 126 && length <= 0xffff {
		header[1] = 126
		binary.BigEndian.PutUint16(header[2:4], uint16(length))
		headerLen = 4
	} else if length > 0xffff {
		header[1] = 127
		binary.BigEndian.PutUint64(header[2:10], uint64(length))
		headerLen = 10
	}
	if _, err := c.rw.Write(header[:headerLen]); err != nil {
		return err
	}
	if length > 0 {
		if _, err := c.rw.Write(data); err != nil {
			return err
		}
	}
	return c.rw.Flush()
}
