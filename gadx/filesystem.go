package gadx

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/gad-lang/gad"
	"github.com/gad-lang/gad/importers"
)

// FileSystemClass is the type of the FileSystem a template is given (a class
// made in Go: typeof, the docs); its methods are the object's own
// (FileSystem.CallName), no reflection.
var FileSystemClass = gad.NewClass("FileSystem", nil)

// The limits of a FileSystem, when it sets none.
const (
	DefaultMaxRead    = 8 << 20
	DefaultMaxEntries = 10000
)

// ErrTooLarge is returned for a file larger than a FileSystem reads, or a
// listing longer than it gives.
var ErrTooLarge = errors.New("gadx: too large")

// FileSystem is what a template reads files by (gad-lang/gad#30): an
// importers.FileSystem — its layers overlaid, a path relative to its root
// ("/x" its root's x, nothing above it) — given in the globals by the
// application (Render: Files, say). Read only.
//
//	read(path str) <bytes>
//	readText(path str) <str>
//	exists(path str) <bool>
//	stat(path str) <{name, size, modTime, isDir}>
//	list(dir str = ".") <[{name, isDir, size}]>
//	glob(pattern str) <[str]>
//	sub(dir str) <FileSystem>
//	layer(name str) <FileSystem>
//	layers() <[str]>
type FileSystem struct {
	gad.ObjectImpl
	FS *importers.FileSystem
	// MaxRead is the largest file read (bytes); 0, DefaultMaxRead.
	MaxRead int64
	// MaxEntries is the longest listing (list, glob); 0, DefaultMaxEntries.
	MaxEntries int
}

var _ gad.NameCallerObject = (*FileSystem)(nil)

// NewFileSystem is the FileSystem of f for a template.
func NewFileSystem(f *importers.FileSystem) *FileSystem { return &FileSystem{FS: f} }

func (o *FileSystem) Type() gad.ObjectType { return FileSystemClass }

func (o *FileSystem) ToString() string {
	return "FileSystem(" + strings.Join(o.FS.Layers(), ", ") + ")"
}

func (o *FileSystem) IsFalsy() bool { return o.FS == nil }

func (o *FileSystem) Equal(right gad.Object) bool {
	r, ok := right.(*FileSystem)
	return ok && r.FS == o.FS
}

func (o *FileSystem) maxRead() int64 {
	if o.MaxRead > 0 {
		return o.MaxRead
	}
	return DefaultMaxRead
}

func (o *FileSystem) maxEntries() int {
	if o.MaxEntries > 0 {
		return o.MaxEntries
	}
	return DefaultMaxEntries
}

// with is a FileSystem of f, the limits of o.
func (o *FileSystem) with(f *importers.FileSystem) *FileSystem {
	return &FileSystem{FS: f, MaxRead: o.MaxRead, MaxEntries: o.MaxEntries}
}

// pathArg is the path argument n of c (a str).
func pathArg(c gad.Call, n int) (string, error) {
	v := c.Args.Get(n)
	switch t := v.(type) {
	case gad.Str:
		return string(t), nil
	case gad.RawStr:
		return string(t), nil
	}
	return "", fmt.Errorf("gadx: FileSystem: a path is a str, not %s", v.Type().Name())
}

// read is the file p, refused larger than MaxRead.
func (o *FileSystem) read(p string) ([]byte, error) {
	st, err := o.FS.Stat(p)
	if err != nil {
		return nil, err
	}
	if st.IsDir() {
		return nil, &fs.PathError{Op: "read", Path: p, Err: errors.New("is a directory")}
	}
	if st.Size() > o.maxRead() {
		return nil, &fs.PathError{Op: "read", Path: p, Err: ErrTooLarge}
	}
	return o.FS.ReadFile(p)
}

func (o *FileSystem) CallName(name string, c gad.Call) (_ gad.Object, err error) {
	n := 1
	switch name {
	case "layers":
		n = 0
	case "list":
		if c.Args.Length() == 0 {
			n = 0
		}
	}
	if err = c.Args.CheckLen(n); err != nil {
		return nil, err
	}
	var p string
	if n == 1 {
		if p, err = pathArg(c, 0); err != nil {
			return nil, err
		}
	} else {
		p = "."
	}
	switch name {
	case "read":
		data, err := o.read(p)
		if err != nil {
			return nil, err
		}
		return gad.Bytes(data), nil
	case "readText":
		data, err := o.read(p)
		if err != nil {
			return nil, err
		}
		return gad.Str(data), nil
	case "exists":
		_, err := o.FS.Stat(p)
		return gad.Bool(err == nil), nil
	case "stat":
		st, err := o.FS.Stat(p)
		if err != nil {
			return nil, err
		}
		return gad.Dict{"name": gad.Str(st.Name()), "size": gad.Int(st.Size()),
			"modTime": &gad.Time{Value: st.ModTime()}, "isDir": gad.Bool(st.IsDir())}, nil
	case "list":
		ents, err := o.FS.ReadDir(p)
		if err != nil {
			return nil, err
		}
		if len(ents) > o.maxEntries() {
			return nil, &fs.PathError{Op: "list", Path: p, Err: ErrTooLarge}
		}
		out := make(gad.Array, 0, len(ents))
		for _, e := range ents {
			var size int64
			if info, ierr := e.Info(); ierr == nil && !e.IsDir() {
				size = info.Size()
			}
			out = append(out, gad.Dict{"name": gad.Str(e.Name()), "isDir": gad.Bool(e.IsDir()), "size": gad.Int(size)})
		}
		return out, nil
	case "glob":
		matches, err := o.FS.Glob(p)
		if err != nil {
			return nil, err
		}
		if len(matches) > o.maxEntries() {
			return nil, &fs.PathError{Op: "glob", Path: p, Err: ErrTooLarge}
		}
		out := make(gad.Array, 0, len(matches))
		for _, m := range matches {
			out = append(out, gad.Str(m))
		}
		return out, nil
	case "sub":
		sub, err := o.FS.SubFileSystem(p)
		if err != nil {
			return nil, err
		}
		return o.with(sub), nil
	case "layer":
		l := o.FS.Layer(p)
		if l == nil {
			return gad.Nil, nil
		}
		return o.with(l), nil
	case "layers":
		out := gad.Array{}
		for _, l := range o.FS.Layers() {
			out = append(out, gad.Str(l))
		}
		return out, nil
	}
	return nil, gad.ErrInvalidIndex.NewError(name)
}
