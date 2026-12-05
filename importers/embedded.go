package importers

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/gad-lang/gad"
)

// matchFilePath reports whether relPath passes embed's include/exclude
// filters (shared with the glob import/include filters, see gad.PathFilters).
func matchFilePath(opts *gad.EmbeddedImportOptions, relPath string) bool {
	f := gad.PathFilters{
		Includes:   opts.Includes,
		Excludes:   opts.Excludes,
		IncludesRe: opts.IncludesRe,
		ExcludesRe: opts.ExcludesRe,
	}
	return f.Match(relPath)
}

var _ gad.EmbeddedExtImporter = (*EmbeddedFileImporter)(nil)

// EmbeddedFileImporter is an implemention of gad.ExtImporter to import files from file
// system. It uses absolute paths of module as import names.
type EmbeddedFileImporter struct {
	NameResolver func(dirs []string, name string) (relPath, absPath string, err error)
	WorkDirs     []string
	AbsDisabled  bool
	// Roots, when set, are the only files it reads (gad-lang/gad#30): the
	// name — and the config of the embed — resolve in their layers, every
	// file is read through them (later too: its reader); WorkDirs,
	// AbsDisabled and NameResolver are not used then.
	Roots *FileSystem
	name  string
}

// Get impelements gad.ExtImporter and returns itself if name is not empty.
func (i *EmbeddedFileImporter) Get(name string) gad.EmbeddedExtImporter {
	if name == "" {
		return nil
	}
	i.name = name
	return i
}

// Paths returns the paths of the file.
func (i *EmbeddedFileImporter) Paths() (name, absPath string, err error) {
	if i.name == "" {
		return
	}

	if i.Roots != nil {
		abs, rerr := i.Roots.Resolve("", i.name, func(p string) bool {
			_, err := i.Roots.StatAbs(p)
			return err == nil
		})
		if rerr != nil {
			return "", "", rerr
		}
		if _, err = i.Roots.StatAbs(abs); err != nil {
			// not there: the compiler tries the sources of the embed
			return "", "", os.ErrNotExist
		}
		return filepath.ToSlash(path.Clean(i.name)), abs, nil
	}
	if i.NameResolver != nil {
		return i.NameResolver(i.WorkDirs, i.name)
	}

	return ResolvePath(i.WorkDirs, !i.AbsDisabled, i.name)
}

// Import returns the content of the path determined by Name call. Empty name
// will return an error.
func (i *EmbeddedFileImporter) Import(ctx context.Context, name string, absPath string, opts *gad.EmbeddedImportOptions) (e *gad.Embedded, err error) {
	if name == "" {
		err = errors.New("invalid import")
		return
	}

	// Gad's embedded FS is addressed with forward slashes (Get/Path use "/"), so
	// keep node names slash-based; filepath.Clean would emit backslashes on
	// Windows and corrupt the rendered path (e.g. "src/a.go" -> "src\a.go").
	name = filepath.ToSlash(filepath.Clean(name))

	if strings.HasPrefix(name, ".") {
		err = errors.New("invalid import path")
		return
	}

	if opts == nil {
		opts = new(gad.EmbeddedImportOptions)
	}

	e = &gad.Embedded{Name: name}
	if i.Roots != nil {
		return e, i.importRoots(e, name, absPath, opts)
	}

	var (
		s           os.FileInfo
		ready       = make(map[string]bool)
		resolvePath = func(absPath string, s os.FileInfo) (_ string, _ os.FileInfo, err error) {
			for !s.IsDir() && !s.Mode().IsRegular() {
				if _, ok := ready[absPath]; ok {
					err = errors.New("link loop: " + absPath)
					return
				}
				ready[absPath] = true

				if absPath, err = os.Readlink(absPath); err != nil {
					return
				}
			}

			if !filepath.IsAbs(absPath) {
				if absPath, err = filepath.Abs(absPath); err != nil {
					return
				}
			}

			for _, dir := range i.WorkDirs {
				if strings.HasPrefix(absPath, dir) {
					if s, err = os.Stat(absPath); err != nil {
						return
					}
					return absPath, s, nil
				}
			}
			err = fmt.Errorf("invalid import path: %s", absPath)
			return
		}
		addNode = func(root string, abs string, info os.FileInfo) (err error) {
			var pth string
			if pth, err = filepath.Rel(root, abs); err != nil {
				return
			}

			parts := strings.Split(pth, string(filepath.Separator))
			dir := e

			for len(parts) > 1 {
				p := parts[0]

				if sub, ok := dir.Entries[p]; ok {
					dir = sub
				} else {
					sub := new(gad.Embedded)
					sub.Parent = dir
					sub.Name = p
					sub.Entries = make(map[string]*gad.Embedded)
					if dir.Entries == nil {
						dir.Entries = make(map[string]*gad.Embedded)
					}
					dir.Entries[p] = sub
					dir = sub
				}

				parts = parts[1:]
			}

			if dir.Entries == nil {
				dir.Entries = make(map[string]*gad.Embedded)
			}
			dir.Entries[parts[0]] = &gad.Embedded{
				Name:          parts[0],
				ModTime:       info.ModTime(),
				Mode:          info.Mode(),
				ReaderFactory: &gad.EmbeddedOsFileReaderFactory{},
				Parent:        dir,
				AbsPath:       abs,
			}

			return
		}
	)

	// if not resolved
	if len(absPath) == 0 {
		sources := opts.Sources
		if len(sources) == 0 {
			sources = []string{"."}
		}

		if opts.Tree && len(sources) > 1 {
			for _, src := range sources {
				for _, dir := range i.WorkDirs {
					pth := filepath.Join(dir, src)
					if s, err = os.Stat(pth); err != nil {
						err = nil
						continue
					}

					if !s.IsDir() {
						if pth, s, err = resolvePath(pth, s); err != nil {
							return
						}
					}

					if !s.IsDir() {
						continue
					}

					err = filepath.Walk(pth, func(epth string, info os.FileInfo, err_ error) (err error) {
						if err_ != nil {
							return err_
						}
						if !info.IsDir() {
							if relPath, rErr := filepath.Rel(pth, epth); rErr == nil {
								if !matchFilePath(opts, relPath) {
									return
								}
							}
							err = addNode(pth, epth, info)
						}
						return
					})
					if err != nil {
						return
					}
				}
			}

			return
		} else {
		sources:
			for _, src := range sources {
				for _, dir := range i.WorkDirs {
					pth := filepath.Join(dir, filepath.FromSlash(src), filepath.Clean(name))
					if s, err = os.Stat(pth); err != nil {
						err = nil
						continue
					}
					e.AbsPath = pth
					break sources
				}
			}
		}
	} else if s, err = os.Stat(absPath); err != nil {
		return
	} else {
		e.AbsPath = absPath
	}

	if e.AbsPath, s, err = resolvePath(e.AbsPath, s); err != nil {
		return
	}

	if s == nil {
		return nil, os.ErrNotExist
	}

	if s.IsDir() {
		err = filepath.Walk(e.AbsPath, func(pth string, info os.FileInfo, err_ error) (err error) {
			if err_ != nil {
				return err_
			}
			if !info.IsDir() {
				if relPath, rErr := filepath.Rel(e.AbsPath, pth); rErr == nil {
					if !matchFilePath(opts, relPath) {
						return
					}
				}
				err = addNode(e.AbsPath, pth, info)
			}
			return
		})
	} else {
		e.Mode = s.Mode()
		e.ModTime = s.ModTime()
		e.ReaderFactory = &gad.EmbeddedOsFileReaderFactory{}
	}
	return
}

// rootsReader reads an embedded file through the Roots it was found in:
// never out of them, later as when it was found.
type rootsReader struct{ roots *FileSystem }

func (r rootsReader) Reader(e *gad.Embedded) (io.ReadSeeker, error) {
	f, err := r.roots.OpenAbs(e.AbsPath)
	if err != nil {
		return nil, err
	}
	if rs, ok := f.(io.ReadSeeker); ok {
		return rs, nil
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	return bytes.NewReader(data), nil
}

// importRoots is Import in the Roots: the file or directory of absPath —
// none (the name not found as it is), the name below each of the sources of
// the embed (opts.Sources; "." when none) —, a directory walked through the
// layers together, each file read through them.
func (i *EmbeddedFileImporter) importRoots(e *gad.Embedded, name, absPath string, opts *gad.EmbeddedImportOptions) error {
	sources := opts.Sources
	if len(sources) == 0 {
		sources = []string{"."}
	}
	var candidates []string
	switch {
	case absPath != "":
		candidates = []string{absPath}
	case opts.Tree && len(sources) > 1:
		// a tree of the sources together: each source's directory
		for _, src := range sources {
			if abs, err := i.Roots.Resolve("", src, nil); err == nil {
				candidates = append(candidates, abs)
			}
		}
	default:
		for _, src := range sources {
			if abs, err := i.Roots.Resolve("", path.Join(filepath.ToSlash(src), name), nil); err == nil {
				candidates = append(candidates, abs)
			}
		}
	}
	reader := rootsReader{i.Roots}
	add := func(root, abs string, info fs.FileInfo) {
		rel, _ := filepath.Rel(root, abs)
		parts := strings.Split(filepath.ToSlash(rel), "/")
		dir := e
		for len(parts) > 1 {
			p := parts[0]
			sub, ok := dir.Entries[p]
			if !ok {
				sub = &gad.Embedded{Parent: dir, Name: p, Entries: map[string]*gad.Embedded{}}
				if dir.Entries == nil {
					dir.Entries = map[string]*gad.Embedded{}
				}
				dir.Entries[p] = sub
			}
			dir = sub
			parts = parts[1:]
		}
		if dir.Entries == nil {
			dir.Entries = map[string]*gad.Embedded{}
		}
		dir.Entries[parts[0]] = &gad.Embedded{Name: parts[0], ModTime: info.ModTime(), Mode: info.Mode(),
			ReaderFactory: reader, Parent: dir, AbsPath: abs}
	}
	found := false
	for _, c := range candidates {
		st, err := i.Roots.StatAbs(c)
		if err != nil {
			if errors.Is(err, ErrOutsideRoots) {
				return err
			}
			continue
		}
		found = true
		if !st.IsDir() {
			e.AbsPath, e.Mode, e.ModTime, e.ReaderFactory = c, st.Mode(), st.ModTime(), reader
			return nil
		}
		if e.AbsPath == "" {
			e.AbsPath = c
		}
		if err = i.Roots.WalkAbs(c, func(p, rel string, d fs.DirEntry) error {
			if d.IsDir() || !matchFilePath(opts, rel) {
				return nil
			}
			info, ierr := d.Info()
			if ierr != nil {
				return ierr
			}
			add(c, p, info)
			return nil
		}); err != nil {
			return err
		}
		if !opts.Tree || len(sources) <= 1 {
			break
		}
	}
	if !found {
		return os.ErrNotExist
	}
	return nil
}

// ReadEmbedConfig reads the config file of an embed (its yaml: sources,
// includes…) — relative to the embedded path's directory — through the
// Roots (gad.EmbeddedConfigReader): none, from disk as ever.
func (i *EmbeddedFileImporter) ReadEmbedConfig(configFile, absPath string) ([]byte, error) {
	pth := configFile
	if !filepath.IsAbs(pth) && absPath != "" && filepath.IsAbs(absPath) {
		pth = filepath.Join(filepath.Dir(absPath), configFile)
	}
	if i.Roots == nil {
		return os.ReadFile(pth)
	}
	if !filepath.IsAbs(pth) {
		abs, err := i.Roots.Resolve("", pth, nil)
		if err != nil {
			return nil, err
		}
		pth = abs
	}
	return i.Roots.ReadAbs(pth)
}
