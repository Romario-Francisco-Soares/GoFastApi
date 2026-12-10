package gofast

import (
	"io/fs"
	"net/http"
	"os"
	"path"
	"strings"
)

// StaticFiles cria um handler seguro para servir arquivos estáticos a partir de
// um diretório. O acesso é confinado ao diretório raiz (inclusive symlinks) via
// os.Root, listagens de diretório são desabilitadas e respostas recebem
// X-Content-Type-Options: nosniff.
//
// O Root mantém um handle aberto para o diretório; chame Close quando o
// handler não for mais usado (especialmente em testes no Windows, onde o
// handle impede a remoção do diretório).
type StaticFiles struct {
	fileServer http.Handler
	root       *os.Root
	fsys       fs.FS
}

// NewStaticFiles cria um handler de arquivos estáticos. Por compatibilidade,
// erros ao abrir o diretório são silenciados e o handler responde 404. Use
// NewStaticFilesChecked para detectar a falha.
func NewStaticFiles(directory string) *StaticFiles {
	files, err := NewStaticFilesChecked(directory)
	if err != nil {
		return &StaticFiles{}
	}
	return files
}

// NewStaticFilesChecked cria um handler de arquivos estáticos e devolve o erro
// ao abrir o diretório. Em caso de erro, o handler retornado é nil.
func NewStaticFilesChecked(directory string) (*StaticFiles, error) {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, err
	}
	fsys := root.FS()
	return &StaticFiles{fileServer: http.FileServerFS(fsys), root: root, fsys: fsys}, nil
}

// Close libera o handle do diretório raiz.
func (s *StaticFiles) Close() error {
	if s == nil || s.root == nil {
		return nil
	}
	err := s.root.Close()
	s.root = nil
	s.fileServer = nil
	s.fsys = nil
	return err
}

// ServeHTTP implementa http.Handler.
func (s *StaticFiles) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s == nil || s.fileServer == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")

	clean := path.Clean("/" + r.URL.Path)
	name := strings.TrimPrefix(clean, "/")
	if name == "" {
		name = "."
	}

	// Sem index.html/index.htm não há listagem de diretório: 404.
	if info, err := fs.Stat(s.fsys, name); err == nil && info.IsDir() {
		if !hasIndexFile(s.fsys, name) {
			http.NotFound(w, r)
			return
		}
	}

	clone := r.Clone(r.Context())
	u := *r.URL
	u.Path = clean
	clone.URL = &u
	s.fileServer.ServeHTTP(w, clone)
}

func hasIndexFile(fsys fs.FS, dir string) bool {
	for _, index := range []string{"index.html", "index.htm"} {
		if info, err := fs.Stat(fsys, path.Join(dir, index)); err == nil && !info.IsDir() {
			return true
		}
	}
	return false
}
