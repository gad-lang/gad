# The Files A Template Reads

A template reads only its **roots** (gad-lang/gad#30): the rendered file, every
module it imports, file it includes or embeds, and what `gad.parseFile` reads
resolve in them. An absolute path elsewhere, a `../` above them, a symbolic link
out of them is refused (`importers.ErrOutsideRoots`). The templates of a site can
be written by its users: they never read the application's secrets.

## The roots of a Render

`Render.Roots` is an `importers.FileSystem`: its **layers**, in order, each a
name, the directory its files are named by and its files. A directory on disk is
read by `os.OpenRoot` (no `..`, no symbolic link out of it), opened at each read
and never held open between them; two layers of the
same directory overlay it (a file of the first that has it).

Unset, the roots are the template tree (`workDir`, or the rendered file's
directory) and its `Fallback`, two layers of the same directory:

```go
r := gadx.NewRender("public/templates")
r.Fallback = libraryTemplates // embed.FS: below the tree's own files
```

Several roots, as `GADPATH` (a plain import name in each, in order):

```go
roots, err := importers.NewFileSystem(
	importers.Layer{Name: "site", Dir: "public/templates"},
	importers.Layer{Name: "theme", Dir: "themes/default"},
	importers.Layer{Name: "library", Dir: "public/templates", FS: libraryTemplates},
)
r.Roots = roots
```

`Render.Unsafe` reads as before the roots — any file a template names. Never for
templates its users write.

## Other files: a FileSystem in the globals

A template reads any other file only through what the application gives it: a
`gadx.FileSystem` of the layers it chooses (its assets, its uploads), in the
globals. Its paths are relative to its root (`/x` is its root's `x`, nothing is
above it); read only; a file larger than `MaxRead` (8 MiB) and a listing longer
than `MaxEntries` (10000) are refused.

```go
assets, _ := importers.NewFileSystem(importers.Layer{Name: "assets", Dir: "public/static"})
r.Render(w, "page.gadx", gad.Dict{"Files": gadx.NewFileSystem(assets)})
```

| Method | Gives |
|---|---|
| `read(path)` | the file, `bytes` |
| `readText(path)` | the file, `str` |
| `exists(path)` | `bool` |
| `stat(path)` | `{name, size, modTime, isDir}` |
| `list(dir = ".")` | `[{name, isDir, size}]`, the layers together |
| `glob(pattern)` | `[str]` |
| `sub(dir)` | a `FileSystem` whose root is `dir` |
| `layer(name)` | a `FileSystem` of one layer alone (`nil`: none) |
| `layers()` | the names of its layers |

In a template:

```text
@main
    style {=raw Files.readText("css/print.css")}
    ul
        ~ for f in Files.sub("images").list()
            li {f.name}
```

Its type is the class `FileSystem` (`typeName(Files)`), made in Go; its methods
are the object's own, without reflection.
