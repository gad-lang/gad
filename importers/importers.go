package importers

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/gad-lang/gad"
	"github.com/gad-lang/gad/encoder"
	"github.com/gad-lang/gad/parser"
)

// FileImporter is an implemention of gad.ExtImporter to import files from file
// system. It uses absolute paths of module as import names.
//
// Import returns a gad.SourceCode pairing the file bytes with the dialect chosen
// from its extension (.gadt -> template, .gadx -> Gadx, otherwise plain Gad), so
// the compiler parses each module with the matching front-end.
type FileImporter struct {
	NameResolver func(cwd, name string) (string, error)
	WorkDir      string
	// Root is the base a plain import name resolves against, and the boundary
	// no import may cross. It stays put as imports nest, while WorkDir follows
	// the module being compiled, which is what makes the two forms differ:
	//
	//	"layouts/default.gadx"    from Root — the same name means the same file,
	//	                          whichever module writes it
	//	"./sibling.gadx"          from WorkDir, the importing module's directory
	//	"../comps.gadx"           likewise, and refused if it climbs above Root
	//
	// Empty Root keeps the older behaviour, where every name resolved against
	// WorkDir and nesting shifted what a plain name meant.
	Root string
	// SourceKind is the dialect of the importing module: it selects the order
	// a name written without an extension is resolved in
	// (gad.SourceExtensionsFor — a Gadx module prefers .gadx). Fork derives it
	// from the imported module's path for nested imports.
	SourceKind gad.SourceKind
	FileReader func(string) (data []byte, uri string, err error)
	// TranspilePath, when set and non-empty for a ".gadx" module, is the output
	// path its transpiled Gad source is written to on import (see
	// gad.TranspileGadx).
	TranspilePath func(srcPath string) string
	// WriteBytecode, when set, compiles a module imported from disk — a .gad,
	// a .gadt or a .gadx — on its own and writes it beside its source as a
	// compiled module
	// (`name.gadb`, BytecodeExt) — as Python writes a `.pyc` —, which a later
	// import without the extension links instead of compiling again (while
	// it is not older than the source). The modules it imports are imported by
	// the program that links it, by their names. A module that does not
	// compile on its own — it names the application's builtins — is compiled
	// from its source, as ever, and written nowhere.
	WriteBytecode bool
	// ModuleMap is the modules of the program — its builtin modules, this
	// importer for the files —: what a module compiled on its own
	// (WriteBytecode) imports from. Nil: files alone.
	ModuleMap *gad.ModuleMap
	// Builtins are the program's builtins (names), what a module compiled on
	// its own (WriteBytecode) is compiled with: a program links its .gadb only
	// when they are its own. Nil: gad's.
	Builtins gad.BuiltinsNameSet
	// Inspect, when set, is given every source this importer reads — each
	// imported module and included file, and so, through Fork, those they
	// import and include — parsed as the compiler parses it (gad.ParseSource):
	// an application may look at what the sources say (the calls they make,
	// where) while they compile. An error it returns fails the import.
	Inspect InspectFunc
	// Fallback is the tree a module is read from when it is not on disk: a
	// name resolves under Root as ever, and what Root lacks — the file, or
	// the file of a name without an extension, or a match of a glob — is
	// read from Fallback at the same path below Root. A file on disk always
	// wins, file by file: an application overrides what a library embeds
	// by writing its own. It needs a Root (or WorkDir) to be relative to.
	Fallback fs.FS
	// OnGlob, when set, is told the directory each glob pattern is expanded
	// in (its static base, absolute, on disk or not) and how deep the
	// pattern reaches (gad.GlobDepth: -1 for `**`): what a program that
	// caches the compiled module watches, so that a file added to it, or
	// taken from it, compiles the module again — a glob depends on the
	// listing, not only on the files it read.
	OnGlob func(dir string, depth int)
	// Roots, when set, are the only files it reads (gad-lang/gad#30): a name
	// resolves in their layers — an absolute one only when a layer holds it,
	// "../" never above them, a symbolic link never out of a directory —, and
	// every file (a module, a match of a glob) is read through them. Root,
	// Fallback and FileReader are not used then (the Fallback is a layer of
	// the Roots; OnRead tells what was read), nor is WriteBytecode (nothing is
	// written into the roots).
	Roots *FileSystem
	// OnRead, with Roots, is told each file read (its absolute path, its
	// bytes): what a program that caches the compiled module watches.
	OnRead func(path string, data []byte)
	name   string
}

// InspectFunc looks at a source a compilation reads: srcPath is its path, file
// what it parses to.
type InspectFunc func(srcPath string, file *parser.File) error

// root reports the boundary for this importer, falling back to WorkDir so that
// the first fork of an importer created without one still gets a root.
func (m *FileImporter) root() string {
	if m.Root != "" {
		return m.Root
	}
	return m.WorkDir
}

// isRelative reports whether name asks to be resolved against the importing
// module's directory rather than the root.
func isRelative(name string) bool {
	return strings.HasPrefix(name, "./") || strings.HasPrefix(name, "../") ||
		name == "." || name == ".."
}

// ErrImportOutsideRoot is returned for an import that climbs above the root.
var ErrImportOutsideRoot = errors.New("import path escapes the root directory")

var _ gad.ExtImporter = (*FileImporter)(nil)

// Get impelements gad.ExtImporter and returns itself if name is not empty.
func (m *FileImporter) Get(name string) gad.ExtImporter {
	if name == "" {
		return nil
	}
	m.name = name
	return m
}

// Name returns the absoule path of the module. A previous Get call is required
// to get the name of the imported module.
func (m *FileImporter) Name() (string, error) {
	if m.name == "" {
		return "", nil
	}
	if m.Roots != nil {
		return m.rootsName()
	}
	if m.NameResolver != nil {
		exts := gad.SourceExtensionsFor(m.SourceKind)
		name, err := m.NameResolver(m.WorkDir, m.name)
		if err != nil && path.Ext(m.name) == "" {
			// `import("./config")`: retry with the compiled module, then
			// each source extension.
			for _, ext := range append([]string{BytecodeExt}, exts...) {
				if n, e := m.NameResolver(m.WorkDir, m.name+ext); e == nil {
					return n, nil
				}
			}
		}
		if err == nil {
			name = m.withSourceExt(name, exts)
		}
		return name, err
	}

	pth := m.name
	if filepath.IsAbs(pth) {
		return pth, nil
	}

	root := m.root()
	base := root
	if root != "" && isRelative(pth) {
		// Relative to the module doing the importing, not to the root.
		base = m.WorkDir
	}

	pth = filepath.Join(base, pth)
	if p, err := filepath.Abs(pth); err == nil {
		pth = p
	}
	pth = m.withSourceExt(pth, gad.SourceExtensionsFor(m.SourceKind))

	if root != "" {
		absRoot, err := filepath.Abs(root)
		if err != nil {
			absRoot = root
		}
		rel, err := filepath.Rel(absRoot, pth)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "", fmt.Errorf("%w: %s", ErrImportOutsideRoot, m.name)
		}
	}

	return pth, nil
}

// rootsName is Name in the Roots: the name resolved in their layers (a
// plain one in each directory of them, a "./" one from the importing
// module's), its extension found as ever; ErrOutsideRoots when it is in none
// of them.
func (m *FileImporter) rootsName() (string, error) {
	exts := gad.SourceExtensionsFor(m.SourceKind)
	exists := func(p string) bool {
		if m.isFile(p) {
			return true
		}
		if filepath.Ext(p) != "" {
			return false
		}
		for _, ext := range append([]string{BytecodeExt}, exts...) {
			if m.isFile(p + ext) {
				return true
			}
		}
		return false
	}
	pth, err := m.Roots.Resolve(m.WorkDir, m.name, exists)
	if err != nil {
		return "", fmt.Errorf("%w: %s", ErrOutsideRoots, m.name)
	}
	pth = m.withSourceExt(pth, exts)
	if !m.Roots.Contains(pth) {
		return "", fmt.Errorf("%w: %s", ErrOutsideRoots, m.name)
	}
	return pth, nil
}

// BytecodeExt is the extension of a module already compiled — its bytecode
// encoded (encoder.CompileModule) —: imported, it is linked, not compiled
// again. A path written without an extension finds it first, before the
// sources (`import("./contracts")` takes contracts.gadb over contracts.gad).
const BytecodeExt = ".gadb"

// withSourceExt resolves a module path written without an extension: when p
// has none and is not an existing file — on disk, or missing there in the
// Fallback —, p+BytecodeExt when it exists, else the first p+ext of exts that
// exists; otherwise p itself.
func (m *FileImporter) withSourceExt(p string, exts []string) string {
	if filepath.Ext(p) != "" {
		return p
	}
	if m.isFile(p) {
		return p
	}
	if m.isFile(p+BytecodeExt) && !m.sourceNewer(p, exts) {
		return p + BytecodeExt
	}
	for _, ext := range exts {
		if m.isFile(p + ext) {
			return p + ext
		}
	}
	return p
}

// sourceNewer says a source of p (p+ext, on disk) was changed after its
// compiled module (p+BytecodeExt): the compiled one is old, not taken.
func (m *FileImporter) sourceNewer(p string, exts []string) bool {
	bst, err := m.stat(p + BytecodeExt)
	if err != nil {
		return false
	}
	for _, ext := range exts {
		if st, err := m.stat(p + ext); err == nil && st.ModTime().After(bst.ModTime()) {
			return true
		}
	}
	return false
}

// stat is the file p: of the Roots, when it has them, else on disk.
func (m *FileImporter) stat(p string) (fs.FileInfo, error) {
	if m.Roots != nil {
		return m.Roots.StatAbs(p)
	}
	return os.Stat(p)
}

// isFile says p is a file on disk or, missing there, in the Fallback — of
// the Roots, when it has them.
func (m *FileImporter) isFile(p string) bool {
	if m.Roots != nil {
		st, err := m.Roots.StatAbs(p)
		return err == nil && !st.IsDir()
	}
	if st, err := os.Stat(p); err == nil {
		return !st.IsDir()
	}
	rel, ok := m.fallbackPath(p)
	if !ok {
		return false
	}
	st, err := fs.Stat(m.Fallback, rel)
	return err == nil && !st.IsDir()
}

// fallbackPath is p's path in the Fallback: below Root, slash-separated;
// false when there is no Fallback or p is not below Root.
func (m *FileImporter) fallbackPath(p string) (string, bool) {
	return FallbackPath(m.Fallback, m.root(), p)
}

// FallbackPath is the path in fallback of the file p of the tree root: p
// below root, slash-separated; false when fallback is nil or p is not below
// root.
func FallbackPath(fallback fs.FS, root, p string) (string, bool) {
	if fallback == nil || root == "" {
		return "", false
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", false
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", false
	}
	rel, err := filepath.Rel(absRoot, abs)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	rel = filepath.ToSlash(rel)
	return rel, fs.ValidPath(rel)
}

// ReadFallback reads the file p of the tree root from disk or, missing
// there, from fallback (FallbackPath): its bytes, and its uri — "file:" of
// its path either way, the path its errors are told by.
func ReadFallback(fallback fs.FS, root, p string) ([]byte, string, error) {
	data, err := os.ReadFile(p)
	if err == nil || !errors.Is(err, fs.ErrNotExist) {
		return data, "file:" + filepath.ToSlash(p), err
	}
	rel, ok := FallbackPath(fallback, root, p)
	if !ok {
		return nil, "", err
	}
	data, ferr := fs.ReadFile(fallback, rel)
	if ferr != nil {
		return nil, "", err
	}
	return data, "file:" + filepath.ToSlash(p), nil
}

var _ gad.GlobExtImporter = (*FileImporter)(nil)

// Glob implements gad.GlobExtImporter: it expands the glob pattern given to Get
// (e.g. "./plugins/*.gad" or "parts/**/*.gad") into the matching files, sorted
// by path. The pattern resolves like a plain import name — a "./" or "../"
// pattern against the importing module's directory (WorkDir), any other
// relative one against Root — and a match never escapes Root. Only regular
// files match; each match's Name is its absolute path (the name Name() gives
// that file) and Rel its path below the pattern's static base directory.
func (m *FileImporter) Glob() ([]gad.GlobMatch, error) {
	pattern := filepath.ToSlash(m.name)
	baseRel, glob := gad.SplitGlobPattern(pattern)
	if glob == "" {
		return nil, fmt.Errorf("%q is not a glob pattern", m.name)
	}

	baseDir := filepath.FromSlash(baseRel)
	if !filepath.IsAbs(baseDir) {
		dir := m.root()
		if isRelative(pattern) || m.Root == "" {
			dir = m.WorkDir
		}
		if m.Roots != nil && !isRelative(pattern) {
			// a plain pattern: from the first directory of the Roots
			if ds := m.Roots.Dirs(); len(ds) > 0 {
				dir = ds[0]
			}
		}
		baseDir = filepath.Join(dir, baseDir)
	}
	baseDir, err := filepath.Abs(baseDir)
	if err != nil {
		return nil, err
	}
	if root := m.root(); root != "" && !filepath.IsAbs(m.name) && m.Roots == nil {
		absRoot, err := filepath.Abs(root)
		if err == nil {
			rel, err := filepath.Rel(absRoot, baseDir)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return nil, fmt.Errorf("%w: %s", ErrImportOutsideRoot, m.name)
			}
		}
	}

	if m.Roots != nil && !m.Roots.Contains(baseDir) {
		return nil, fmt.Errorf("%w: %s", ErrOutsideRoots, m.name)
	}

	if m.OnGlob != nil {
		m.OnGlob(baseDir, gad.GlobDepth(glob))
	}

	onDisk := true
	info, err := os.Stat(baseDir)
	switch {
	case err == nil:
		if !info.IsDir() {
			return nil, nil
		}
	case os.IsNotExist(err):
		onDisk = false
	default:
		return nil, err
	}

	depth := gad.GlobDepth(glob)
	noExt := path.Ext(glob) == ""
	exts := gad.SourceExtensionsFor(m.SourceKind)
	byStem := map[string]stemMatch{}
	var out []gad.GlobMatch
	// what is on disk, then what of the Fallback is not
	seen := map[string]bool{}
	visit := func(p, rel string, d fs.DirEntry) error {
		if d.IsDir() {
			// A fixed-depth pattern never matches below its own depth.
			if depth >= 0 && strings.Count(rel, "/")+1 >= depth {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		// A pattern whose last segment has no extension names MODULES, like an
		// import without one: `config/*_config` matches config/db_config.gad by
		// its name, and only Gad sources match.
		if noExt {
			if stem, rank, ok := gad.SourceStem(rel, exts); ok && gad.MatchGlob(glob, stem) {
				if prev, seen := byStem[stem]; !seen || rank < prev.rank {
					byStem[stem] = stemMatch{gad.GlobMatch{Name: p, Rel: rel}, rank}
				}
			}
			return nil
		}
		if gad.MatchGlob(glob, rel) {
			out = append(out, gad.GlobMatch{Name: p, Rel: rel})
		}
		return nil
	}
	if m.Roots != nil {
		// the layers of the Roots, together (an entry of the first that has
		// its path)
		onDisk = false
		if st, serr := m.Roots.StatAbs(baseDir); serr == nil && st.IsDir() {
			if err = m.Roots.WalkAbs(baseDir, func(p, rel string, d fs.DirEntry) error {
				return visit(p, rel, d)
			}); err != nil {
				return nil, err
			}
		}
	}
	if onDisk {
		err = filepath.WalkDir(baseDir, func(p string, d fs.DirEntry, werr error) error {
			if werr != nil {
				return werr
			}
			if p == baseDir {
				return nil
			}
			rel, _ := filepath.Rel(baseDir, p)
			rel = filepath.ToSlash(rel)
			seen[rel] = true
			return visit(p, rel, d)
		})
		if err != nil {
			return nil, err
		}
	}
	if fbase, ok := m.fallbackPath(baseDir); ok && m.Roots == nil {
		if st, serr := fs.Stat(m.Fallback, fbase); serr == nil && st.IsDir() {
			err = fs.WalkDir(m.Fallback, fbase, func(p string, d fs.DirEntry, werr error) error {
				if werr != nil {
					return werr
				}
				if p == fbase {
					return nil
				}
				rel := strings.TrimPrefix(p, fbase+"/")
				if seen[rel] {
					return nil
				}
				return visit(filepath.Join(baseDir, filepath.FromSlash(rel)), rel, d)
			})
			if err != nil {
				return nil, err
			}
		}
	}
	// Of the same module name in several dialects the first extension of the
	// resolution order wins (see gad.SourceExtensionsFor).
	for _, m := range byStem {
		out = append(out, m.GlobMatch)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Rel < out[j].Rel })
	return out, nil
}

// stemMatch is a glob match found by its module name (no extension), with the
// rank of its extension in gad.SourceExtensions.
type stemMatch struct {
	gad.GlobMatch
	rank int
}

// Import returns the module source paired with its dialect as a gad.SourceCode.
// The dialect is chosen from the file extension (.gadt -> template, .gadx ->
// Gadx, otherwise plain Gad); the compiler parses the bytes with the matching
// front-end. Empty name returns an error.
func (m *FileImporter) Import(ctx context.Context, module *gad.ModuleSpec) (data any, uri string, err error) {
	// Note that; moduleName == Literal()
	if m.name == "" || module.Name == "" {
		err = errors.New("invalid import call")
		return
	}

	var src []byte
	if m.Roots != nil {
		// the Roots alone
		if src, err = m.Roots.ReadAbs(module.Name); err != nil {
			return
		}
		uri = "file:" + filepath.ToSlash(module.Name)
		if m.OnRead != nil {
			m.OnRead(module.Name, src)
		}
	} else if m.FileReader == nil {
		// Gad addresses modules with forward slashes; normalise so uris are
		// consistent across OSes (Windows filepath.Join yields backslashes).
		if src, uri, err = ReadFallback(m.Fallback, m.root(), module.Name); err != nil {
			return
		}
	} else if src, uri, err = m.FileReader(module.Name); err != nil {
		// not on disk: the Fallback's
		rel, ok := m.fallbackPath(module.Name)
		if !ok || !errors.Is(err, fs.ErrNotExist) {
			return
		}
		var ferr error
		if src, ferr = fs.ReadFile(m.Fallback, rel); ferr != nil {
			return
		}
		uri, err = "file:"+filepath.ToSlash(module.Name), nil
	}

	if filepath.Ext(module.Name) == BytecodeExt {
		// already compiled: its bytecode, linked by the compiler
		bc, derr := encoder.DecodeModule(src)
		if derr != nil {
			return nil, "", fmt.Errorf("%s: %w", module.Name, derr)
		}
		return bc, uri, nil
	}

	kind := gad.SourceKindForExt(module.Name)
	if m.WriteBytecode && m.Roots == nil {
		if bc := m.writeBytecode(module, src, kind); bc != nil {
			return bc, uri, nil
		}
	}
	// A .gadx module may additionally be transpiled to readable Gad on import.
	if kind == gad.SourceKindGadx && m.TranspilePath != nil {
		if outPath := m.TranspilePath(module.Name); outPath != "" {
			if terr := gad.TranspileGadx(module.Name, src, outPath); terr != nil {
				return nil, "", terr
			}
		}
	}
	if m.Inspect != nil {
		file, perr := gad.ParseSource(module.Name, src, kind)
		if perr != nil {
			return nil, "", perr
		}
		if err = m.Inspect(module.Name, file); err != nil {
			return nil, "", err
		}
	}
	data = gad.SourceCode{Data: src, Kind: kind}
	return
}

// Fork returns a new instance of FileImporter as gad.ExtImporter by capturing
// the working directory of the module. moduleName should be the same value
// provided by Name call.
func (m *FileImporter) Fork(moduleName string) gad.ExtImporter {
	// Note that; moduleName == Literal()
	return &FileImporter{
		WorkDir:    filepath.Dir(moduleName),
		SourceKind: gad.SourceKindForExt(moduleName),
		// Carried through so nesting never moves the root: a plain name means
		// the same file however deep the import chain goes.
		Root:          m.root(),
		FileReader:    m.FileReader,
		NameResolver:  m.NameResolver,
		TranspilePath: m.TranspilePath,
		Inspect:       m.Inspect,
		Fallback:      m.Fallback,
		OnGlob:        m.OnGlob,
		WriteBytecode: m.WriteBytecode,
		ModuleMap:     m.ModuleMap,
		Builtins:      m.Builtins,
		Roots:         m.Roots,
		OnRead:        m.OnRead,
	}
}

// OsDirsNameResolver reads given path and returns the content of the file. If file
// starts with Shebang #! , it is replaced with //.
// This function can be used as ReadFile callback in FileImporter.
func OsDirsNameResolver(dirs PathList) func(cwd, path string) (string, error) {
	return OsDirsNameResolverPtr(&dirs)
}

type PathList []string

func (d *PathList) Prepend(v string) {
	*d = append([]string{v}, *d...)
}

func (d *PathList) Append(v string) {
	*d = append(*d, v)
}

func (d *PathList) Remove(count int) {
	if count > 0 {
		*d = (*d)[count:]
	} else {
		*d = (*d)[:len(*d)+count]
	}
}

// OsDirsNameResolverPtr is similar to `OsDirsNameResolver`, but receives ptr of `dirs`.
func OsDirsNameResolverPtr(dirs *PathList) func(cwd, path string) (string, error) {
	if len(*dirs) == 0 {
		// No search path: a relative name still resolves against the importing
		// module's directory (cwd), as it does below — otherwise it would be read
		// relative to the process's working directory, and `gad run dir/main.gad`
		// from outside dir could not import "./sibling.gad".
		return func(cwd, p string) (string, error) {
			if cwd == "" || filepath.IsAbs(p) {
				return p, nil
			}
			return filepath.Join(cwd, p), nil
		}
	}
	return func(cwd string, p string) (name string, err error) {
		p = path.Clean(p)
		if filepath.IsAbs(p) {
			return p, nil
		}
		name = filepath.Join(cwd, p)
		if _, err = os.Stat(name); err == nil || !os.IsNotExist(err) {
			return
		}
		for _, dir := range *dirs {
			name = filepath.Join(dir, p)
			if _, err = os.Stat(name); err == nil || !os.IsNotExist(err) {
				return
			}
		}
		return "", os.ErrNotExist
	}
}

// ShebangReadFile reads given path and returns the content of the file. If file
// starts with Shebang #! , it is replaced with //.
// This function can be used as ReadFile callback in FileImporter.
func ShebangReadFile(path string) ([]byte, string, error) {
	data, err := os.ReadFile(path)
	if err == nil {
		Shebang2Slashes(data)
	}
	// Forward-slash uri for cross-OS consistency (see FileImporter.Import).
	return data, "file:" + filepath.ToSlash(path), err
}

// Shebang2Slashes replaces first two bytes of given p with two slashes if they
// are Shebang chars.
func Shebang2Slashes(p []byte) {
	if len(p) > 1 && string(p[:2]) == "#!" {
		copy(p, "//")
	}
}

// writeBytecode compiles src, the module of the dialect kind read from disk, on its own
// and writes it beside its file (name.gadb): its bytecode to link, or nil
// when it does not compile alone (it names builtins of the application) or it
// is not on disk.
func (m *FileImporter) writeBytecode(module *gad.ModuleSpec, src []byte, kind gad.SourceKind) *gad.Bytecode {
	if _, err := os.Stat(module.Name); err != nil {
		return nil // a Fallback's: nowhere to write
	}
	// the modules it imports: the program's, files from where it is
	var mm *gad.ModuleMap
	if m.ModuleMap != nil {
		mm = m.ModuleMap.Fork(module.Name)
	} else {
		mm = gad.NewModuleMap().SetExtImporter(m.Fork(module.Name))
	}
	data, err := encoder.CompileModuleWith(module.Name, src, kind, mm, m.Builtins)
	if err != nil {
		return nil
	}
	bc, err := encoder.DecodeModule(data)
	if err != nil {
		return nil
	}
	out := strings.TrimSuffix(module.Name, filepath.Ext(module.Name)) + BytecodeExt
	if err := os.WriteFile(out, data, 0o644); err != nil {
		return nil // read-only: compiled from its source next time too
	}
	return bc
}
