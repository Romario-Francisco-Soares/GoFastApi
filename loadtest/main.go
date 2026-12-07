// Command loadtest é um gerador de carga HTTP sem dependências externas,
// usado para validar o servidor do GoFastAPI sob concorrência real.
//
// Uso:
//
//	go run ./loadtest -url http://127.0.0.1:8000/ -c 100 -d 15s
//	go run ./loadtest -url http://127.0.0.1:8000/items -method POST \
//	  -body-file body.json -header 'Content-Type: application/json' -n 20000
//	go run ./loadtest -url http://127.0.0.1:8000/upload -method POST \
//	  -upload payload.bin -upload-field file -c 32 -d 10s
//
// A ferramenta mantém conexões keep-alive, drena o corpo das respostas e
// reporta throughput, percentis de latência, distribuição de status e erros.
package main

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type headerFlags []string

func (h *headerFlags) String() string { return strings.Join(*h, ", ") }

func (h *headerFlags) Set(value string) error {
	*h = append(*h, value)
	return nil
}

type config struct {
	url         string
	method      string
	body        string
	bodyFile    string
	headers     headerFlags
	concurrency int
	requests    int64
	duration    time.Duration
	warmup      time.Duration
	timeout     time.Duration
	insecure    bool
	jsonOutput  bool
	failOnError bool

	upload         string
	uploadField    string
	uploadFilename string
	uploadType     string

	multipartBody        []byte
	multipartContentType string
}

type collector struct {
	latencies []time.Duration
	statuses  map[int]int
	errors    map[string]int
	bytes     int64
}

func newCollector() *collector {
	return &collector{
		statuses: make(map[int]int),
		errors:   make(map[string]int),
	}
}

func (c *collector) merge(other *collector) {
	c.latencies = append(c.latencies, other.latencies...)
	for status, count := range other.statuses {
		c.statuses[status] += count
	}
	for message, count := range other.errors {
		c.errors[message] += count
	}
	c.bytes += other.bytes
}

type latencyReport struct {
	MeanMS float64 `json:"mean_ms"`
	P50MS  float64 `json:"p50_ms"`
	P90MS  float64 `json:"p90_ms"`
	P95MS  float64 `json:"p95_ms"`
	P99MS  float64 `json:"p99_ms"`
	MaxMS  float64 `json:"max_ms"`
}

type report struct {
	Timestamp    string         `json:"timestamp"`
	Target       string         `json:"target"`
	Method       string         `json:"method"`
	Upload       string         `json:"upload,omitempty"`
	Concurrency  int            `json:"concurrency"`
	Requests     int            `json:"requests"`
	Errors       int            `json:"errors"`
	DurationSec  float64        `json:"duration_seconds"`
	RequestsPerS float64        `json:"requests_per_second"`
	BytesPerS    float64        `json:"bytes_per_second"`
	Latency      latencyReport  `json:"latency"`
	StatusCodes  map[int]int    `json:"status_codes"`
	ErrorKinds   map[string]int `json:"error_kinds,omitempty"`
	GoVersion    string         `json:"go_version"`
	OS           string         `json:"os"`
	Arch         string         `json:"arch"`
}

func main() {
	var cfg config
	flag.StringVar(&cfg.url, "url", "", "URL alvo (obrigatório)")
	flag.StringVar(&cfg.method, "method", http.MethodGet, "método HTTP")
	flag.StringVar(&cfg.body, "body", "", "corpo da requisição")
	flag.StringVar(&cfg.bodyFile, "body-file", "", "arquivo com o corpo da requisição (evita problemas de escaping do shell)")
	flag.StringVar(&cfg.upload, "upload", "", "arquivo enviado como multipart/form-data (exclusivo com -body)")
	flag.StringVar(&cfg.uploadField, "upload-field", "file", "nome do campo multipart")
	flag.StringVar(&cfg.uploadFilename, "upload-filename", "", "nome do arquivo no multipart (padrão: basename de -upload)")
	flag.StringVar(&cfg.uploadType, "upload-type", "application/octet-stream", "Content-Type da parte multipart")
	flag.Var(&cfg.headers, "header", "header no formato 'Nome: valor' (repetível)")
	flag.IntVar(&cfg.concurrency, "c", 50, "concorrência (workers)")
	flag.Int64Var(&cfg.requests, "n", 0, "total de requisições (0 usa -d)")
	flag.DurationVar(&cfg.duration, "d", 10*time.Second, "duração quando -n=0")
	flag.DurationVar(&cfg.warmup, "warmup", 2*time.Second, "aquecimento antes da medição")
	flag.DurationVar(&cfg.timeout, "timeout", 10*time.Second, "timeout por requisição")
	flag.BoolVar(&cfg.insecure, "insecure", false, "não validar certificado TLS")
	flag.BoolVar(&cfg.jsonOutput, "json", false, "saída em JSON")
	flag.BoolVar(&cfg.failOnError, "fail-on-error", false, "sair com código diferente de zero se houver erros")
	flag.Parse()

	if err := run(cfg); err != nil {
		fmt.Fprintln(os.Stderr, "loadtest:", err)
		os.Exit(2)
	}
}

func run(cfg config) error {
	if strings.TrimSpace(cfg.url) == "" {
		return fmt.Errorf("-url é obrigatório")
	}
	if cfg.concurrency < 1 {
		return fmt.Errorf("-c deve ser >= 1")
	}
	if cfg.requests < 0 {
		return fmt.Errorf("-n não pode ser negativo")
	}
	if cfg.requests == 0 && cfg.duration <= 0 {
		return fmt.Errorf("-d deve ser positivo quando -n=0")
	}

	headers, err := parseHeaders(cfg.headers)
	if err != nil {
		return err
	}

	if cfg.bodyFile != "" {
		if cfg.body != "" {
			return fmt.Errorf("-body e -body-file são mutuamente exclusivos")
		}
		data, err := os.ReadFile(cfg.bodyFile)
		if err != nil {
			return fmt.Errorf("lendo -body-file: %w", err)
		}
		cfg.body = string(data)
	}

	if cfg.upload != "" {
		if cfg.body != "" {
			return fmt.Errorf("-upload e -body/-body-file são mutuamente exclusivos")
		}
		if cfg.uploadField == "" {
			return fmt.Errorf("-upload-field não pode ser vazio")
		}
		body, contentType, err := buildMultipartBody(cfg)
		if err != nil {
			return err
		}
		cfg.multipartBody = body
		cfg.multipartContentType = contentType
		if headers.Get("Content-Type") == "" {
			headers.Set("Content-Type", contentType)
		}
	}

	client := newClient(cfg)

	if cfg.warmup > 0 {
		runPhase(cfg, client, headers, time.Now().Add(cfg.warmup), 0)
	}

	start := time.Now()
	result := runPhase(cfg, client, headers, time.Now().Add(cfg.duration), cfg.requests)
	elapsed := time.Since(start)

	rep := buildReport(cfg, result, elapsed)
	if cfg.jsonOutput {
		encoder := json.NewEncoder(os.Stdout)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(rep); err != nil {
			return err
		}
	} else {
		printReport(rep)
	}

	if cfg.failOnError && rep.Errors > 0 {
		return fmt.Errorf("%d requisições falharam", rep.Errors)
	}
	return nil
}

func newClient(cfg config) *http.Client {
	transport := &http.Transport{
		MaxIdleConns:        cfg.concurrency * 2,
		MaxIdleConnsPerHost: cfg.concurrency,
		IdleConnTimeout:     90 * time.Second,
		DisableCompression:  true,
		ForceAttemptHTTP2:   false,
	}
	if cfg.insecure {
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // opt-in explícito para testes locais
	}
	return &http.Client{Transport: transport, Timeout: cfg.timeout}
}

func parseHeaders(values []string) (http.Header, error) {
	headers := make(http.Header, len(values))
	for _, raw := range values {
		name, value, ok := strings.Cut(raw, ":")
		if !ok || strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("header inválido %q; use 'Nome: valor'", raw)
		}
		headers.Add(strings.TrimSpace(name), strings.TrimSpace(value))
	}
	return headers, nil
}

func buildMultipartBody(cfg config) ([]byte, string, error) {
	data, err := os.ReadFile(cfg.upload)
	if err != nil {
		return nil, "", fmt.Errorf("lendo -upload: %w", err)
	}
	filename := cfg.uploadFilename
	if filename == "" {
		filename = filepath.Base(cfg.upload)
	}
	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)

	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`,
		escapeMultipartValue(cfg.uploadField), escapeMultipartValue(filename)))
	if cfg.uploadType != "" {
		header.Set("Content-Type", cfg.uploadType)
	}
	part, err := writer.CreatePart(header)
	if err != nil {
		return nil, "", fmt.Errorf("criando parte multipart: %w", err)
	}
	if _, err := part.Write(data); err != nil {
		return nil, "", fmt.Errorf("escrevendo parte multipart: %w", err)
	}
	if err := writer.Close(); err != nil {
		return nil, "", fmt.Errorf("finalizando multipart: %w", err)
	}
	return buffer.Bytes(), writer.FormDataContentType(), nil
}

func escapeMultipartValue(value string) string {
	replacer := strings.NewReplacer("\\", "\\\\", `"`, "\\\"", "\r", "", "\n", "")
	return replacer.Replace(value)
}

func runPhase(cfg config, client *http.Client, headers http.Header, deadline time.Time, total int64) *collector {
	merged := newCollector()
	body := []byte(cfg.body)
	if cfg.multipartBody != nil {
		body = cfg.multipartBody
	}

	var next atomic.Int64
	var wg sync.WaitGroup
	results := make([]*collector, cfg.concurrency)

	for i := 0; i < cfg.concurrency; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			local := newCollector()
			results[worker] = local

			for {
				if total > 0 {
					if next.Add(1) > total {
						return
					}
				} else if !time.Now().Before(deadline) {
					return
				}

				var reader io.Reader
				if len(body) > 0 {
					reader = bytes.NewReader(body)
				}
				req, err := http.NewRequest(cfg.method, cfg.url, reader)
				if err != nil {
					local.errors[err.Error()]++
					continue
				}
				for name, values := range headers {
					for _, value := range values {
						req.Header.Add(name, value)
					}
				}

				started := time.Now()
				resp, err := client.Do(req)
				if err != nil {
					local.errors[normalizeError(err)]++
					continue
				}
				written, _ := io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()

				local.latencies = append(local.latencies, time.Since(started))
				local.statuses[resp.StatusCode]++
				local.bytes += written
			}
		}(i)
	}
	wg.Wait()

	for _, local := range results {
		if local != nil {
			merged.merge(local)
		}
	}
	return merged
}

func normalizeError(err error) string {
	message := err.Error()
	if index := strings.Index(message, ": "); index >= 0 && strings.Contains(message[:index], "connect") {
		return message[index+2:]
	}
	return message
}

func buildReport(cfg config, result *collector, elapsed time.Duration) report {
	sort.Slice(result.latencies, func(i, j int) bool {
		return result.latencies[i] < result.latencies[j]
	})

	total := len(result.latencies)
	errors := 0
	for _, count := range result.errors {
		errors += count
	}

	rep := report{
		Timestamp:   time.Now().UTC().Format(time.RFC3339),
		Target:      cfg.url,
		Method:      cfg.method,
		Upload:      cfg.upload,
		Concurrency: cfg.concurrency,
		Requests:    total,
		Errors:      errors,
		StatusCodes: result.statuses,
		ErrorKinds:  result.errors,
		GoVersion:   runtime.Version(),
		OS:          runtime.GOOS,
		Arch:        runtime.GOARCH,
	}
	if elapsed > 0 {
		rep.DurationSec = elapsed.Seconds()
		rep.RequestsPerS = float64(total) / elapsed.Seconds()
		rep.BytesPerS = float64(result.bytes) / elapsed.Seconds()
	}
	rep.Latency = latencyStats(result.latencies)
	return rep
}

func latencyStats(sorted []time.Duration) latencyReport {
	if len(sorted) == 0 {
		return latencyReport{}
	}
	var sum time.Duration
	for _, d := range sorted {
		sum += d
	}
	toMS := func(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }
	return latencyReport{
		MeanMS: toMS(sum / time.Duration(len(sorted))),
		P50MS:  toMS(percentile(sorted, 0.50)),
		P90MS:  toMS(percentile(sorted, 0.90)),
		P95MS:  toMS(percentile(sorted, 0.95)),
		P99MS:  toMS(percentile(sorted, 0.99)),
		MaxMS:  toMS(sorted[len(sorted)-1]),
	}
}

func percentile(sorted []time.Duration, q float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	index := int(math.Ceil(q*float64(len(sorted)))) - 1
	if index < 0 {
		index = 0
	}
	if index >= len(sorted) {
		index = len(sorted) - 1
	}
	return sorted[index]
}

func printReport(rep report) {
	fmt.Printf("Target:        %s %s\n", rep.Method, rep.Target)
	if rep.Upload != "" {
		fmt.Printf("Upload:        %s\n", rep.Upload)
	}
	fmt.Printf("Concurrency:   %d\n", rep.Concurrency)
	fmt.Printf("Requests:      %d in %.2fs\n", rep.Requests, rep.DurationSec)
	fmt.Printf("Throughput:    %.1f req/s (%.2f MiB/s)\n", rep.RequestsPerS, rep.BytesPerS/(1024*1024))
	fmt.Printf("Latency (ms):  mean=%.2f p50=%.2f p90=%.2f p95=%.2f p99=%.2f max=%.2f\n",
		rep.Latency.MeanMS, rep.Latency.P50MS, rep.Latency.P90MS, rep.Latency.P95MS, rep.Latency.P99MS, rep.Latency.MaxMS)
	fmt.Printf("Errors:        %d\n", rep.Errors)

	statuses := make([]int, 0, len(rep.StatusCodes))
	for status := range rep.StatusCodes {
		statuses = append(statuses, status)
	}
	sort.Ints(statuses)
	for _, status := range statuses {
		fmt.Printf("  HTTP %d: %d\n", status, rep.StatusCodes[status])
	}
	for _, message := range sortedKeys(rep.ErrorKinds) {
		fmt.Printf("  error: %s: %d\n", message, rep.ErrorKinds[message])
	}
	fmt.Printf("Environment:   %s %s/%s\n", rep.GoVersion, rep.OS, rep.Arch)
}

func sortedKeys(values map[string]int) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
