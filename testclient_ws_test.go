package gofast

import (
	"errors"
	"io"
	"net/http"
	"testing"
	"time"
)

func TestTestClientWebSocketEcho(t *testing.T) {
	app := New()
	app.WebSocket("/ws", func(conn *WebSocketConn) error {
		for {
			messageType, data, err := conn.ReadMessage()
			if err != nil {
				return err
			}
			if err := conn.WriteMessage(messageType, data); err != nil {
				return err
			}
		}
	})
	client := NewTestClient(app)
	defer client.Close()

	conn, err := client.WebSocket("/ws")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))

	if err := conn.WriteText("hello"); err != nil {
		t.Fatal(err)
	}
	got, err := conn.ReadText()
	if err != nil {
		t.Fatal(err)
	}
	if got != "hello" {
		t.Fatalf("texto=%q", got)
	}

	if err := conn.WriteBinary([]byte{0x01, 0x02, 0x03}); err != nil {
		t.Fatal(err)
	}
	binary, err := conn.ReadBinary()
	if err != nil {
		t.Fatal(err)
	}
	if len(binary) != 3 || binary[0] != 0x01 {
		t.Fatalf("binário=%v", binary)
	}

	type payload struct {
		Name string `json:"name"`
	}
	if err := conn.WriteJSON(payload{Name: "ana"}); err != nil {
		t.Fatal(err)
	}
	var out payload
	if err := conn.ReadJSON(&out); err != nil {
		t.Fatal(err)
	}
	if out.Name != "ana" {
		t.Fatalf("json=%+v", out)
	}
}

func TestTestClientWebSocketSubprotocol(t *testing.T) {
	app := New()
	app.WebSocket("/ws", func(conn *WebSocketConn) error {
		return conn.WriteText(conn.Subprotocol())
	}, WebSocketOptions{Subprotocols: []string{"chat", "superchat"}})
	client := NewTestClient(app)
	defer client.Close()

	conn, err := client.WebSocket("/ws", TestWebSocketOptions{Subprotocols: []string{"superchat", "chat"}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if conn.Subprotocol() != "chat" {
		t.Fatalf("subprotocolo=%q, want chat", conn.Subprotocol())
	}
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	got, err := conn.ReadText()
	if err != nil {
		t.Fatal(err)
	}
	if got != "chat" {
		t.Fatalf("payload=%q", got)
	}
}

func TestTestClientWebSocketServerClose(t *testing.T) {
	app := New()
	app.WebSocket("/ws", func(conn *WebSocketConn) error {
		_, _ = conn.ReadText()
		return nil // defer conn.Close envia close 1000
	})
	client := NewTestClient(app)
	defer client.Close()

	conn, err := client.WebSocket("/ws")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.WriteText("bye"); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, err = conn.ReadText()
	if !errors.Is(err, io.EOF) {
		t.Fatalf("erro=%v, want io.EOF", err)
	}
	var disconnect *WebSocketDisconnect
	if !errors.As(err, &disconnect) {
		t.Fatalf("erro=%T, want *WebSocketDisconnect", err)
	}
	if disconnect.Code != 1000 {
		t.Fatalf("close code=%d, want 1000", disconnect.Code)
	}
}

func TestTestClientPostMultipartFiles(t *testing.T) {
	app := New()
	app.POST("/gallery", func(ctx *Context, form struct {
		Title string        `form:"title"`
		Docs  []UploadFile  `file:"docs" required:"false"`
		Extra []*UploadFile `file:"extra" required:"false"`
	}) (any, error) {
		docs := make([]map[string]string, 0, len(form.Docs))
		for i := range form.Docs {
			content, err := io.ReadAll(&form.Docs[i])
			if err != nil {
				return nil, err
			}
			docs = append(docs, map[string]string{
				"name":        form.Docs[i].Filename,
				"content":     string(content),
				"contentType": form.Docs[i].ContentType,
			})
		}
		return OK(map[string]any{
			"title": form.Title,
			"docs":  docs,
			"extra": len(form.Extra),
		}), nil
	})

	client := NewTestClient(app)
	defer client.Close()

	resp, err := client.PostMultipartFiles("/gallery", map[string]string{"title": "Trip"}, map[string][]TestFile{
		"docs": {
			{Filename: "a.txt", Content: []byte("alpha")},
			{Filename: "b.json", Content: []byte(`{"b":2}`), ContentType: "application/json"},
		},
		"extra": {
			{Filename: "c.txt", Content: []byte("charlie")},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d, want 200", resp.StatusCode)
	}

	got := readJSON(t, resp)
	if got["title"] != "Trip" || got["extra"] != float64(1) {
		t.Fatalf("payload=%v", got)
	}
	docs, _ := got["docs"].([]any)
	if len(docs) != 2 {
		t.Fatalf("docs=%v", got["docs"])
	}
	first, _ := docs[0].(map[string]any)
	if first["name"] != "a.txt" || first["content"] != "alpha" {
		t.Fatalf("primeiro doc=%v", first)
	}
	second, _ := docs[1].(map[string]any)
	if second["name"] != "b.json" || second["contentType"] != "application/json" {
		t.Fatalf("segundo doc=%v", second)
	}
}
