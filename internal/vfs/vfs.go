// Package vfs is the only package that touches users' files.
//
// Every operation resolves the path itself, one part at a time, asks
// access.Decide about both the requested and the resolved path, and then opens
// the resolved path through os.Root, which cannot leave the user's folder even
// if something on disk changes in between.
package vfs

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"github.com/tfb414/shelflatch/internal/access"
)

var (
	ErrInvalid = errors.New("that path is not valid")
	ErrOutside = errors.New("that link points outside your folder")
	ErrExists  = errors.New("something with that name already exists")
	ErrIsDir   = errors.New("that is a folder")
	ErrNotDir  = errors.New("that is not a folder")
	ErrSpecial = errors.New("only normal files and folders can be opened")
	ErrTree    = errors.New("that folder contains items you may not change, so nothing was done")
	ErrInside  = errors.New("a folder cannot be put inside itself")
	ErrOffset  = errors.New("upload is at a different position")
	ErrTooBig  = errors.New("more data was sent than announced")
	ErrChanged = errors.New("the file was changed by someone else")
	ErrBinary  = errors.New("this is not a text file")
	ErrTooLong = errors.New("the file is too large to edit here")
	// ErrLeftover comes with a move that did arrive.
	ErrLeftover = errors.New("everything was copied, but the original could not be removed completely")
)

// mu makes "resolve, decide, act" one step with respect to other requests, so
// a user cannot swap a folder for a link between the check and the action.
// It is held only for short system calls, never while copying data.
var mu sync.RWMutex

// Options describe one user's view of the disk.
type Options struct {
	Root    string // the served folder
	Scope   string // the user's folder inside it, starting with "/"
	Subject *access.Subject
	// Protect lists files that are never served, such as our own database. A
	// file that does not exist yet cannot be created through the server either.
	Protect  []string
	FileMode fs.FileMode
	DirMode  fs.FileMode
}

// FS is a user's folder, or a shared folder inside it.
type FS struct {
	root    *os.Root
	home    string   // the user's folder on disk
	bases   []string // absolute paths that mean this root, for absolute links
	reqBase string   // where this root sits in the user's folder, as asked for
	canBase string   // and as resolved
	sub     *access.Subject
	guards  []fs.FileInfo
	private []string // protected files in this folder, whether they exist or not
	inside  bool     // there is a protected file somewhere in this folder
	opt     Options
}

// ScopeDir is the folder on disk for a scope.
func ScopeDir(root, scope string) string {
	return filepath.Join(root, filepath.FromSlash(path.Clean("/"+scope)))
}

// Open opens a user's folder. Close it when done.
func Open(o Options) (*FS, error) {
	if o.Subject == nil {
		return nil, access.ErrDenied
	}
	if o.FileMode == 0 {
		o.FileMode = 0o640
	}
	if o.DirMode == 0 {
		o.DirMode = 0o750
	}
	o.FileMode, o.DirMode = o.FileMode&0o777|0o600, o.DirMode&0o777|0o700
	dir, err := filepath.Abs(ScopeDir(o.Root, o.Scope))
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	f := &FS{root: root, home: dir, bases: []string{dir}, reqBase: "/", canBase: "/", sub: o.Subject, opt: o}
	if real, err := filepath.EvalSymlinks(dir); err == nil && real != dir {
		f.bases = append(f.bases, real)
	}
	for _, p := range o.Protect {
		if fi, err := os.Stat(p); err == nil {
			f.guards = append(f.guards, fi)
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			continue
		}
		at := []string{abs}
		if real, err := filepath.EvalSymlinks(filepath.Dir(abs)); err == nil {
			at = append(at, filepath.Join(real, filepath.Base(abs)))
		}
		if real, err := filepath.EvalSymlinks(abs); err == nil {
			at = append(at, real)
		}
		for _, a := range at {
			if r, ok := f.insideBase(a); ok {
				f.private = append(f.private, path.Clean("/"+filepath.ToSlash(r)))
				f.inside = true
			}
		}
	}
	if len(f.sub.Rules) > 0 && f.ignoresCase() {
		f.sub = f.sub.Respelled(f.spell)
	}
	return f, nil
}

func (f *FS) Close() error { return f.root.Close() }

// Sub returns the view of one shared folder. Links leading out of the shared
// folder stop working in it, even when they stay in the owner's folder.
func (f *FS) Sub(p string) (*FS, error) {
	mu.RLock()
	defer mu.RUnlock()
	t, err := f.resolve(p, true)
	if err != nil {
		return nil, err
	}
	if err := f.decide(access.Share, t); err != nil {
		return nil, err
	}
	if t.info == nil {
		return nil, fs.ErrNotExist
	}
	if !t.info.IsDir() {
		return nil, ErrNotDir
	}
	root, err := f.root.OpenRoot(rel(t.can))
	if err != nil {
		return nil, err
	}
	s := *f
	s.root = root
	s.bases = nil
	for _, b := range f.bases {
		s.bases = append(s.bases, filepath.Join(b, filepath.FromSlash(t.can)))
	}
	s.reqBase, s.canBase = path.Join(f.reqBase, t.req), path.Join(f.canBase, t.can)
	return &s, nil
}

// target is a resolved path. req and can are relative to this root.
type target struct {
	req, can string
	info     fs.FileInfo // nil if nothing is there
	fold     bool
	link     bool // a symbolic link was followed at the end of the path
	dangling bool // ... and it led to nothing
}

func rel(p string) string {
	if p == "/" {
		return "."
	}
	return filepath.FromSlash(p[1:])
}

// Clean checks a path from outside and returns it as "/a/b".
func Clean(p string) (string, error) {
	if strings.ContainsRune(p, 0) || len(p) > 8192 {
		return "", ErrInvalid
	}
	for part := range strings.SplitSeq(p, "/") {
		if part == ".." {
			return "", ErrInvalid
		}
		if runtime.GOOS == "windows" && part != "" && (strings.ContainsAny(part, `\:`) || !filepath.IsLocal(part) ||
			strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ")) {
			return "", ErrInvalid
		}
	}
	return path.Clean("/" + p), nil
}

func parts(p string) []string {
	var out []string
	for s := range strings.SplitSeq(p, "/") {
		if s != "" && s != "." {
			out = append(out, s)
		}
	}
	return out
}

// resolve follows every symbolic link itself. With follow false, a link at the
// very end of the path is returned as the link.
func (f *FS) resolve(p string, follow bool) (target, error) {
	req, err := Clean(p)
	if err != nil {
		return target{}, err
	}
	t := target{req: req, can: "/"}
	pending := parts(req)
	hops := 0
	careful := len(f.sub.Rules) > 0
	t.info, err = f.root.Lstat(".")
	if err != nil {
		return t, err
	}
	for len(pending) > 0 {
		name := pending[0]
		pending = pending[1:]
		if name == ".." { // only ever from a link's target
			if t.can == "/" {
				return t, ErrOutside
			}
			t.can = path.Dir(t.can)
			t.info, err = f.root.Lstat(rel(t.can))
			if err != nil {
				return t, err
			}
			continue
		}
		next := path.Join(t.can, name)
		fi, err := f.root.Lstat(rel(next))
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
				if len(pending) == 0 && errors.Is(err, fs.ErrNotExist) {
					t.can, t.info, t.dangling = next, nil, t.link
					return t, nil
				}
				return t, fs.ErrNotExist
			}
			return t, err
		}
		if careful {
			if f.sub.Fold || f.sameIgnoringCase(t.can, name, fi) {
				t.fold = true
				next = path.Join(t.can, f.trueName(t.can, name, fi))
			}
		}
		if fi.Mode()&fs.ModeSymlink == 0 {
			t.can, t.info = next, fi
			continue
		}
		last := len(pending) == 0
		if last && !follow {
			t.can, t.info = next, fi
			// A link that leads out is not part of the user's folder, so it is
			// not theirs to move or delete either.
			if _, err := f.resolve(p, true); errors.Is(err, ErrOutside) {
				return t, ErrOutside
			}
			return t, nil
		}
		if hops++; hops > 40 {
			return t, ErrOutside
		}
		if last {
			t.link = true
		}
		dest, err := f.root.Readlink(rel(next))
		if err != nil {
			return t, err
		}
		if filepath.IsAbs(dest) {
			inside, ok := f.insideBase(dest)
			if !ok {
				return t, ErrOutside
			}
			t.can, dest = "/", inside
			if t.info, err = f.root.Lstat("."); err != nil {
				return t, err
			}
		}
		pending = append(parts(filepath.ToSlash(dest)), pending...)
	}
	return t, nil
}

func (f *FS) insideBase(abs string) (string, bool) {
	// Do not clean the target: "x/.." means something else if x is a link.
	for _, b := range f.bases {
		if abs == b {
			return "", true
		}
		if r, ok := strings.CutPrefix(abs, strings.TrimSuffix(b, string(filepath.Separator))+string(filepath.Separator)); ok {
			return r, true
		}
	}
	return "", false
}

// decide puts a resolved path to the gate and keeps our own files private.
func (f *FS) decide(op access.Op, t target) error {
	if err := f.sub.Decide(op, access.Target{
		Requested: path.Join(f.reqBase, t.req), Canonical: path.Join(f.canBase, t.can), Fold: t.fold,
	}); err != nil {
		return err
	}
	if f.guarded(t.info) || f.reservedPlace(path.Join(f.canBase, t.can)) {
		return access.ErrDenied
	}
	return nil
}

// reservedPlace reports whether p, a real path in the user's folder, is where a
// protected file is or would be.
func (f *FS) reservedPlace(p string) bool {
	for _, q := range f.private {
		if strings.EqualFold(p, q) {
			return true
		}
		// The folder may be spelled in more than one way.
		if strings.EqualFold(path.Base(p), path.Base(q)) && f.sameDir(path.Dir(p), path.Dir(q)) {
			return true
		}
	}
	return false
}

func (f *FS) sameDir(a, b string) bool {
	x, err := os.Stat(ScopeDir(f.home, a))
	if err != nil {
		return false
	}
	y, err := os.Stat(ScopeDir(f.home, b))
	return err == nil && os.SameFile(x, y)
}

// holdsPrivate reports whether a protected file is, or would be, below dir.
func (f *FS) holdsPrivate(dir fs.FileInfo) bool {
	for _, q := range f.private {
		for d := path.Dir(q); ; d = path.Dir(d) {
			if fi, err := os.Stat(ScopeDir(f.home, d)); err == nil && os.SameFile(fi, dir) {
				return true
			}
			if d == "/" {
				break
			}
		}
	}
	return false
}

func (f *FS) guarded(fi fs.FileInfo) bool {
	if fi == nil {
		return false
	}
	for _, g := range f.guards {
		if os.SameFile(g, fi) {
			return true
		}
	}
	return false
}

// find resolves, decides and requires that something is there.
func (f *FS) find(op access.Op, p string, follow bool) (target, error) {
	t, err := f.resolve(p, follow)
	if err != nil {
		// Ask the gate about the requested path first, so that a refusal does
		// not reveal whether something exists.
		if t.req != "" && f.decide(op, target{req: t.req, can: t.req}) != nil {
			return t, access.ErrDenied
		}
		return t, err
	}
	if err := f.decide(op, t); err != nil {
		return t, err
	}
	if t.info == nil {
		return t, fs.ErrNotExist
	}
	return t, nil
}

// File kinds.
const (
	KindDir     = "dir"
	KindFile    = "file"
	KindSpecial = "special"
)

// Entry describes one item.
type Entry struct {
	Name     string    `json:"name"`
	Kind     string    `json:"kind"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified"`
	Link     bool      `json:"link,omitempty"`
	Broken   bool      `json:"broken,omitempty"` // link that leads nowhere usable
}

func entry(name string, fi fs.FileInfo) Entry {
	e := Entry{Name: name, Modified: fi.ModTime().UTC(), Kind: KindSpecial}
	switch {
	case fi.IsDir():
		e.Kind = KindDir
	case fi.Mode().IsRegular():
		e.Kind, e.Size = KindFile, fi.Size()
	}
	return e
}

// Stat describes one path the user may do op to.
func (f *FS) Stat(op access.Op, p string) (Entry, error) {
	mu.RLock()
	defer mu.RUnlock()
	t, err := f.find(op, p, true)
	if err != nil {
		return Entry{}, err
	}
	return entry(path.Base(t.req), t.info), nil
}

// List returns what the user may see in a folder.
func (f *FS) List(p string) ([]Entry, error) {
	mu.RLock()
	defer mu.RUnlock()
	t, err := f.find(access.List, p, true)
	if err != nil {
		return nil, err
	}
	names, err := f.names(t)
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(names))
	for _, name := range names {
		c, err := f.child(t, name)
		if err != nil {
			continue // gone since we read the folder
		}
		if f.decide(access.List, c) != nil {
			continue
		}
		e := entry(name, c.info)
		if c.info.Mode()&fs.ModeSymlink != 0 {
			e.Link = true
			d, err := f.resolve(path.Join(t.req, name), true)
			switch {
			case errors.Is(err, ErrOutside):
				continue // not part of this user's folder
			case err != nil || d.info == nil:
				e.Broken = true
			case f.decide(access.List, d) != nil:
				continue
			default:
				e = entry(name, d.info)
				e.Link = true
			}
		}
		out = append(out, e)
	}
	return out, nil
}

func (f *FS) names(t target) ([]string, error) {
	if !t.info.IsDir() {
		return nil, ErrNotDir
	}
	d, err := f.root.Open(rel(t.can))
	if err != nil {
		return nil, err
	}
	defer d.Close()
	return d.Readdirnames(-1)
}

// child describes an item found by reading folder t. Links are not followed.
func (f *FS) child(t target, name string) (target, error) {
	c := target{req: path.Join(t.req, name), can: path.Join(t.can, name), fold: t.fold}
	var err error
	c.info, err = f.root.Lstat(rel(c.can))
	return c, err
}

// OpenFile opens a normal file for reading.
func (f *FS) OpenFile(p string) (*os.File, fs.FileInfo, error) {
	return f.open(access.Read, p)
}

func (f *FS) open(op access.Op, p string) (*os.File, fs.FileInfo, error) {
	mu.RLock()
	defer mu.RUnlock()
	t, err := f.find(op, p, true)
	if err != nil {
		return nil, nil, err
	}
	return f.openTarget(t)
}

func (f *FS) openTarget(t target) (*os.File, fs.FileInfo, error) {
	if t.info.IsDir() {
		return nil, nil, ErrIsDir
	}
	if !t.info.Mode().IsRegular() {
		return nil, nil, ErrSpecial
	}
	// O_NONBLOCK: if a pipe took the file's place, do not hang on it.
	h, err := f.root.OpenFile(rel(t.can), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	fi, err := h.Stat()
	if err != nil || !fi.Mode().IsRegular() || !os.SameFile(fi, t.info) {
		h.Close()
		if err == nil {
			err = ErrChanged
		}
		return nil, nil, err
	}
	return h, fi, nil
}

// --- file systems that ignore case ---

func swapCase(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsUpper(r) {
			return unicode.ToLower(r)
		}
		return unicode.ToUpper(r)
	}, s)
}

// sameIgnoringCase reports whether name can also be reached in another case.
func (f *FS) sameIgnoringCase(dir, name string, fi fs.FileInfo) bool {
	alt := swapCase(name)
	if alt == name {
		return false
	}
	o, err := f.root.Lstat(rel(path.Join(dir, alt)))
	return err == nil && os.SameFile(fi, o)
}

// ignoresCase looks at the user's folder as a whole.
func (f *FS) ignoresCase() bool {
	if d, err := f.root.Open("."); err == nil {
		names, _ := d.Readdirnames(50)
		d.Close()
		for _, n := range names {
			if swapCase(n) == n {
				continue
			}
			if fi, err := f.root.Lstat(n); err == nil {
				return f.sameIgnoringCase("/", n, fi)
			}
		}
	}
	return runtime.GOOS == "darwin" || runtime.GOOS == "windows"
}

// trueName returns the name as the folder itself stores it.
func (f *FS) trueName(dir, name string, fi fs.FileInfo) string {
	d, err := f.root.Open(rel(dir))
	if err != nil {
		return name
	}
	defer d.Close()
	names, _ := d.Readdirnames(-1)
	for _, n := range names {
		if n == name {
			return name
		}
	}
	// Prefer the entry that differs only in case, so that hard links to the
	// same file under another name are not mistaken for it.
	other := ""
	for _, n := range names {
		o, err := f.root.Lstat(rel(path.Join(dir, n)))
		if err != nil || !os.SameFile(o, fi) {
			continue
		}
		if strings.EqualFold(n, name) {
			return n
		}
		other = n
	}
	if other != "" {
		return other
	}
	return name
}

// spell returns a rule's path the way the disk spells it.
func (f *FS) spell(p string) string {
	cur, missing := "/", false
	for _, name := range parts(p) {
		next := path.Join(cur, name)
		if !missing {
			if fi, err := f.root.Lstat(rel(next)); err == nil {
				next = path.Join(cur, f.trueName(cur, name, fi))
			} else {
				missing = true
			}
		}
		cur = next
	}
	return cur
}

// Canonical returns where a path really is, or "" if there is nothing.
func (f *FS) Canonical(p string) string {
	mu.RLock()
	defer mu.RUnlock()
	t, err := f.resolve(p, false)
	if err != nil || t.info == nil {
		return ""
	}
	return t.can
}
