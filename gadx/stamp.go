package gadx

import (
	"crypto/sha256"
	"io/fs"
	"os"
	"sync"
	"time"
)

// fileStamp is a file as a template was compiled with it: its time, its
// size and the sum of its content. A file whose time changed and whose
// content did not — every file of a release of the site swapped in, say, its
// time the commit's — does not recompile the template.
type fileStamp struct {
	mod  time.Time
	size int64
	sum  [sha256.Size]byte
	// summed says sum is the content's (a file not read has none)
	summed bool
	// fallback: the file was read from the Fallback (no file of workDir)
	fallback bool
}

// sums memoizes the sums of the files by their time and size: a file is
// read again only when either changes.
type sums struct {
	mu sync.Mutex
	m  map[string]fileStamp
}

// of is the stamp of the file p, fi its os.Stat.
func (s *sums) of(p string, fi fs.FileInfo) fileStamp {
	s.mu.Lock()
	c, ok := s.m[p]
	s.mu.Unlock()
	if ok && c.size == fi.Size() && c.mod.Equal(fi.ModTime()) {
		return c
	}
	st := fileStamp{mod: fi.ModTime(), size: fi.Size()}
	if b, err := os.ReadFile(p); err == nil {
		st.sum, st.summed = sha256.Sum256(b), true
	}
	s.mu.Lock()
	if s.m == nil {
		s.m = make(map[string]fileStamp)
	}
	s.m[p] = st
	s.mu.Unlock()
	return st
}

// same says the file p, fi its os.Stat, is as stamped: its time and size
// the same, or its content (its stamp then given its new time).
func (s *sums) same(p string, fi fs.FileInfo, st *fileStamp) bool {
	if fi.Size() != st.size {
		return false
	}
	if fi.ModTime().Equal(st.mod) {
		return true
	}
	if !st.summed {
		return false
	}
	now := s.of(p, fi)
	if now.summed && now.sum == st.sum {
		*st = now
		return true
	}
	return false
}
