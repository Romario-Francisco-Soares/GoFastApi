package gofast

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"time"
)

// Context é o wrapper de requisição do GoFastAPI, equivalente ao Request do FastAPI.
//
// params, session e state são inicializados de forma lazy (sob demanda) para
// evitar alocações desnecessárias em rotas que não os utilizam.
type Context struct {
	ctx             context.Context
	req             *http.Request
	w               http.ResponseWriter
	queryPairs      []queryPair // nil até o primeiro acesso à query string
	params          []pathParam // nil até primeiro uso (SetParam/Param)
	session         *Session    // nil até primeiro uso (Session())
	state           *State      // nil até primeiro uso (DI request-scope / State)
	backgroundTasks *BackgroundTasks
	di              *DIContainer
	cleanupMu       sync.Mutex
	cleanups        []func() error
	formCleanup     bool
	diCacheMu       sync.Mutex
	diCache         map[reflect.Type]any
	logger          *slog.Logger
	headerMu        sync.Mutex
	wroteHeader     bool
}

// NewContext cria um novo contexto de requisição.
// Estruturas internas são alocadas sob demanda (zero alocação para rotas simples).
func NewContext(ctx context.Context, req *http.Request, w http.ResponseWriter) *Context {
	return &Context{
		ctx: ctx,
		req: req,
		w:   w,
	}
}

// ensureState inicializa state lazily.
func (c *Context) ensureState() {
	if c.state == nil {
		c.state = NewState()
	}
}

// ensureSession inicializa session lazily.
func (c *Context) ensureSession() {
	if c.session != nil {
		return
	}
	if s, ok := c.req.Context().Value(sessionContextKey{}).(*Session); ok && s != nil {
		c.session = s
		return
	}
	c.session = NewSession(c.req, c.w)
}

// Request retorna o *http.Request subjacente.
func (c *Context) Request() *http.Request {
	return c.req
}

// ResponseWriter retorna o http.ResponseWriter.
func (c *Context) ResponseWriter() http.ResponseWriter {
	return c.w
}

// Context retorna o context.Context.
func (c *Context) Context() context.Context {
	return c.ctx
}

// TraceID retorna o trace ID W3C da requisição ativa. Retorna string vazia
// quando o tracing está desabilitado.
func (c *Context) TraceID() string {
	if c == nil || c.ctx == nil {
		return ""
	}
	return TraceIDFromContext(c.ctx)
}

// Param retorna um parâmetro de caminho. A busca é feita de trás para frente
// para preservar a semântica de sobrescrita de SetParam.
func (c *Context) Param(key string) string {
	for i := len(c.params) - 1; i >= 0; i-- {
		if c.params[i].name == key {
			return c.params[i].value
		}
	}
	return ""
}

// SetParam define um parâmetro de caminho, sobrescrevendo o valor existente.
func (c *Context) SetParam(key, value string) {
	for i := len(c.params) - 1; i >= 0; i-- {
		if c.params[i].name == key {
			c.params[i].value = value
			return
		}
	}
	c.params = append(c.params, pathParam{name: key, value: value})
}

// queryPair é um par chave/valor já decodificado da query string.
type queryPair struct {
	key   string
	value string
}

// parseQueryPairs decodifica a query string uma única vez, sem construir o
// mapa de url.Values. Pares com escape inválido ou ';' são ignorados, como no
// net/url moderno. O slice vazio não-nil funciona como sentinela de "já
// parseado" sem custo de alocação.
func (c *Context) parseQueryPairs() []queryPair {
	if c.queryPairs != nil {
		return c.queryPairs
	}
	c.queryPairs = make([]queryPair, 0)
	if c.req == nil || c.req.URL == nil {
		return c.queryPairs
	}
	raw := c.req.URL.RawQuery
	if raw == "" {
		return c.queryPairs
	}

	for raw != "" {
		var pair string
		if index := strings.IndexByte(raw, '&'); index >= 0 {
			pair, raw = raw[:index], raw[index+1:]
		} else {
			pair, raw = raw, ""
		}
		if pair == "" || strings.IndexByte(pair, ';') >= 0 {
			continue
		}
		keyPart, valuePart := pair, ""
		if index := strings.IndexByte(pair, '='); index >= 0 {
			keyPart, valuePart = pair[:index], pair[index+1:]
		}
		key, err := url.QueryUnescape(keyPart)
		if err != nil {
			continue
		}
		value, err := url.QueryUnescape(valuePart)
		if err != nil {
			continue
		}
		c.queryPairs = append(c.queryPairs, queryPair{key: key, value: value})
	}
	return c.queryPairs
}

// queryParamValue retorna o primeiro valor de um campo sem alocar slices.
func (c *Context) queryParamValue(name string) (string, bool) {
	for _, pair := range c.parseQueryPairs() {
		if pair.key == name {
			return pair.value, true
		}
	}
	return "", false
}

// queryParamValues retorna todos os valores de um campo da query string.
func (c *Context) queryParamValues(name string) ([]string, bool) {
	var values []string
	for _, pair := range c.parseQueryPairs() {
		if pair.key == name {
			values = append(values, pair.value)
		}
	}
	return values, len(values) > 0
}

// Query retorna um parâmetro de query string.
func (c *Context) Query(key string) string {
	value, _ := c.queryParamValue(key)
	return value
}

// QueryArray retorna múltiplos valores de um parâmetro de query.
func (c *Context) QueryArray(key string) []string {
	values, _ := c.queryParamValues(key)
	return values
}

// Header retorna um cabeçalho HTTP.
func (c *Context) Header(key string) string {
	return c.req.Header.Get(key)
}

// Cookie retorna um cookie pelo nome.
func (c *Context) Cookie(name string) (string, bool) {
	cookie, err := c.req.Cookie(name)
	if err != nil {
		return "", false
	}
	return cookie.Value, true
}

// Session retorna a sessão da requisição (inicializada sob demanda).
func (c *Context) Session() *Session {
	c.ensureSession()
	return c.session
}

// BackgroundTasks retorna a fila de tarefas desta requisição.
func (c *Context) BackgroundTasks() *BackgroundTasks {
	if c.backgroundTasks == nil {
		c.backgroundTasks = &BackgroundTasks{}
	}
	return c.backgroundTasks
}

// State retorna o estado lazy da requisição.
func (c *Context) State() *State {
	c.ensureState()
	return c.state
}

// Resolve resolve uma dependência registrada na aplicação associada ao Context.
func (c *Context) Resolve(t reflect.Type) (any, error) {
	if c.di == nil {
		return nil, fmt.Errorf("request Context is not attached to an application DI container")
	}
	return c.di.ResolveE(t, c)
}

func (c *Context) hasBackgroundTasks() bool {
	if c.backgroundTasks == nil {
		return false
	}
	c.backgroundTasks.mu.Lock()
	defer c.backgroundTasks.mu.Unlock()
	return len(c.backgroundTasks.tasks) > 0
}

func (c *Context) runBackgroundTasks() {
	// Tarefas rodam inline (síncronas) após o flush da resposta, mas não devem
	// ser canceladas quando o cliente desconecta ou o handler retorna.
	c.backgroundTasks.run(context.WithoutCancel(c.ctx), c.logger)
}

// logError usa o logger configurado no app, com fallback para o default.
func (c *Context) logError(msg string, args ...any) {
	logger := c.logger
	if logger == nil {
		logger = slog.Default()
	}
	logger.Error(msg, args...)
}

// logWarn usa o logger configurado no app, com fallback para o default.
func (c *Context) logWarn(msg string, args ...any) {
	logger := c.logger
	if logger == nil {
		logger = slog.Default()
	}
	logger.Warn(msg, args...)
}

func (c *Context) getDICache(t reflect.Type) (any, bool) {
	c.diCacheMu.Lock()
	defer c.diCacheMu.Unlock()
	value, ok := c.diCache[t]
	return value, ok
}

func (c *Context) setDICache(t reflect.Type, value any) {
	c.diCacheMu.Lock()
	if c.diCache == nil {
		c.diCache = make(map[reflect.Type]any)
	}
	c.diCache[t] = value
	c.diCacheMu.Unlock()
}

func (c *Context) clearDICache() {
	c.diCacheMu.Lock()
	c.diCache = nil
	c.diCacheMu.Unlock()
}

func (c *Context) addCleanup(cleanup func() error) {
	if c == nil || cleanup == nil {
		return
	}
	c.cleanupMu.Lock()
	c.cleanups = append(c.cleanups, cleanup)
	c.cleanupMu.Unlock()
}

func (c *Context) runCleanups() {
	if c == nil {
		return
	}
	c.cleanupMu.Lock()
	cleanups := append([]func() error(nil), c.cleanups...)
	c.cleanups = nil
	c.cleanupMu.Unlock()
	for i := len(cleanups) - 1; i >= 0; i-- {
		if err := cleanups[i](); err != nil {
			slog.Warn("GoFastAPI request dependency cleanup failed", "error", err)
		}
	}
}

// JSON decodifica o corpo JSON da requisição para um alvo.
func (c *Context) JSON(v any) error {
	if c.req.Body == nil {
		return nil
	}
	defer c.req.Body.Close()
	return json.NewDecoder(c.req.Body).Decode(v)
}

// Body retorna o corpo da requisição como bytes.
func (c *Context) Body() ([]byte, error) {
	if c.req.Body == nil {
		return nil, nil
	}
	defer c.req.Body.Close()
	return io.ReadAll(c.req.Body)
}

// StringBody retorna o corpo como string.
func (c *Context) StringBody() (string, error) {
	b, err := c.Body()
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// defaultMultipartMemory limita a parte do upload mantida em memória; o
// restante vai para arquivos temporários removidos ao final da requisição.
const defaultMultipartMemory = 32 << 20

// ensureFormParsed lê o corpo de formulário uma única vez e registra a limpeza
// dos arquivos temporários do multipart.
func (c *Context) ensureFormParsed() error {
	contentType := strings.ToLower(c.req.Header.Get("Content-Type"))
	if strings.HasPrefix(contentType, MediaTypeMultipart) {
		if c.req.MultipartForm == nil {
			if err := c.req.ParseMultipartForm(defaultMultipartMemory); err != nil {
				return err
			}
		}
	} else if c.req.Form == nil {
		if err := c.req.ParseForm(); err != nil {
			return err
		}
	}
	if c.req.MultipartForm != nil && !c.formCleanup {
		c.formCleanup = true
		form := c.req.MultipartForm
		c.addCleanup(form.RemoveAll)
	}
	return nil
}

// uploadFiles abre todos os arquivos multipart enviados com o nome informado.
// Cada arquivo é fechado automaticamente ao final da requisição.
func (c *Context) uploadFiles(name string) ([]*UploadFile, error) {
	if c.req.MultipartForm == nil {
		return nil, nil
	}
	headers := c.req.MultipartForm.File[name]
	if len(headers) == 0 {
		return nil, nil
	}
	files := make([]*UploadFile, 0, len(headers))
	for _, header := range headers {
		file, err := header.Open()
		if err != nil {
			for _, opened := range files {
				_ = opened.Close()
			}
			return nil, err
		}
		upload := &UploadFile{
			File:        file,
			Filename:    header.Filename,
			Size:        header.Size,
			Header:      http.Header(header.Header),
			ContentType: header.Header.Get("Content-Type"),
			closer:      &uploadFileCloser{},
		}
		c.addCleanup(upload.Close)
		files = append(files, upload)
	}
	return files, nil
}

// FormFile retorna um arquivo enviado via multipart/form-data.
func (c *Context) FormFile(key string) (*UploadFile, error) {
	if err := c.ensureFormParsed(); err != nil {
		return nil, err
	}
	file, header, err := c.req.FormFile(key)
	if err != nil {
		return nil, err
	}
	upload := &UploadFile{
		File:        file,
		Filename:    header.Filename,
		Size:        header.Size,
		Header:      http.Header(header.Header),
		ContentType: header.Header.Get("Content-Type"),
		closer:      &uploadFileCloser{},
	}
	c.addCleanup(upload.Close)
	return upload, nil
}

// FormValue retorna um valor de formulário.
func (c *Context) FormValue(key string) string {
	if err := c.ensureFormParsed(); err != nil {
		return ""
	}
	return c.req.FormValue(key)
}

// FormValues retorna múltiplos valores de um campo de formulário.
func (c *Context) FormValues(key string) []string {
	if err := c.ensureFormParsed(); err != nil {
		return nil
	}
	return c.req.Form[key]
}

// RemoteAddr retorna o endereço IP remoto.
func (c *Context) RemoteAddr() string {
	return c.req.RemoteAddr
}

// Method retorna o método HTTP.
func (c *Context) Method() string {
	return c.req.Method
}

// URL retorna a URL da requisição.
func (c *Context) URL() string {
	return c.req.URL.String()
}

// Path retorna o caminho da URL.
func (c *Context) Path() string {
	return c.req.URL.Path
}

// ContentType retorna o Content-Type da requisição.
func (c *Context) ContentType() string {
	return c.req.Header.Get("Content-Type")
}

// IsWebSocket verifica se a requisição é um upgrade de WebSocket.
func (c *Context) IsWebSocket() bool {
	return strings.Contains(c.req.Header.Get("Upgrade"), "websocket")
}

// SetHeader define um cabeçalho de resposta.
func (c *Context) SetHeader(key, value string) {
	c.w.Header().Set(key, value)
}

// SetStatus define o código de status da resposta. Chamadas depois que o
// cabeçalho já foi escrito (por SetStatus ou Write) são ignoradas, evitando
// o "superfluous WriteHeader" do net/http.
func (c *Context) SetStatus(code int) {
	if !c.markHeaderWritten() {
		return
	}
	c.w.WriteHeader(code)
}

// Write escreve dados na resposta.
func (c *Context) Write(data []byte) (int, error) {
	c.markHeaderWritten()
	return c.w.Write(data)
}

// WriteString escreve uma string na resposta.
func (c *Context) WriteString(s string) (int, error) {
	c.markHeaderWritten()
	return c.w.Write([]byte(s))
}

// markHeaderWritten marca o primeiro commit do cabeçalho e informa se a
// chamada atual é a primeira.
func (c *Context) markHeaderWritten() bool {
	c.headerMu.Lock()
	defer c.headerMu.Unlock()
	if c.wroteHeader {
		return false
	}
	c.wroteHeader = true
	return true
}

// UploadFile representa um arquivo enviado via multipart.
type UploadFile struct {
	File        io.ReadCloser
	Filename    string
	Size        int64
	Header      http.Header
	ContentType string
	closer      *uploadFileCloser
}

// uploadFileCloser garante que o arquivo subjacente seja fechado uma única vez,
// mesmo quando UploadFile é copiado por valor em slices.
type uploadFileCloser struct {
	once sync.Once
	err  error
}

// Close fecha o arquivo.
func (f *UploadFile) Close() error {
	if f.closer != nil {
		f.closer.once.Do(func() {
			if f.File != nil {
				f.closer.err = f.File.Close()
			}
		})
		return f.closer.err
	}
	if f.File != nil {
		return f.File.Close()
	}
	return nil
}

// Read lê dados do arquivo.
func (f *UploadFile) Read(p []byte) (int, error) {
	if f.File == nil {
		return 0, io.EOF
	}
	return f.File.Read(p)
}

// Session gerencia sessão de usuário via cookie.
type Session struct {
	mu       sync.RWMutex
	req      *http.Request
	w        http.ResponseWriter
	data     map[string]any
	dirty    bool
	issuedAt int64 // unix milliseconds; 0 = ainda não persistida
	cfg      SessionConfig
	key      []byte
	ttl      time.Duration // validade absoluta aplicada pelo servidor
}

// NewSession cria uma nova sessão.
func NewSession(req *http.Request, w http.ResponseWriter) *Session {
	return &Session{
		req:  req,
		w:    w,
		data: make(map[string]any),
	}
}

// Get obtém um valor da sessão.
func (s *Session) Get(key string) (any, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.data[key]
	return v, ok
}

// GetString obtém um valor como string.
func (s *Session) GetString(key, def string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if v, ok := s.data[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return def
}

// Decode desserializa o valor armazenado em key para dst, que deve ser um
// ponteiro. A sessão é persistida como JSON no cookie, então valores
// compostos voltam como tipos genéricos (map[string]any, []any, float64);
// Decode aplica a fronteira JSON explicitamente e restaura o tipo desejado.
// Retorna erro quando a chave não existe, o valor não pode ser codificado ou
// não pode ser decodificado em dst.
func (s *Session) Decode(key string, dst any) error {
	s.mu.RLock()
	v, ok := s.data[key]
	s.mu.RUnlock()
	if !ok {
		return fmt.Errorf("session: key %q not found", key)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("session: encode %q: %w", key, err)
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("session: decode %q: %w", key, err)
	}
	return nil
}

// Set define um valor na sessão e persiste o cookie. Um erro indica que a
// alteração ficou apenas em memória e não foi enviada ao cliente; nesse caso a
// sessão continua marcada como pendente para uma nova tentativa em Save.
func (s *Session) Set(key string, value any) error {
	s.mu.Lock()
	s.data[key] = value
	s.dirty = true
	s.mu.Unlock()
	return s.Save()
}

// Delete remove um valor da sessão e persiste o cookie. Ver Set para a
// semântica de erro.
func (s *Session) Delete(key string) error {
	s.mu.Lock()
	delete(s.data, key)
	s.dirty = true
	s.mu.Unlock()
	return s.Save()
}

// Save salva a sessão (deve ser chamado antes de escrever a resposta).
func (s *Session) Save() error {
	return s.saveCookie()
}

// SaveAfterWrite agenda o salvamento após a resposta ser escrita.
func (c *Context) SaveSession() error {
	c.ensureSession()
	return c.session.Save()
}
