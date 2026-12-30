package importers

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// ErrOutsideRoots is returned for a file a program asks for that is in none
// of its roots (FileSystem): an absolute path elsewhere, a "../" above them,
// a symbolic link out of them.
var ErrOutsideRoots = errors.New("path is outside the roots")

// Layer is a root of the files a program reads (gad-lang/gad#30): its name,
// the directory its files are named by (Dir: absolute, as the compiler names
// modules — "" for a layer reached by relative paths alone) and its files
// (FS; nil, Dir's own, opened by os.OpenRoot: no "..", no symbolic link out
// of it). Several layers of the same Dir overlay it: a file of the first one
// that has it (a directory on disk over the tree a library embeds).
type Layer struct {
	Name string
	Dir  string
	FS   fs.FS
}

// layer is a Layer opened.
type layer struct {
	name, dir string
	fsys      fs.FS
}

// rootDir is a directory read by os.OpenRoot (no "..", no symbolic link out
// of it), opened for each read and closed after it: nothing of the directory
// is held between the reads. A program lives as long as its roots, and a
// directory held open can not be removed nor renamed on Windows.
type rootDir string

var (
	_ fs.FS         = rootDir("")
	_ fs.StatFS     = rootDir("")
	_ fs.ReadFileFS = rootDir("")
	_ fs.ReadDirFS  = rootDir("")
)

func (d rootDir) Open(name string) (f fs.File, err error) {
	err = d.in(func(root fs.FS) (err error) {
		// the file opened outlives its root
		f, err = root.Open(name)
		return
	})
	return
}

func (d rootDir) Stat(name string) (st fs.FileInfo, err error) {
	err = d.in(func(root fs.FS) (err error) {
		st, err = fs.Stat(root, name)
		return
	})
	return
}

func (d rootDir) ReadFile(name string) (data []byte, err error) {
	err = d.in(func(root fs.FS) (err error) {
		data, err = fs.ReadFile(root, name)
		return
	})
	return
}

func (d rootDir) ReadDir(name string) (ents []fs.DirEntry, err error) {
	err = d.in(func(root fs.FS) (err error) {
		ents, err = fs.ReadDir(root, name)
		return
	})
	return
}

// in calls f with the directory opened, closed when it returns.
func (d rootDir) in(f func(root fs.FS) error) error {
	root, err := os.OpenRoot(string(d))
	if err != nil {
		return err
	}
	defer root.Close()
	return f(root.FS())
}

// FileSystem is the roots of a program: its layers, in order. It is the
// boundary of what the compiler reads — modules, includes, embeds —, and
// what a template is given to read (an fs.FS of the layers overlaid, its
// paths relative to its root: "a/b.css" of the first layer that has it).
// Read only: an fs.FS writes nothing.
type FileSystem struct {
	layers []*layer
}

var (
	_ fs.FS         = (*FileSystem)(nil)
	_ fs.StatFS     = (*FileSystem)(nil)
	_ fs.ReadFileFS = (*FileSystem)(nil)
	_ fs.ReadDirFS  = (*FileSystem)(nil)
	_ fs.SubFS      = (*FileSystem)(nil)
	_ fs.GlobFS     = (*FileSystem)(nil)
)

// NewFileSystem is the layers: a layer of a Dir without an FS, the directory
// read by os.OpenRoot, opened at each read — left out when it does not exist (a GADPATH
// entry not made) —; a layer with neither, an error.
func NewFileSystem(layers ...Layer) (*FileSystem, error) {
	f := &FileSystem{}
	for _, l := range layers {
		ly := &layer{name: l.Name, fsys: l.FS}
		if l.Dir != "" {
			dir, err := filepath.Abs(l.Dir)
			if err != nil {
				return nil, err
			}
			ly.dir = filepath.Clean(dir)
		}
		if ly.fsys == nil {
			if ly.dir == "" {
				return nil, fmt.Errorf("gad roots: the layer %q has no directory nor tree", l.Name)
			}
			root, err := os.OpenRoot(ly.dir)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			_ = root.Close()
			ly.fsys = rootDir(ly.dir)
		}
		f.layers = append(f.layers, ly)
	}
	return f, nil
}

// MustFileSystem is NewFileSystem, panicking on an error.
func MustFileSystem(layers ...Layer) *FileSystem {
	f, err := NewFileSystem(layers...)
	if err != nil {
		panic(err)
	}
	return f
}

// Close does nothing: no directory is held open between the reads. It is
// kept for who calls it.
func (f *FileSystem) Close() error { return nil }

// Layers are the names of its layers, in order.
func (f *FileSystem) Layers() []string {
	out := make([]string, 0, len(f.layers))
	for _, l := range f.layers {
		out = append(out, l.name)
	}
	return out
}

// Layer is its layer of the name alone (nil: none).
func (f *FileSystem) Layer(name string) *FileSystem {
	for _, l := range f.layers {
		if l.name == name {
			return &FileSystem{layers: []*layer{l}}
		}
	}
	return nil
}

// Dirs are the directories its layers are named by, each once, in order.
func (f *FileSystem) Dirs() []string {
	var out []string
	seen := map[string]bool{}
	for _, l := range f.layers {
		if l.dir != "" && !seen[l.dir] {
			seen[l.dir] = true
			out = append(out, l.dir)
		}
	}
	return out
}

// valid is name as a path of the layers: fs.ValidPath's ("a/b", "." the
// root), a leading "/" its root's (a chroot: "/a" is "a").
func valid(op, name string) (string, error) {
	name = strings.TrimPrefix(name, "/")
	if name == "" {
		name = "."
	}
	if !fs.ValidPath(name) {
		return "", &fs.PathError{Op: op, Path: name, Err: fs.ErrInvalid}
	}
	return name, nil
}

// Open opens name of the first layer that has it.
func (f *FileSystem) Open(name string) (fs.File, error) {
	name, err := valid("open", name)
	if err != nil {
		return nil, err
	}
	return openIn(f.layers, name)
}

func openIn(layers []*layer, name string) (fs.File, error) {
	var first error
	for _, l := range layers {
		file, err := l.fsys.Open(name)
		if err == nil {
			return file, nil
		}
		if first == nil || !errors.Is(err, fs.ErrNotExist) {
			first = err
		}
	}
	if first == nil {
		first = &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return nil, first
}

// Stat is the file name of the first layer that has it.
func (f *FileSystem) Stat(name string) (fs.FileInfo, error) {
	name, err := valid("stat", name)
	if err != nil {
		return nil, err
	}
	return statIn(f.layers, name)
}

func statIn(layers []*layer, name string) (fs.FileInfo, error) {
	var first error
	for _, l := range layers {
		st, err := fs.Stat(l.fsys, name)
		if err == nil {
			return st, nil
		}
		if first == nil || !errors.Is(err, fs.ErrNotExist) {
			first = err
		}
	}
	if first == nil {
		first = &fs.PathError{Op: "stat", Path: name, Err: fs.ErrNotExist}
	}
	return nil, first
}

// ReadFile is the file name of the first layer that has it.
func (f *FileSystem) ReadFile(name string) ([]byte, error) {
	name, err := valid("read", name)
	if err != nil {
		return nil, err
	}
	return readIn(f.layers, name)
}

func readIn(layers []*layer, name string) ([]byte, error) {
	var first error
	for _, l := range layers {
		data, err := fs.ReadFile(l.fsys, name)
		if err == nil {
			return data, nil
		}
		if first == nil || !errors.Is(err, fs.ErrNotExist) {
			first = err
		}
	}
	if first == nil {
		first = &fs.PathError{Op: "read", Path: name, Err: fs.ErrNotExist}
	}
	return nil, first
}

// ReadDir is the directory name of the layers together: each entry of the
// first layer that has its name, sorted by name.
func (f *FileSystem) ReadDir(name string) ([]fs.DirEntry, error) {
	name, err := valid("readdir", name)
	if err != nil {
		return nil, err
	}
	return readDirIn(f.layers, name)
}

func readDirIn(layers []*layer, name string) ([]fs.DirEntry, error) {
	var (
		out   []fs.DirEntry
		seen  = map[string]bool{}
		found bool
		first error
	)
	for _, l := range layers {
		ents, err := fs.ReadDir(l.fsys, name)
		if err != nil {
			if first == nil || !errors.Is(err, fs.ErrNotExist) {
				first = err
			}
			continue
		}
		found = true
		for _, e := range ents {
			if !seen[e.Name()] {
				seen[e.Name()] = true
				out = append(out, e)
			}
		}
	}
	if !found {
		if first == nil {
			first = &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrNotExist}
		}
		return nil, first
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name() < out[j].Name() })
	return out, nil
}

// Glob are the files of the layers together matching the pattern
// (path.Match's).
func (f *FileSystem) Glob(pattern string) ([]string, error) {
	pattern = strings.TrimPrefix(pattern, "/")
	return fs.Glob(onlyReadDir{f}, pattern)
}

// onlyReadDir hides Glob, so fs.Glob walks the layers by ReadDir.
type onlyReadDir struct{ f *FileSystem }

func (o onlyReadDir) Open(name string) (fs.File, error)          { return o.f.Open(name) }
func (o onlyReadDir) ReadDir(name string) ([]fs.DirEntry, error) { return o.f.ReadDir(name) }

// Sub is its directory dir as a FileSystem of its own: each layer's dir,
// its root there — nothing above it reached (a chroot).
func (f *FileSystem) Sub(dir string) (fs.FS, error) {
	return f.SubFileSystem(dir)
}

// SubFileSystem is Sub, as a *FileSystem.
func (f *FileSystem) SubFileSystem(dir string) (*FileSystem, error) {
	dir, err := valid("sub", dir)
	if err != nil {
		return nil, err
	}
	if dir == "." {
		return f, nil
	}
	out := &FileSystem{}
	for _, l := range f.layers {
		sub, err := fs.Sub(l.fsys, dir)
		if err != nil {
			return nil, err
		}
		nl := &layer{name: l.name, fsys: sub}
		if l.dir != "" {
			nl.dir = filepath.Join(l.dir, filepath.FromSlash(dir))
		}
		out.layers = append(out.layers, nl)
	}
	return out, nil
}

// locate is where the absolute path abs is in the layers named by a
// directory that holds it: those layers and abs below their directory
// (slash-separated); none when abs is outside them all.
func (f *FileSystem) locate(abs string) (layers []*layer, rel string) {
	if !filepath.IsAbs(abs) {
		return nil, ""
	}
	abs = filepath.Clean(abs)
	best := ""
	for _, l := range f.layers {
		if l.dir == "" {
			continue
		}
		r, err := filepath.Rel(l.dir, abs)
		if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
			continue
		}
		r = filepath.ToSlash(r)
		if !fs.ValidPath(r) {
			continue
		}
		// the deepest directory that holds abs names it (a layer mounted
		// inside another's directory)
		if len(l.dir) > len(best) {
			best, layers, rel = l.dir, nil, r
		}
		if l.dir == best {
			layers = append(layers, l)
		}
	}
	return
}

// Contains says the absolute path abs is in a directory of its layers
// (whether a file is there or not).
func (f *FileSystem) Contains(abs string) bool {
	ls, _ := f.locate(abs)
	return len(ls) > 0
}

// outside is the error of an absolute path in no layer.
func outside(op, abs string) error {
	return &fs.PathError{Op: op, Path: abs, Err: ErrOutsideRoots}
}

// ReadAbs reads the file of the absolute path abs from the layers that hold
// it (ErrOutsideRoots: none).
func (f *FileSystem) ReadAbs(abs string) ([]byte, error) {
	ls, rel := f.locate(abs)
	if len(ls) == 0 {
		return nil, outside("read", abs)
	}
	return readIn(ls, rel)
}

// StatAbs is the file of the absolute path abs in the layers that hold it
// (ErrOutsideRoots: none).
func (f *FileSystem) StatAbs(abs string) (fs.FileInfo, error) {
	ls, rel := f.locate(abs)
	if len(ls) == 0 {
		return nil, outside("stat", abs)
	}
	return statIn(ls, rel)
}

// OpenAbs opens the file of the absolute path abs in the layers that hold
// it (ErrOutsideRoots: none).
func (f *FileSystem) OpenAbs(abs string) (fs.File, error) {
	ls, rel := f.locate(abs)
	if len(ls) == 0 {
		return nil, outside("open", abs)
	}
	return openIn(ls, rel)
}

// WalkAbs walks the directory of the absolute path abs in the layers that
// hold it, together (an entry of the first layer that has its path): fn is
// given each file and directory below it — its absolute path, its path
// below abs (slash-separated) and its entry —, as fs.WalkDir.
func (f *FileSystem) WalkAbs(abs string, fn func(absPath, rel string, d fs.DirEntry) error) error {
	ls, base := f.locate(abs)
	if len(ls) == 0 {
		return outside("walk", abs)
	}
	sub := &FileSystem{layers: ls}
	root := filepath.Clean(abs)
	return fs.WalkDir(onlyReadDir{sub}, base, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == base {
			return nil
		}
		rel := strings.TrimPrefix(p, base+"/")
		if base == "." {
			rel = p
		}
		return fn(filepath.Join(root, filepath.FromSlash(rel)), rel, d)
	})
}

// Resolve is the absolute path of the name a program asks for, in the
// layers: an absolute name as it is, when a layer holds it; a relative one
// below cwd (the module asking) when cwd is held, else below each directory
// of the layers, the first where it exists (or would be: exists tells) —
// ErrOutsideRoots when it is in none of them.
func (f *FileSystem) Resolve(cwd, name string, exists func(abs string) bool) (string, error) {
	if filepath.IsAbs(name) {
		if !f.Contains(name) {
			return "", outside("resolve", name)
		}
		return filepath.Clean(name), nil
	}
	clean := path.Clean(filepath.ToSlash(name))
	var candidates []string
	if cwd != "" && (isRelative(name) || len(f.Dirs()) == 0) {
		candidates = append(candidates, filepath.Join(cwd, filepath.FromSlash(clean)))
	} else {
		for _, d := range f.Dirs() {
			candidates = append(candidates, filepath.Join(d, filepath.FromSlash(clean)))
		}
	}
	held := ""
	for _, c := range candidates {
		// a relative cwd (a working directory written so): its candidates
		// absolute, as the layers are named
		if a, err := filepath.Abs(c); err == nil {
			c = a
		}
		if !f.Contains(c) {
			continue
		}
		if held == "" {
			held = c
		}
		if exists == nil || exists(c) {
			return c, nil
		}
	}
	if held == "" {
		return "", outside("resolve", name)
	}
	return held, nil
}
