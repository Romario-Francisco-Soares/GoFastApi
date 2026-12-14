package gofast

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// HandlerPlan é o plano compilado de um handler, produzido no registro da rota.
// Handlers com assinatura HandlerFunc executam sem reflexão no hot path. As
// assinaturas tipadas genéricas (body/path/dependencies) usam reflect.Call para
// materializar argumentos e invocar a função em cada requisição.
type HandlerPlan struct {
	Method          string
	Path            string
	PathPattern     string
	PathParams      []string
	PathRegex       *regexp.Regexp
	Handler         HandlerFunc
	StatusCode      int
	Tags            []string
	Summary         string
	Description     string
	OperationID     string
	Responses       map[string]any
	ResponseModels  map[int]any
	Parameters      []ParameterSpec
	RequestBody     *RequestBodySpec
	Deprecated      bool
	IncludeInSchema bool
	ResponseModel   any
	Dependencies    []Depends
	Middleware      []Middleware
	Security        []SecurityRequirement
}

// HandlerFunc é a assinatura final de um handler executável no hot path.
type HandlerFunc func(*Context) (any, error)

// Route representa uma rota registrada (metadados + plano compilado).
type Route struct {
	Method          string
	Path            string
	PathPattern     string
	PathParams      []string
	PathRegex       *regexp.Regexp
	Plan            *HandlerPlan
	StatusCode      int
	Tags            []string
	Summary         string
	Description     string
	OperationID     string
	Responses       map[string]any
	ResponseModels  map[int]any
	Parameters      []ParameterSpec
	RequestBody     *RequestBodySpec
	Deprecated      bool
	IncludeInSchema bool
	ResponseModel   any
	Dependencies    []Depends
	Middleware      []Middleware
	Security        []SecurityRequirement
	rawHandler      any
	compiledHandler routeHTTPHandler // cadeia de middleware compilada no registro
	errorHandler    func(*Context, error) bool
	di              *DIContainer
	wsOptions       *WebSocketOptions
	mountHandler    http.Handler // legado; mounts usam Router.mounts
	logger          *slog.Logger
}

// routeNode é um nó da árvore de roteamento segmentada (trie).
// Cada nível representa um segmento de caminho. Segmentos estáticos têm
// prioridade sobre parâmetros ({param}).
type routeNode struct {
	staticChildren map[string]*routeNode // segmento estático -> nó filho
	paramChild     *routeNode            // nó para segmento de parâmetro {param}
	catchAllChild  *routeNode            // nó para parâmetro {name:path}
	route          *Route                // rota terminal neste nó (nil se intermediário)
	paramName      string                // nome do parâmetro se este nó representar {param}
}

// routeTrie é uma árvore de busca de rotas dinâmicas por segmento de caminho.
// Busca O(M) onde M = número de segmentos do caminho, evitando busca linear
// com expressões regulares.
type routeTrie struct {
	root *routeNode
}

func newRouteTrie() *routeTrie {
	return &routeTrie{
		root: &routeNode{
			staticChildren: make(map[string]*routeNode),
		},
	}
}

// insert adiciona uma rota dinâmica ao trie.
func (t *routeTrie) insert(path string, paramNames []string, route *Route) {
	node := t.root
	parts := strings.Split(path, "/")
	paramIdx := 0

	for i, part := range parts {
		if i == 0 && part == "" {
			continue // pular segmento vazio da barra inicial
		}
		if part == "" {
			continue // ignorar barras duplas
		}

		if strings.HasPrefix(part, "{") && strings.HasSuffix(part, "}") {
			paramName := part[1 : len(part)-1]
			converter := ""
			if idx := strings.Index(paramName, ":"); idx > 0 {
				converter = paramName[idx+1:]
				paramName = paramName[:idx]
			}
			if converter == "path" {
				if node.catchAllChild == nil {
					node.catchAllChild = &routeNode{staticChildren: make(map[string]*routeNode), paramName: paramName}
				}
				node = node.catchAllChild
				break
			}
			if node.paramChild == nil {
				node.paramChild = &routeNode{staticChildren: make(map[string]*routeNode), paramName: paramName}
			}
			node = node.paramChild
			paramIdx++
		} else {
			if node.staticChildren == nil {
				node.staticChildren = make(map[string]*routeNode)
			}
			child, ok := node.staticChildren[part]
			if !ok {
				child = &routeNode{
					staticChildren: make(map[string]*routeNode),
				}
				node.staticChildren[part] = child
			}
			node = child
		}
	}
	node.route = route
}

// pathParam é um par nome/valor capturado durante a busca no trie. A lista é
// montada na pilha e convertida em mapa somente quando uma rota é encontrada.
type pathParam struct {
	name  string
	value string
}

// find busca uma rota dinâmica no trie pelo caminho da requisição.
// Retorna a rota e os parâmetros capturados, ou nil se não encontrar.
func (t *routeTrie) find(path string) (*Route, []pathParam) {
	rest := strings.Trim(path, "/")
	var params []pathParam
	route := findRouteNode(t.root, rest, &params)
	if route == nil {
		return nil, nil
	}
	return route, params
}

// nextSegment separa o primeiro segmento do caminho e devolve o restante já
// normalizado (barras duplas são ignoradas).
func nextSegment(rest string) (segment, remaining string) {
	if index := strings.IndexByte(rest, '/'); index >= 0 {
		return rest[:index], strings.TrimLeft(rest[index+1:], "/")
	}
	return rest, ""
}

// findRouteNode prioriza segmentos estáticos, mas faz backtracking para o
// parâmetro dinâmico quando o ramo estático não leva a uma rota terminal.
// Os parâmetros são acumulados em params e truncados no backtracking.
func findRouteNode(node *routeNode, rest string, params *[]pathParam) *Route {
	if node == nil {
		return nil
	}
	if rest == "" {
		return node.route
	}
	segment, remaining := nextSegment(rest)

	if child := node.staticChildren[segment]; child != nil {
		if route := findRouteNode(child, remaining, params); route != nil {
			return route
		}
	}
	if child := node.paramChild; child != nil {
		mark := len(*params)
		if child.paramName != "" {
			*params = append(*params, pathParam{name: child.paramName, value: segment})
		}
		if route := findRouteNode(child, remaining, params); route != nil {
			return route
		}
		*params = (*params)[:mark]
	}
	if child := node.catchAllChild; child != nil {
		mark := len(*params)
		if child.paramName != "" {
			*params = append(*params, pathParam{name: child.paramName, value: rest})
		}
		if child.route != nil {
			return child.route
		}
		*params = (*params)[:mark]
	}
	return nil
}

// Router gerencia rotas usando indexação por método para busca rápida.
// Rotas estáticas: mapa O(1). Rotas dinâmicas: árvore de segmentos O(M).
type mountedHandler struct {
	prefix  string
	handler http.Handler
}

type routeParamsContextKey struct{}

// staticRouteKey evita a concatenação de strings (e a alocação) da chave de
// rotas estáticas a cada requisição.
type staticRouteKey struct {
	method string
	path   string
}

func routeKey(method, path string) staticRouteKey {
	return staticRouteKey{method: method, path: path}
}

// normalizeRoutePattern colapsa nomes de parâmetro para que /users/{id} e
// /users/{name:int} sejam reconhecidos como o mesmo padrão de rota.
func normalizeRoutePattern(path string) string {
	if !strings.Contains(path, "{") {
		return path
	}
	parts := strings.Split(path, "/")
	for i, part := range parts {
		if strings.HasPrefix(part, "{") && strings.HasSuffix(part, "}") {
			parts[i] = "{}"
		}
	}
	return strings.Join(parts, "/")
}

// registerRoute insere a rota nos índices. Retorna a rota já registrada com o
// mesmo método e padrão normalizado (conflito), ou nil quando inseriu.
func (r *Router) registerRoute(route *Route) *Route {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.registerRouteLocked(route)
}

func (r *Router) registerRouteLocked(route *Route) *Route {
	key := routeKey(route.Method, normalizeRoutePattern(route.Path))
	if existing := r.routeKeys[key]; existing != nil {
		return existing
	}
	r.routeKeys[key] = route
	r.routesByMethod[route.Method] = append(r.routesByMethod[route.Method], route)
	if len(route.PathParams) == 0 {
		r.staticRoutes[routeKey(route.Method, route.Path)] = route
	} else {
		trie, ok := r.routeTries[route.Method]
		if !ok {
			trie = newRouteTrie()
			r.routeTries[route.Method] = trie
		}
		trie.insert(route.Path, route.PathParams, route)
	}
	r.allRoutes = append(r.allRoutes, route)
	return nil
}

func panicDuplicateRoute(method, path string, existing *Route) {
	panic(fmt.Sprintf("gofast: duplicate route %s %s conflicts with %s %s", method, path, existing.Method, existing.Path))
}

type Router struct {
	routesByMethod  map[string][]*Route
	staticRoutes    map[staticRouteKey]*Route
	routeTries      map[string]*routeTrie // trie de rotas dinâmicas por método
	routeKeys       map[staticRouteKey]*Route
	mounts          []mountedHandler
	allRoutes       []*Route
	middleware      []Middleware
	prefix          string
	groupTags       []string
	groupDeps       []Depends
	subRouters      []*Router       // sub-routers criados via Group()
	mergedSubRoutes map[*Router]int // quantidade de rotas já mescladas de cada sub-router
	logger          *slog.Logger
	mu              sync.RWMutex
}

// NewRouter cria um router vazio.
func NewRouter() *Router {
	return &Router{
		routesByMethod: make(map[string][]*Route),
		staticRoutes:   make(map[staticRouteKey]*Route),
		routeTries:     make(map[string]*routeTrie),
		routeKeys:      make(map[staticRouteKey]*Route),
	}
}

// Use registra middlewares aplicados a todas as rotas deste router/grupo.
func (r *Router) Use(mw ...Middleware) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.middleware = append(r.middleware, mw...)
}

// Group cria um sub-router com prefixo e herda os middlewares já registrados.
type GroupOption struct {
	Tags         []string
	Dependencies []Depends
}

func GroupTags(tags ...string) GroupOption { return GroupOption{Tags: tags} }
func GroupDependencies(dependencies ...Depends) GroupOption {
	return GroupOption{Dependencies: dependencies}
}

func (r *Router) Group(prefix string, opts ...GroupOption) *Router {
	r.mu.RLock()
	inherited := append([]Middleware(nil), r.middleware...)
	parentPrefix := r.prefix
	inheritedTags := append([]string(nil), r.groupTags...)
	inheritedDeps := append([]Depends(nil), r.groupDeps...)
	r.mu.RUnlock()
	joined := strings.TrimSuffix(parentPrefix, "/") + "/" + strings.Trim(prefix, "/")
	if joined == "/" {
		joined = ""
	}
	g := NewRouter()
	g.prefix = joined
	g.middleware = inherited
	g.groupTags = inheritedTags
	g.groupDeps = inheritedDeps
	for _, opt := range opts {
		g.groupTags = append(g.groupTags, opt.Tags...)
		g.groupDeps = append(g.groupDeps, opt.Dependencies...)
	}

	r.mu.Lock()
	r.subRouters = append(r.subRouters, g)
	r.mu.Unlock()
	return g
}

func (r *Router) GET(path string, handler any, opts ...any) {
	r.AddRoute(http.MethodGet, path, handler, opts...)
}
func (r *Router) POST(path string, handler any, opts ...any) {
	r.AddRoute(http.MethodPost, path, handler, opts...)
}
func (r *Router) PUT(path string, handler any, opts ...any) {
	r.AddRoute(http.MethodPut, path, handler, opts...)
}
func (r *Router) DELETE(path string, handler any, opts ...any) {
	r.AddRoute(http.MethodDelete, path, handler, opts...)
}

// AddRoute registra uma rota e compila seu HandlerPlan.
// Reflexão ocorre APENAS aqui (no startup), nunca no hot path.
// Um método + padrão já registrado causa panic no startup; compare apenas os
// nomes de parâmetro ({id} e {name} são o mesmo padrão).
func (r *Router) AddRoute(method, path string, handler any, opts ...any) {
	if r.prefix != "" {
		path = strings.TrimSuffix(r.prefix, "/") + "/" + strings.TrimPrefix(path, "/")
		if path == "" {
			path = "/"
		}
	}
	route := &Route{
		Method:          method,
		Path:            path,
		PathPattern:     path,
		StatusCode:      200,
		IncludeInSchema: true,
		Tags:            append([]string(nil), r.groupTags...),
		Dependencies:    append([]Depends(nil), r.groupDeps...),
	}

	// Extrair nomes dos parâmetros de caminho do padrão {param}
	paramNames := extractParamNames(path)
	route.PathParams = paramNames
	route.PathRegex = compilePathRegex(path)

	// Processar opções
	middlewares := append([]Middleware(nil), r.middleware...)
	for _, opt := range opts {
		switch v := opt.(type) {
		case RouteOption:
			if v.StatusCode != 0 {
				route.StatusCode = v.StatusCode
			}
			route.Tags = append(route.Tags, v.Tags...)
			route.Summary = v.Summary
			route.Description = v.Description
			route.OperationID = v.OperationID
			route.Responses = v.Responses
			route.Deprecated = v.Deprecated
			if v.IncludeInSchema {
				route.IncludeInSchema = true
			}
			if v.ExcludeInSchema {
				route.IncludeInSchema = false
			}
			route.ResponseModel = v.ResponseModel
			if v.ResponseModels != nil {
				if route.ResponseModels == nil {
					route.ResponseModels = make(map[int]any, len(v.ResponseModels))
				}
				for status, model := range v.ResponseModels {
					route.ResponseModels[status] = model
				}
			}
			route.Dependencies = append(route.Dependencies, v.Dependencies...)
			route.Security = v.Security
		case Middleware:
			middlewares = append(middlewares, v)
		case func(http.Handler) http.Handler:
			middlewares = append(middlewares, v)
		case WebSocketOptions:
			optsCopy := v
			route.wsOptions = &optsCopy
		case *WebSocketOptions:
			if v != nil {
				optsCopy := *v
				route.wsOptions = &optsCopy
			}
		}
	}
	route.Middleware = middlewares

	// Compilar o HandlerPlan e a cadeia de middlewares uma única vez.
	route.rawHandler = handler
	route.Plan = compileHandler(handler, route)
	route.compiledHandler = compileRouteHTTPHandler(route)

	// Duplicatas são erro de programação: falham no startup em vez de deixar
	// a última rota sobrescrever silenciosamente a primeira.
	if existing := r.registerRoute(route); existing != nil {
		panicDuplicateRoute(method, path, existing)
	}
}

// compileHandler inspeciona a assinatura do handler uma vez e produz um
// HandlerPlan com binders pré-compilados. Zero reflexão no hot path.
func compileHandler(handler any, route *Route) *HandlerPlan {
	plan := &HandlerPlan{
		Method:          route.Method,
		Path:            route.Path,
		PathPattern:     route.PathPattern,
		PathParams:      route.PathParams,
		StatusCode:      route.StatusCode,
		Tags:            route.Tags,
		Summary:         route.Summary,
		Description:     route.Description,
		Deprecated:      route.Deprecated,
		IncludeInSchema: route.IncludeInSchema,
		ResponseModel:   route.ResponseModel,
		ResponseModels:  route.ResponseModels,
		Dependencies:    route.Dependencies,
		Middleware:      route.Middleware,
		Security:        route.Security,
	}

	// Metadados declarativos (query/path/header/cookie + corpo JSON) são
	// inferidos uma única vez, no registro da rota, para o OpenAPI.
	params, body := handlerParamMetadata(handler, route)
	plan.Parameters = params
	plan.RequestBody = body
	route.Parameters = params
	route.RequestBody = body

	// Validar a assinatura do handler e criar a função de execução
	plan.Handler = buildHandlerFunc(handler, route)

	return plan
}

// buildHandlerFunc cria uma HandlerFunc a partir de um handler any.
// Usa type assertion direta (idiomático em Go, sem reflection falso).
func buildHandlerFunc(handler any, route *Route) HandlerFunc {
	switch h := handler.(type) {
	case func(*Context) (any, error):
		return h
	case func(*Context, map[string]any) (any, error):
		return func(ctx *Context) (any, error) {
			var body map[string]any
			if err := ctx.JSON(&body); err != nil {
				return nil, newBodyValidationError(err)
			}
			return h(ctx, body)
		}
	case func(*Context, []any) (any, error):
		return func(ctx *Context) (any, error) {
			var body []any
			if err := ctx.JSON(&body); err != nil {
				return nil, newBodyValidationError(err)
			}
			return h(ctx, body)
		}
	case func(*Context, string) (any, error):
		name := "arg0"
		if len(route.PathParams) > 0 {
			name = route.PathParams[0]
		}
		return func(ctx *Context) (any, error) {
			val := ctx.Param(name)
			if val == "" {
				val = ctx.Query(name)
			}
			return h(ctx, val)
		}
	case func(*Context, int) (any, error):
		name := "arg0"
		if len(route.PathParams) > 0 {
			name = route.PathParams[0]
		}
		return func(ctx *Context) (any, error) {
			valStr := ctx.Param(name)
			if valStr == "" {
				valStr = ctx.Query(name)
			}
			val, err := strconv.Atoi(valStr)
			if err != nil {
				return nil, &ValidationError{Errors: []ValidationErrorDetail{{Location: []string{"path", name}, Field: name, Code: "type_error.integer", Message: "value must be an integer", Rejected: valStr}}}
			}
			return h(ctx, val)
		}
	case func(*Context, *string) (any, error):
		name := "arg0"
		if len(route.PathParams) > 0 {
			name = route.PathParams[0]
		}
		return func(ctx *Context) (any, error) {
			val := ctx.Param(name)
			if val == "" {
				val = ctx.Query(name)
			}
			if val == "" {
				return h(ctx, nil)
			}
			return h(ctx, &val)
		}
	case func(*Context, any) (any, error):
		return func(ctx *Context) (any, error) {
			var instance any
			if err := ctx.JSON(&instance); err != nil {
				return nil, newBodyValidationError(err)
			}
			return h(ctx, instance)
		}
	default:
		// Structs de entrada tipadas são decodificadas pelo encoding/json.
		// O caminho de execução usa reflect.Call apenas para assinaturas não
		// cobertas pelas formas comuns acima; não existe análise de tipos repetida.
		if typed := compileDynamicHandler(handler, route); typed != nil {
			return typed
		}
		return func(ctx *Context) (any, error) {
			return nil, fmt.Errorf("handler signature not supported: %T", handler)
		}
	}
}

// compileTypedStructHandler aceita func(*Context, T) (any, error) e
// func(*Context, *T) (any, error), quando T é struct. A assinatura é validada
// no startup; a decodificação JSON e chamada tipada ocorrem por requisição.
func compileTypedStructHandler(handler any) HandlerFunc {
	fn := reflect.ValueOf(handler)
	if !fn.IsValid() || fn.Kind() != reflect.Func {
		return nil
	}
	t := fn.Type()
	if t.NumIn() != 2 || t.In(0) != reflect.TypeOf((*Context)(nil)) || t.NumOut() != 2 {
		return nil
	}
	errType := reflect.TypeOf((*error)(nil)).Elem()
	if !t.Out(1).Implements(errType) {
		return nil
	}
	bodyType := t.In(1)
	pointerInput := bodyType.Kind() == reflect.Ptr
	valueType := bodyType
	if pointerInput {
		valueType = bodyType.Elem()
	}
	if valueType.Kind() != reflect.Struct {
		return nil
	}
	bodyPlan := compileBodyValidationPlan(valueType)
	return func(ctx *Context) (any, error) {
		value := reflect.New(valueType)
		raw, err := decodeJSONBody(ctx, value.Interface())
		if err != nil {
			return nil, newBodyValidationError(err)
		}
		if err := bodyPlan.validate(raw, value.Elem()); err != nil {
			return nil, err
		}
		if validator, ok := value.Interface().(interface{ Validate() error }); ok {
			if err := validator.Validate(); err != nil {
				return nil, &ValidationError{Errors: []ValidationErrorDetail{{Location: []string{"body"}, Code: "value_error", Message: err.Error()}}}
			}
		}
		arg := value.Elem()
		if pointerInput {
			arg = value
		}
		results := fn.Call([]reflect.Value{reflect.ValueOf(ctx), arg})
		if err := reflectedError(results[1]); err != nil {
			return nil, err
		}
		if isNilable(results[0].Kind()) && results[0].IsNil() {
			return nil, nil
		}
		return results[0].Interface(), nil
	}
}

func dependencyReflectType(dependency any) reflect.Type {
	if dependency == nil {
		return nil
	}
	if typ, ok := dependency.(reflect.Type); ok {
		return typ
	}
	valueType := reflect.TypeOf(dependency)
	if valueType.Kind() == reflect.Func && valueType.NumOut() > 0 {
		return valueType.Out(0)
	}
	return valueType
}

func routeDeclaresDependency(route *Route, typ reflect.Type) bool {
	for _, dependency := range route.Dependencies {
		if dependencyReflectType(dependency.Dependency) == typ {
			return true
		}
	}
	return false
}

// routeHandlerConsumesDependency evita resolver duas vezes um provider Transient
// quando a mesma dependência está declarada na rota e é parâmetro do handler.
func routeHandlerConsumesDependency(route *Route, typ reflect.Type) bool {
	if route == nil || route.rawHandler == nil || typ == nil {
		return false
	}
	handlerType := reflect.TypeOf(route.rawHandler)
	if handlerType.Kind() != reflect.Func {
		return false
	}
	for i := 1; i < handlerType.NumIn(); i++ {
		if handlerType.In(i) == typ {
			return true
		}
	}
	return false
}

// compileDynamicHandler monta uma assinatura tipada com contexto, dependências
// explicitadas em RouteOption/GroupOption, structs de parâmetros
// (query/path/header/cookie) e structs/mapas/slices como body JSON.
// Toda a análise de tipos ocorre no startup; o hot path apenas vincula dados.
func compileDynamicHandler(handler any, route *Route) HandlerFunc {
	fn := reflect.ValueOf(handler)
	if !fn.IsValid() || fn.Kind() != reflect.Func {
		return nil
	}
	t := fn.Type()
	if t.NumIn() < 1 || t.In(0) != reflect.TypeOf((*Context)(nil)) || t.NumOut() < 1 || t.NumOut() > 2 {
		return nil
	}
	errType := reflect.TypeOf((*error)(nil)).Elem()
	if t.NumOut() == 2 && !t.Out(1).Implements(errType) {
		return nil
	}
	if t.NumOut() == 1 && t.Out(0).Implements(errType) {
		return nil
	}

	type dynamicArg struct {
		dependency bool
		params     *paramStructPlan
		body       bool
		bodyPlan   *bodyValidationPlan
		baseType   reflect.Type
		pointer    bool
		scalarName string
	}

	argsPlan := make([]dynamicArg, t.NumIn())
	pathParamIndex := 0
	bodySeen := false
	unsupported := ""

	for i := 1; i < t.NumIn(); i++ {
		paramType := t.In(i)
		if routeDeclaresDependency(route, paramType) {
			argsPlan[i] = dynamicArg{dependency: true}
			continue
		}

		baseType := paramType
		pointer := baseType.Kind() == reflect.Ptr
		if pointer {
			baseType = baseType.Elem()
		}

		if baseType.Kind() == reflect.Struct {
			if plan := compileParamStruct(baseType); plan != nil {
				if plan.hasForm {
					if bodySeen {
						unsupported = "only one request body parameter is supported"
						break
					}
					bodySeen = true
				}
				argsPlan[i] = dynamicArg{params: plan, baseType: baseType, pointer: pointer}
				continue
			}
		}

		switch baseType.Kind() {
		case reflect.Struct, reflect.Map, reflect.Slice, reflect.Interface:
			if bodySeen {
				unsupported = "only one request body parameter is supported"
				break
			}
			argsPlan[i] = dynamicArg{body: true, baseType: baseType, pointer: pointer, bodyPlan: compileBodyValidationPlan(baseType)}
			bodySeen = true
			continue
		}
		if unsupported != "" {
			break
		}

		if !isScalarKind(baseType.Kind()) {
			unsupported = fmt.Sprintf("unsupported handler parameter type %s", paramType)
			break
		}

		name := fmt.Sprintf("arg%d", i-1)
		if pathParamIndex < len(route.PathParams) {
			name = route.PathParams[pathParamIndex]
			pathParamIndex++
		}
		argsPlan[i] = dynamicArg{baseType: baseType, pointer: pointer, scalarName: name}
	}

	if unsupported != "" {
		message := unsupported
		return func(ctx *Context) (any, error) {
			return nil, errors.New(message)
		}
	}

	return func(ctx *Context) (any, error) {
		args := make([]reflect.Value, len(argsPlan))
		args[0] = reflect.ValueOf(ctx)
		for i := 1; i < len(argsPlan); i++ {
			arg := argsPlan[i]
			switch {
			case arg.dependency:
				dependency, err := ctx.Resolve(t.In(i))
				if err != nil {
					return nil, err
				}
				value := reflect.ValueOf(dependency)
				if !value.IsValid() || !value.Type().AssignableTo(t.In(i)) {
					return nil, fmt.Errorf("dependency %s is not assignable to handler parameter", t.In(i))
				}
				args[i] = value
			case arg.params != nil:
				value, err := bindParamStruct(ctx, arg.params)
				if err != nil {
					return nil, err
				}
				if arg.pointer {
					args[i] = value.Addr()
				} else {
					args[i] = value
				}
			case arg.body:
				value := reflect.New(arg.baseType)
				raw, err := decodeJSONBody(ctx, value.Interface())
				if err != nil {
					return nil, newBodyValidationError(err)
				}
				if err := arg.bodyPlan.validate(raw, value.Elem()); err != nil {
					return nil, err
				}
				if validator, ok := value.Interface().(interface{ Validate() error }); ok {
					if err := validator.Validate(); err != nil {
						return nil, &ValidationError{Errors: []ValidationErrorDetail{{Location: []string{"body"}, Code: "value_error", Message: err.Error()}}}
					}
				}
				if arg.pointer {
					args[i] = value
				} else {
					args[i] = value.Elem()
				}
			default:
				value := ctx.Param(arg.scalarName)
				if value == "" {
					value = ctx.Query(arg.scalarName)
				}
				parsed, err := parseScalarValue(value, arg.baseType)
				if err != nil {
					return nil, &ValidationError{Errors: []ValidationErrorDetail{{Location: []string{ParamInPath, arg.scalarName}, Field: arg.scalarName, Code: "type_error", Message: err.Error(), Rejected: value}}}
				}
				if arg.pointer {
					ptr := reflect.New(arg.baseType)
					ptr.Elem().Set(parsed)
					args[i] = ptr
				} else {
					args[i] = parsed
				}
			}
		}

		results := fn.Call(args)
		if t.NumOut() == 2 {
			if err := reflectedError(results[1]); err != nil {
				return nil, err
			}
			if isNilable(results[0].Kind()) && results[0].IsNil() {
				return nil, nil
			}
			return results[0].Interface(), nil
		}
		if results[0].Type().Implements(errType) {
			if err := reflectedError(results[0]); err != nil {
				return nil, err
			}
			return nil, nil
		}
		if isNilable(results[0].Kind()) && results[0].IsNil() {
			return nil, nil
		}
		return results[0].Interface(), nil
	}
}

func isScalarKind(kind reflect.Kind) bool {
	switch kind {
	case reflect.String, reflect.Bool,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return true
	default:
		return false
	}
}

func parseScalarValue(raw string, typ reflect.Type) (reflect.Value, error) {
	value := reflect.New(typ).Elem()
	switch typ.Kind() {
	case reflect.String:
		value.SetString(raw)
	case reflect.Bool:
		parsed, err := strconv.ParseBool(raw)
		if err != nil {
			return reflect.Value{}, err
		}
		value.SetBool(parsed)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		parsed, err := strconv.ParseInt(raw, 10, typ.Bits())
		if err != nil {
			return reflect.Value{}, err
		}
		value.SetInt(parsed)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		parsed, err := strconv.ParseUint(raw, 10, typ.Bits())
		if err != nil {
			return reflect.Value{}, err
		}
		value.SetUint(parsed)
	case reflect.Float32, reflect.Float64:
		parsed, err := strconv.ParseFloat(raw, typ.Bits())
		if err != nil {
			return reflect.Value{}, err
		}
		value.SetFloat(parsed)
	default:
		return reflect.Value{}, fmt.Errorf("unsupported scalar kind %s", typ.Kind())
	}
	return value, nil
}

// mergeSubRouters mescla, de forma idempotente, as rotas dos sub-routers
// criados via Group() nas estruturas de índice deste router. Apenas rotas
// ainda não mescladas são inseridas, então chamadas repetidas de Handler()
// ou OpenAPIPaths() não duplicam entradas.
func (r *Router) mergeSubRouters() {
	r.mu.RLock()
	subs := append([]*Router(nil), r.subRouters...)
	r.mu.RUnlock()

	// Mesclar primeiro os sub-routers de cada grupo (groups aninhados).
	for _, sub := range subs {
		sub.mergeSubRouters()
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.mergedSubRoutes == nil {
		r.mergedSubRoutes = make(map[*Router]int)
	}
	for _, sub := range subs {
		sub.mu.RLock()
		start := r.mergedSubRoutes[sub]
		total := len(sub.allRoutes)
		if start > total {
			start = total
		}
		routes := append([]*Route(nil), sub.allRoutes[start:]...)
		sub.mu.RUnlock()

		for _, route := range routes {
			if existing := r.registerRouteLocked(route); existing != nil {
				panicDuplicateRoute(route.Method, route.Path, existing)
			}
		}
		r.mergedSubRoutes[sub] = total
	}
}

// SetLogger define o logger usado por handlers, tarefas e erros do router.
// Deve ser chamado na montagem do handler, antes de servir requisições.
func (r *Router) SetLogger(logger *slog.Logger) {
	r.mu.Lock()
	r.setLoggerLocked(logger)
	r.mu.Unlock()
}

func (r *Router) setLoggerLocked(logger *slog.Logger) {
	r.logger = logger
	for _, route := range r.allRoutes {
		route.logger = logger
	}
	for _, sub := range r.subRouters {
		sub.setLoggerLocked(logger)
	}
}

// Handler retorna o http.Handler para o router. A cadeia de middlewares de rota
// já foi compilada em AddRoute/Include; middlewares globais são aplicados uma vez.
func (r *Router) Handler(globalMiddleware []Middleware) http.Handler {
	// Mesclar rotas de sub-routers (criados via Group()) nas estruturas de
	// índice do router pai. Idempotente: chamadas repetidas não duplicam rotas.
	r.mergeSubRouters()
	// Rotas trazidas pelos sub-routers precisam receber o logger atual.
	r.mu.Lock()
	for _, route := range r.allRoutes {
		route.logger = r.logger
	}
	r.mu.Unlock()

	handler := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		method, path := req.Method, req.URL.Path
		var selectedRoute *Route
		var selectedParams []pathParam
		var selectedMount *mountedHandler
		var allowed []string

		r.mu.RLock()
		if route := r.staticRoutes[routeKey(method, path)]; route != nil {
			selectedRoute = route
		}
		if selectedRoute == nil && strings.EqualFold(req.Header.Get("Upgrade"), "websocket") {
			selectedRoute = r.staticRoutes[routeKey("WEBSOCKET", path)]
		}
		if selectedRoute == nil {
			if trie := r.routeTries[method]; trie != nil {
				selectedRoute, selectedParams = trie.find(path)
			}
		}
		// net/http convention: GET routes also answer HEAD; the body is
		// suppressed while headers and status are preserved.
		if selectedRoute == nil && method == http.MethodHead {
			selectedRoute = r.staticRoutes[routeKey(http.MethodGet, path)]
			if selectedRoute == nil {
				if trie := r.routeTries[http.MethodGet]; trie != nil {
					selectedRoute, selectedParams = trie.find(path)
				}
			}
		}
		if selectedRoute == nil && strings.EqualFold(req.Header.Get("Upgrade"), "websocket") {
			if trie := r.routeTries["WEBSOCKET"]; trie != nil {
				selectedRoute, selectedParams = trie.find(path)
			}
		}

		// Mounts usam o prefixo mais específico e removem o prefixo antes de delegar.
		if selectedRoute == nil {
			for i := range r.mounts {
				m := &r.mounts[i]
				if (path == m.prefix || strings.HasPrefix(path, strings.TrimSuffix(m.prefix, "/")+"/")) &&
					(selectedMount == nil || len(m.prefix) > len(selectedMount.prefix)) {
					copy := *m
					selectedMount = &copy
				}
			}
		}

		// Diferenciar caminho inexistente (404) de método não permitido (405).
		// A verificação acontece mesmo quando existe um mount candidato: um
		// mount catch-all (ex.: "/") não deve transformar um 405 legítimo em
		// 404 ao delegar a requisição.
		if selectedRoute == nil {
			for candidate := range r.routesByMethod {
				if candidate == method || candidate == "WEBSOCKET" || candidate == "MOUNT" {
					continue
				}
				matched := r.staticRoutes[routeKey(candidate, path)] != nil
				if !matched && r.routeTries[candidate] != nil {
					matchedRoute, _ := r.routeTries[candidate].find(path)
					matched = matchedRoute != nil
				}
				if matched {
					allowed = append(allowed, candidate)
				}
			}
		}
		r.mu.RUnlock()

		if selectedRoute != nil {
			if method == http.MethodHead && selectedRoute.Method == http.MethodGet {
				r.executeRoute(selectedRoute, selectedParams, headResponseWriter{ResponseWriter: w}, req)
			} else {
				r.executeRoute(selectedRoute, selectedParams, w, req)
			}
			return
		}
		// OPTIONS automático: quando o caminho existe em outro método mas não há
		// rota OPTIONS explícita, responder 204 com Allow em vez de 405. Rotas
		// OPTIONS explícitas continuam tendo precedência (selectedRoute).
		if method == http.MethodOptions && len(allowed) > 0 {
			if containsString(allowed, http.MethodGet) && !containsString(allowed, http.MethodHead) {
				allowed = append(allowed, http.MethodHead)
			}
			if !containsString(allowed, http.MethodOptions) {
				allowed = append(allowed, http.MethodOptions)
			}
			w.Header().Set("Allow", strings.Join(allowed, ", "))
			w.WriteHeader(http.StatusNoContent)
			return
		}
		// 405 tem precedência sobre mounts: se o caminho existe em outro método,
		// responder 405 é mais informativo do que delegar ao catch-all.
		if len(allowed) > 0 {
			if containsString(allowed, http.MethodGet) && !containsString(allowed, http.MethodHead) {
				allowed = append(allowed, http.MethodHead)
			}
			if !containsString(allowed, http.MethodOptions) {
				allowed = append(allowed, http.MethodOptions)
			}
			w.Header().Set("Allow", strings.Join(allowed, ", "))
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusMethodNotAllowed)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "method not allowed"})
			return
		}
		if selectedMount != nil {
			clone := req.Clone(req.Context())
			u := *req.URL
			u.Path = strings.TrimPrefix(path, selectedMount.prefix)
			if u.Path == "" {
				u.Path = "/"
			}
			if !strings.HasPrefix(u.Path, "/") {
				u.Path = "/" + u.Path
			}
			clone.URL = &u
			setRouteInfo(clone, "MOUNT", strings.TrimSuffix(selectedMount.prefix, "/")+"/*")
			selectedMount.handler.ServeHTTP(w, clone)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
	})

	var h http.Handler = handler
	for i := len(globalMiddleware) - 1; i >= 0; i-- {
		h = globalMiddleware[i](h)
	}
	return h
}

type headResponseWriter struct{ http.ResponseWriter }

func (w headResponseWriter) Write(body []byte) (int, error) { return len(body), nil }

// routeHTTPHandler é a cadeia final de uma rota. Recebe os parâmetros de path
// já resolvidos, evitando uma alocação de contexto por requisição.
type routeHTTPHandler func(http.ResponseWriter, *http.Request, []pathParam)

func compileRouteHTTPHandler(route *Route) routeHTTPHandler {
	direct := func(w http.ResponseWriter, req *http.Request, params []pathParam) {
		ctx := NewContext(req.Context(), req, w)
		ctx.di = route.di
		ctx.params = params
		ctx.logger = route.logger
		defer func() {
			// Commit/flush somente quando existirem tarefas pós-resposta. Para
			// respostas comuns, preserva o buffering do net/http e Content-Length.
			if ctx.hasBackgroundTasks() {
				if flusher, ok := w.(http.Flusher); ok {
					flusher.Flush()
				}
			}
			ctx.runBackgroundTasks()
			ctx.runCleanups()
		}()

		if route.Method == "WEBSOCKET" {
			handler, ok := route.rawHandler.(WebSocketHandler)
			if !ok {
				if plain, ok2 := route.rawHandler.(func(*WebSocketConn) error); ok2 {
					handler = WebSocketHandler(plain)
					ok = true
				}
			}
			if !ok {
				http.Error(w, "unsupported websocket handler", http.StatusNotImplemented)
				return
			}
			var wsOpts WebSocketOptions
			if route.wsOptions != nil {
				wsOpts = *route.wsOptions
			}
			conn, err := UpgradeWebSocketWithOptions(w, req, wsOpts)
			if err != nil {
				if errors.Is(err, ErrWebSocketOriginRejected) {
					http.Error(w, "websocket origin rejected", http.StatusForbidden)
					return
				}
				http.Error(w, "websocket upgrade failed", http.StatusBadRequest)
				return
			}
			defer conn.Close()
			if err := handler(conn); err != nil {
				ctx.logWarn("GoFastAPI websocket handler failed", "error", err)
			}
			return
		}

		if route.Plan == nil || route.Plan.Handler == nil {
			http.Error(w, `{"error":"handler not implemented"}`, http.StatusNotImplemented)
			return
		}
		for _, dependency := range route.Dependencies {
			dependencyType := dependencyReflectType(dependency.Dependency)
			if dependencyType == nil || routeHandlerConsumesDependency(route, dependencyType) {
				continue
			}
			if _, depErr := ctx.Resolve(dependencyType); depErr != nil {
				renderRouteError(ctx, w, depErr)
				return
			}
		}
		result, err := route.Plan.Handler(ctx)
		if err != nil {
			if route.errorHandler != nil && route.errorHandler(ctx, err) {
				return
			}
			renderRouteError(ctx, w, err)
			return
		}
		if result == nil {
			if route.StatusCode != http.StatusOK {
				w.WriteHeader(route.StatusCode)
			}
			return
		}
		switch response := result.(type) {
		case Response:
			if err := response.Render(w); err != nil {
				ctx.logWarn("GoFastAPI response render failed", "error", err)
			}
		case SSEResponse:
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("Connection", "keep-alive")
			w.WriteHeader(http.StatusOK)
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			if err := response.Render(w); err != nil {
				ctx.logWarn("GoFastAPI SSE failed", "error", err)
			}
		case StreamingResponse:
			contentType := response.contentType
			if contentType == "" {
				contentType = "application/octet-stream"
			}
			w.Header().Set("Content-Type", contentType)
			w.WriteHeader(http.StatusOK)
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			if err := response.Render(w); err != nil {
				ctx.logWarn("GoFastAPI stream failed", "error", err)
			}
		default:
			// Serializa direto no writer: evita alocar BaseResponse/JSONResponse
			// para handlers que retornam dados brutos.
			body, err := json.Marshal(result)
			if err != nil {
				ctx.logWarn("GoFastAPI JSON render failed", "error", err)
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":"failed to serialize response"}`))
				return
			}
			w.Header().Set("Content-Type", MediaTypeJSON)
			w.WriteHeader(route.StatusCode)
			if _, err := w.Write(body); err != nil {
				ctx.logWarn("GoFastAPI JSON render failed", "error", err)
			}
		}
	}

	if len(route.Middleware) == 0 {
		return direct
	}

	// Rotas com middleware transportam os parâmetros pelo contexto, pois a
	// cadeia de middleware só enxerga http.Request.
	base := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var params []pathParam
		if p, ok := req.Context().Value(routeParamsContextKey{}).([]pathParam); ok {
			params = p
		}
		direct(w, req, params)
	})
	var chained http.Handler = base
	for i := len(route.Middleware) - 1; i >= 0; i-- {
		chained = route.Middleware[i](chained)
	}
	return func(w http.ResponseWriter, req *http.Request, params []pathParam) {
		if params != nil {
			req = req.WithContext(context.WithValue(req.Context(), routeParamsContextKey{}, params))
		}
		chained.ServeHTTP(w, req)
	}
}

func renderRouteError(ctx *Context, w http.ResponseWriter, err error) {
	var httpErr *HTTPError
	if errors.As(err, &httpErr) {
		for k, v := range httpErr.Headers {
			w.Header().Set(k, v)
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(httpErr.Status)
		payload := map[string]any{"status": "error", "code": httpErr.Code, "message": httpErr.Message}
		if httpErr.Details != nil {
			payload["details"] = httpErr.Details
		}
		_ = json.NewEncoder(w).Encode(payload)
		return
	}
	var validationErr *ValidationError
	if errors.As(err, &validationErr) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(w).Encode(map[string]any{"detail": validationErr.Errors})
		return
	}
	// Não expor a causa interna ao cliente.
	ctx.logError("GoFastAPI handler error", "error", err, "path", ctx.Path())
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusInternalServerError)
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "error", "message": "internal server error"})
}

// executeRoute injeta os parâmetros do path e despacha a cadeia pré-compilada.
func (r *Router) executeRoute(route *Route, params []pathParam, w http.ResponseWriter, req *http.Request) {
	setRouteInfo(req, route.Method, route.Path)
	if route.compiledHandler == nil {
		route.compiledHandler = compileRouteHTTPHandler(route)
	}
	route.compiledHandler(w, req, params)
}

// OpenAPIPaths retorna os caminhos OpenAPI do router. Os schemas são gerados
// com um registro descartável; use App.OpenAPI() para obter os componentes.
func (r *Router) OpenAPIPaths() map[string]any {
	return r.openAPIPathsWithRegistry(newSchemaRegistry())
}

func (r *Router) openAPIPathsWithRegistry(reg *schemaRegistry) map[string]any {
	if reg == nil {
		reg = newSchemaRegistry()
	}
	r.mergeSubRouters()

	r.mu.RLock()
	defer r.mu.RUnlock()

	paths := make(map[string]any)
	for _, route := range r.allRoutes {
		if !route.IncludeInSchema {
			continue
		}
		pathItem, ok := paths[route.Path].(map[string]any)
		if !ok {
			pathItem = make(map[string]any)
		}
		operation := map[string]any{
			"summary":     route.Summary,
			"description": route.Description,
			"responses":   routeOpenAPIResponses(reg, route),
		}
		if params := ensurePathParameters(routeOpenAPIParameters(reg, route.Parameters), route.PathParams); len(params) > 0 {
			operation["parameters"] = params
		}
		if route.RequestBody != nil {
			mediaType := route.RequestBody.MediaType
			if mediaType == "" {
				mediaType = MediaTypeJSON
			}
			schema := reg.schemaFor(route.RequestBody.Type)
			if route.RequestBody.Form != nil {
				schema = formBodySchema(reg, route.RequestBody.Form)
			}
			operation["requestBody"] = map[string]any{
				"required": route.RequestBody.Required,
				"content": map[string]any{
					mediaType: map[string]any{"schema": schema},
				},
			}
		}
		if route.OperationID != "" {
			operation["operationId"] = route.OperationID
		}
		if route.Tags != nil {
			operation["tags"] = route.Tags
		}
		if route.Deprecated {
			operation["deprecated"] = true
		}
		if route.Security != nil {
			securityList := make([]any, len(route.Security))
			for i, s := range route.Security {
				m := make(map[string]any)
				for k, v := range s {
					m[k] = v
				}
				securityList[i] = m
			}
			operation["security"] = securityList
		}
		if route.Method != "WEBSOCKET" && route.Method != "MOUNT" {
			pathItem[strings.ToLower(route.Method)] = operation
			paths[route.Path] = pathItem
		}
	}
	return paths
}

// WebSocket registra uma rota de WebSocket no router.
//
// Rotas WebSocket são excluídas do OpenAPI 3.1 por decisão de projeto: o
// padrão não representa upgrade de protocolo. Elas permanecem disponíveis em
// RoutePaths e na CLI.
func (r *Router) AddWebSocket(path string, handler any, opts ...any) {
	r.AddRoute("WEBSOCKET", path, handler, opts...)
}

// Include inclui as rotas de outro router. Sem opções, inclui o router sem prefixo.
func (r *Router) Include(router *Router, opts ...IncludeOption) {
	if router == nil || router == r {
		return
	}
	router.mergeSubRouters()
	router.mu.RLock()
	source := append([]*Route(nil), router.allRoutes...)
	router.mu.RUnlock()
	if len(opts) == 0 {
		opts = []IncludeOption{{}}
	}
	for _, opt := range opts {
		for _, route := range source {
			newRoute := *route
			newRoute.Path = strings.TrimSuffix(opt.Prefix, "/") + route.Path
			if newRoute.Path == "" {
				newRoute.Path = "/"
			}
			newRoute.PathPattern = newRoute.Path
			newRoute.PathParams = extractParamNames(newRoute.Path)
			newRoute.PathRegex = compilePathRegex(newRoute.Path)
			newRoute.Tags = append(append([]string(nil), route.Tags...), opt.Tags...)
			newRoute.Dependencies = append(append([]Depends(nil), route.Dependencies...), opt.Dependencies...)
			newRoute.compiledHandler = compileRouteHTTPHandler(&newRoute)
			// Include é idempotente: rotas já presentes são ignoradas em vez de
			// duplicadas ou sobrescritas.
			_ = r.registerRoute(&newRoute)
		}
	}
}

// extractParamNames extrai os nomes dos parâmetros de caminho de um padrão {param}.
func extractParamNames(path string) []string {
	var paramNames []string
	parts := strings.Split(path, "/")
	for _, part := range parts {
		if strings.HasPrefix(part, "{") && strings.HasSuffix(part, "}") {
			paramName := part[1 : len(part)-1]
			if idx := strings.Index(paramName, ":"); idx > 0 {
				paramName = paramName[:idx]
			}
			paramNames = append(paramNames, paramName)
		}
	}
	return paramNames
}

// compilePathRegex compila a expressão regular de um caminho de rota.
// Extraído para reutilização entre AddRoute e Include.
func compilePathRegex(path string) *regexp.Regexp {
	var paramNames []string
	regexStr := "^"
	parts := strings.Split(path, "/")
	for i, part := range parts {
		if i > 0 {
			regexStr += "/"
		}
		if strings.HasPrefix(part, "{") && strings.HasSuffix(part, "}") {
			paramName := part[1 : len(part)-1]
			if idx := strings.Index(paramName, ":"); idx > 0 {
				paramName = paramName[:idx]
				regexStr += "(?P<" + paramName + ">.+)"
			} else {
				regexStr += "(?P<" + paramName + ">[^/]+)"
			}
			paramNames = append(paramNames, paramName)
		} else {
			regexStr += regexp.QuoteMeta(part)
		}
	}
	regexStr += "$"
	return regexp.MustCompile(regexStr)
}

// Mount monta um http.Handler em um caminho.
func (r *Router) Mount(path string, h http.Handler) {
	if h == nil {
		return
	}
	path = "/" + strings.Trim(path, "/")
	if path == "/" {
		path = "/"
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.mounts = append(r.mounts, mountedHandler{prefix: path, handler: h})
	r.allRoutes = append(r.allRoutes, &Route{Method: "MOUNT", Path: path, mountHandler: h, IncludeInSchema: false})
}

// Mount representa um ponto de montagem (usado internamente).
type Mount struct {
	Path    string
	Handler http.Handler
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
