package xboxfs

import (
	"fmt"
	"io"
	"strings"
)

// MkdirAll creates p and any missing parents. The drive itself ("/Hdd1") is
// never created.
func MkdirAll(fs FS, p string) error {
	parts := strings.Split(strings.Trim(Clean(p), "/"), "/")
	if len(parts) < 2 {
		return nil
	}
	cur := "/" + parts[0]
	for _, part := range parts[1:] {
		cur += "/" + part
		if err := fs.Mkdir(cur); err != nil {
			return err
		}
	}
	return nil
}

// RemoveAll deletes p and everything under it. A missing path is not an
// error.
func RemoveAll(fs FS, p string) error {
	if _, err := fs.Size(p); err == nil {
		// Some servers answer SIZE for directories too; try a plain delete
		// first and fall through to the directory walk if it refuses.
		if err := fs.Remove(p); err == nil {
			return nil
		}
	}
	entries, err := fs.List(p)
	if err != nil {
		if IsNotExist(err) {
			return nil
		}
		// Not a listable directory: maybe a file Size could not see.
		if rmErr := fs.Remove(p); rmErr == nil || IsNotExist(rmErr) {
			return nil
		}
		return err
	}
	for _, e := range entries {
		child := Join(p, e.Name)
		if e.Dir {
			if err := RemoveAll(fs, child); err != nil {
				return err
			}
		} else if err := fs.Remove(child); err != nil && !IsNotExist(err) {
			return err
		}
	}
	return fs.RemoveDir(p)
}

// ReadFile reads a whole (small) file.
func ReadFile(fs FS, p string) ([]byte, error) {
	r, err := fs.Open(p)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(r)
}

// WriteFile writes data to p, replacing any existing file.
func WriteFile(fs FS, p string, data []byte) error {
	return fs.Create(p, strings.NewReader(string(data)), int64(len(data)))
}

// WalkFunc is called for every entry under the walked root. Returning
// SkipDir from a directory's call skips its contents.
type WalkFunc func(p string, e Entry) error

// SkipDir tells Walk not to descend into the current directory.
var SkipDir = fmt.Errorf("skip this directory")

// Walk visits every entry under root, depth first, parents before children.
func Walk(fs FS, root string, fn WalkFunc) error {
	entries, err := fs.List(root)
	if err != nil {
		return err
	}
	for _, e := range entries {
		p := Join(root, e.Name)
		err := fn(p, e)
		if e.Dir {
			if err == SkipDir {
				continue
			}
			if err != nil {
				return err
			}
			if err := Walk(fs, p, fn); err != nil {
				return err
			}
			continue
		}
		if err != nil && err != SkipDir {
			return err
		}
	}
	return nil
}

// DirSize totals the sizes of every file under p.
func DirSize(fs FS, p string) (int64, error) {
	var total int64
	err := Walk(fs, p, func(_ string, e Entry) error {
		if !e.Dir {
			total += e.Size
		}
		return nil
	})
	return total, err
}
