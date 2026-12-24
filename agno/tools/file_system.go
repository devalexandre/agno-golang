package tools

import (
	"io/fs"
	"os"
	"path/filepath"
)

// fileSystem is what FileTool needs from the place where the files are.
type fileSystem interface {
	Stat(name string) (os.FileInfo, error)
	OpenFile(name string, flag int, perm os.FileMode) (*os.File, error)
	ReadFile(name string) ([]byte, error)
	ReadDir(name string) ([]os.DirEntry, error)
	Walk(root string, fn filepath.WalkFunc) error
	MkdirAll(name string, perm os.FileMode) error
	Remove(name string) error
	RemoveAll(name string) error
}

// hostFiles is the whole file system.
type hostFiles struct{}

func (hostFiles) Stat(name string) (os.FileInfo, error) { return os.Stat(name) }
func (hostFiles) OpenFile(name string, flag int, perm os.FileMode) (*os.File, error) {
	return os.OpenFile(name, flag, perm)
}
func (hostFiles) ReadFile(name string) ([]byte, error)         { return os.ReadFile(name) }
func (hostFiles) ReadDir(name string) ([]os.DirEntry, error)   { return os.ReadDir(name) }
func (hostFiles) Walk(root string, fn filepath.WalkFunc) error { return filepath.Walk(root, fn) }
func (hostFiles) MkdirAll(name string, perm os.FileMode) error { return os.MkdirAll(name, perm) }
func (hostFiles) Remove(name string) error                     { return os.Remove(name) }
func (hostFiles) RemoveAll(name string) error                  { return os.RemoveAll(name) }

// rootFiles is one directory. os.Root refuses the names that lead outside of it.
type rootFiles struct{ *os.Root }

func (r rootFiles) ReadDir(name string) ([]os.DirEntry, error) {
	dir, err := r.Open(name)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return dir.ReadDir(-1)
}

func (r rootFiles) Walk(root string, fn filepath.WalkFunc) error {
	if _, err := r.Stat(root); err != nil {
		return err
	}
	// io/fs only takes clean slash-separated names, and rejects "..".
	return fs.WalkDir(r.FS(), filepath.ToSlash(filepath.Clean(root)), func(path string, d fs.DirEntry, err error) error {
		path = filepath.FromSlash(path)
		if err != nil {
			return fn(path, nil, err)
		}
		info, err := d.Info()
		return fn(path, info, err)
	})
}

// fileSystem returns where the tool works.
func (ft *FileTool) fileSystem() fileSystem {
	if ft.files == nil {
		return hostFiles{}
	}
	return ft.files
}

// resolve makes an absolute path relative to the root of the tool. A path
// outside of it is returned as it is, for os.Root to refuse.
func (ft *FileTool) resolve(path string) string {
	if ft.root == "" || !filepath.IsAbs(path) {
		return path
	}
	if rel, err := filepath.Rel(ft.root, path); err == nil && filepath.IsLocal(rel) {
		return rel
	}
	return path
}
