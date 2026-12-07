// Package xboxfstest provides an in-memory xboxfs.FS for tests.
package xboxfstest

import (
	"bytes"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"

	"godsend/infrastructure/xboxfs"
)

// Mem is a shared in-memory console. Sessions opened with Session share it.
type Mem struct {
	mu    sync.Mutex
	files map[string][]byte
	dirs  map[string]bool
	names map[string]string // lowercase key -> path as first written
	// Calls records operations as "op path" for assertions.
	Calls []string
}

// New returns an empty console with the given drives.
func New(drives ...string) *Mem {
	m := &Mem{files: map[string][]byte{}, dirs: map[string]bool{"/": true}, names: map[string]string{}}
	for _, d := range drives {
		m.dirs[m.name("/"+d)] = true
	}
	return m
}

func key(p string) string { return strings.ToLower(xboxfs.Clean(p)) }

// name records p's spelling (first writer wins, like a case-insensitive FS)
// and returns its key. Callers hold m.mu.
func (m *Mem) name(p string) string {
	k := key(p)
	if _, ok := m.names[k]; !ok {
		m.names[k] = xboxfs.Clean(p)
	}
	return k
}

func (m *Mem) leaf(k string) string {
	_, l := xboxfs.Split(m.names[k])
	return l
}

// Put adds a file, creating parent directories.
func (m *Mem) Put(p string, data []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p = xboxfs.Clean(p)
	for d, _ := xboxfs.Split(p); d != "/"; d, _ = xboxfs.Split(d) {
		m.dirs[m.name(d)] = true
	}
	m.files[m.name(p)] = append([]byte(nil), data...)
}

// Get returns a file's contents.
func (m *Mem) Get(p string) ([]byte, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.files[key(p)]
	return b, ok
}

// Session returns an FS over this console, tagged with a backend name.
func (m *Mem) Session(backend string) xboxfs.FS { return &memFS{m: m, backend: backend} }

type memFS struct {
	m       *Mem
	backend string
	closed  bool
}

func (f *memFS) rec(op, p string) {
	f.m.Calls = append(f.m.Calls, op+" "+xboxfs.Clean(p))
}

func notExist(p string) error { return fmt.Errorf("%s: %w", p, xboxfs.ErrNotExist) }

func (f *memFS) Backend() string { return f.backend }

func (f *memFS) Drives() ([]string, error) {
	es, err := f.List("/")
	var out []string
	for _, e := range es {
		out = append(out, e.Name)
	}
	return out, err
}

func (f *memFS) List(dir string) ([]xboxfs.Entry, error) {
	f.m.mu.Lock()
	defer f.m.mu.Unlock()
	f.rec("list", dir)
	d := key(dir)
	if !f.m.dirs[d] {
		return nil, notExist(dir)
	}
	prefix := strings.TrimSuffix(d, "/") + "/"
	seen := map[string]xboxfs.Entry{}
	for k := range f.m.dirs {
		if k != d && strings.HasPrefix(k, prefix) && !strings.Contains(k[len(prefix):], "/") {
			seen[k] = xboxfs.Entry{Name: f.m.leaf(k), Dir: true}
		}
	}
	for k, v := range f.m.files {
		if strings.HasPrefix(k, prefix) && !strings.Contains(k[len(prefix):], "/") {
			seen[k] = xboxfs.Entry{Name: f.m.leaf(k), Size: int64(len(v))}
		}
	}
	out := make([]xboxfs.Entry, 0, len(seen))
	for _, e := range seen {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (f *memFS) Size(p string) (int64, error) {
	f.m.mu.Lock()
	defer f.m.mu.Unlock()
	b, ok := f.m.files[key(p)]
	if !ok {
		return 0, notExist(p)
	}
	return int64(len(b)), nil
}

func (f *memFS) Open(p string) (io.ReadCloser, error) {
	b, ok := f.m.Get(p)
	if !ok {
		return nil, notExist(p)
	}
	f.m.mu.Lock()
	f.rec("open", p)
	f.m.mu.Unlock()
	return io.NopCloser(bytes.NewReader(b)), nil
}

func (f *memFS) ReadHead(p string, n int) ([]byte, error) {
	b, ok := f.m.Get(p)
	if !ok {
		return nil, notExist(p)
	}
	if len(b) > n {
		b = b[:n]
	}
	return b, nil
}

func (f *memFS) Create(p string, r io.Reader, size int64) error {
	data, err := io.ReadAll(io.LimitReader(r, size))
	if err != nil {
		return err
	}
	if int64(len(data)) != size {
		return fmt.Errorf("short write: %d/%d", len(data), size)
	}
	f.m.mu.Lock()
	dir, _ := xboxfs.Split(p)
	ok := f.m.dirs[key(dir)]
	f.rec("create", p)
	f.m.mu.Unlock()
	if !ok {
		return notExist(dir)
	}
	f.m.Put(p, data)
	return nil
}

func (f *memFS) Mkdir(p string) error {
	f.m.mu.Lock()
	defer f.m.mu.Unlock()
	f.rec("mkdir", p)
	dir, _ := xboxfs.Split(p)
	if !f.m.dirs[key(dir)] {
		return notExist(dir)
	}
	f.m.dirs[f.m.name(p)] = true
	return nil
}

func (f *memFS) Remove(p string) error {
	f.m.mu.Lock()
	defer f.m.mu.Unlock()
	f.rec("remove", p)
	if _, ok := f.m.files[key(p)]; !ok {
		return notExist(p)
	}
	delete(f.m.files, key(p))
	return nil
}

func (f *memFS) RemoveDir(p string) error {
	f.m.mu.Lock()
	defer f.m.mu.Unlock()
	f.rec("rmdir", p)
	k := key(p)
	if !f.m.dirs[k] {
		return notExist(p)
	}
	for o := range f.m.files {
		if strings.HasPrefix(o, k+"/") {
			return fmt.Errorf("directory not empty")
		}
	}
	for o := range f.m.dirs {
		if strings.HasPrefix(o, k+"/") {
			return fmt.Errorf("directory not empty")
		}
	}
	delete(f.m.dirs, k)
	return nil
}

func (f *memFS) Rename(from, to string) error {
	f.m.mu.Lock()
	defer f.m.mu.Unlock()
	f.rec("rename", from)
	fk, tk := key(from), key(to)
	if b, ok := f.m.files[fk]; ok {
		delete(f.m.files, fk)
		delete(f.m.names, fk)
		f.m.files[f.m.name(to)] = b
		return nil
	}
	if !f.m.dirs[fk] {
		return notExist(from)
	}
	for k, v := range f.m.files {
		if strings.HasPrefix(k, fk+"/") {
			nk := tk + k[len(fk):]
			f.m.names[nk] = xboxfs.Clean(to) + f.m.names[k][len(fk):]
			delete(f.m.files, k)
			delete(f.m.names, k)
			f.m.files[nk] = v
		}
	}
	for k := range f.m.dirs {
		if k == fk || strings.HasPrefix(k, fk+"/") {
			nk := tk + k[len(fk):]
			f.m.names[nk] = xboxfs.Clean(to) + f.m.names[k][len(fk):]
			delete(f.m.dirs, k)
			delete(f.m.names, k)
			f.m.dirs[nk] = true
		}
	}
	return nil
}

func (f *memFS) Close() error { f.closed = true; return nil }
func (f *memFS) Abort()       {}
