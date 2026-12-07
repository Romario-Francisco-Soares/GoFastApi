package gofast

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// SSEReader lê eventos Server-Sent Events de uma resposta HTTP de teste.
type SSEReader struct {
	resp    *http.Response
	scanner *bufio.Scanner
}

// SSE abre uma conexão text/event-stream contra o servidor de teste. Cabeçalhos
// adicionais são opcionais.
func (c *TestClient) SSE(path string, headers ...http.Header) (*SSEReader, error) {
	req, err := c.NewRequest(http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", MediaTypeStream)
	if len(headers) > 0 {
		for name, values := range headers[0] {
			for _, value := range values {
				req.Header.Add(name, value)
			}
		}
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("testclient: sse returned status %d", resp.StatusCode)
	}
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
	return &SSEReader{resp: resp, scanner: scanner}, nil
}

// Next retorna o próximo evento. Retorna io.EOF quando o stream termina.
func (r *SSEReader) Next() (*Event, error) {
	var (
		event     Event
		dataLines []string
	)
	dispatch := func() *Event {
		if len(dataLines) == 0 {
			return nil
		}
		event.Data = strings.Join(dataLines, "\n")
		out := event
		return &out
	}

	for r.scanner.Scan() {
		line := r.scanner.Text()
		if line == "" {
			if event := dispatch(); event != nil {
				return event, nil
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue // comentário/heartbeat
		}
		field, value, found := strings.Cut(line, ":")
		if found {
			value = strings.TrimPrefix(value, " ")
		} else {
			value = ""
		}
		switch field {
		case "id":
			event.ID = value
		case "event":
			event.Event = value
		case "data":
			dataLines = append(dataLines, value)
		case "retry":
			if retry, err := strconv.Atoi(value); err == nil {
				event.Retry = retry
			}
		}
	}
	if err := r.scanner.Err(); err != nil {
		return nil, err
	}
	if event := dispatch(); event != nil {
		return event, nil
	}
	return nil, io.EOF
}

// Response retorna a resposta HTTP subjacente.
func (r *SSEReader) Response() *http.Response { return r.resp }

// Close fecha o corpo da resposta.
func (r *SSEReader) Close() error {
	if r == nil || r.resp == nil {
		return nil
	}
	return r.resp.Body.Close()
}
