package vfs

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/tfb414/shelflatch/internal/access"
)

func tempName(kind string) string {
	b := make([]byte, 12)
	rand.Read(b)
	return access.Reserved + kind + "-" + hex.EncodeToString(b)
}

// place resolves the spot where something is to be created: the folder is
// resolved, the last name is taken as given and not followed.
func (f *FS) place(op access.Op, p string) (target, error) {
	req, err := Clean(p)
	if err != nil {
		return target{}, err
	}
	if req == "/" {
		return target{}, access.ErrDenied
	}
	if len(path.Base(req)) > 255 {
		return target{}, ErrInvalid
	}
	t, err := f.resolve(p, false)
	if err != nil {
		if f.decide(op, target{req: req, can: req}) != nil {
			return t, access.ErrDenied
		}
		return t, err
	}
	if err := f.decide(op, t); err != nil {
		return t, err
	}
	// Keep the name as typed, so that "a.txt" can be renamed to "A.txt".
	typed := t
	typed.can = path.Join(path.Dir(t.can), path.Base(req))
	if err := f.decide(op, typed); err != nil {
		return t, err
	}
	return typed, nil
}

// Mkdir creates one folder.
func (f *FS) Mkdir(p string) error {
	mu.Lock()
	defer mu.Unlock()
	return f.mkdir(p)
}

func (f *FS) mkdir(p string) error {
	t, err := f.place(access.Create, p)
	if err != nil {
		return err
	}
	if t.info != nil {
		return ErrExists
	}
	return f.root.Mkdir(rel(t.can), f.opt.DirMode)
}

// ensureDir creates missing folders on the way to p, checking each one.
func (f *FS) ensureDir(p string) error {
	cur := "/"
	for _, name := range parts(p) {
		cur = path.Join(cur, name)
		t, err := f.resolve(cur, true)
		if err != nil {
			return err
		}
		if t.info != nil {
			if !t.info.IsDir() {
				return ErrNotDir
			}
			continue
		}
		if err := f.mkdir(cur); err != nil {
			return err
		}
	}
	return nil
}

// walk visits a tree without following links. fn gets the path below the top,
// "" for the top itself.
func (f *FS) walk(t target, sub string, fn func(sub string, c target) error) error {
	if err := fn(sub, t); err != nil {
		return err
	}
	if !t.info.IsDir() {
		return nil
	}
	names, err := f.names(t)
	if err != nil {
		return err
	}
	for _, n := range names {
		if strings.HasPrefix(n, access.Reserved) {
			continue
		}
		c, err := f.child(t, n)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if err := f.walk(c, path.Join(sub, n), fn); err != nil {
			return err
		}
	}
	return nil
}

// checkTree refuses if any item below src, or the place it would land in, is
// off limits.
func (f *FS) checkTree(op access.Op, src target, dst *target) error {
	if len(f.sub.Rules) == 0 && !f.inside {
		return nil
	}
	if op != access.Copy && src.info.IsDir() && f.holdsPrivate(src.info) {
		return ErrTree
	}
	return f.walk(src, "", func(sub string, c target) error { return f.checkItem(op, sub, c, dst) })
}

// checkItem checks one item of a tree, and the place it would land in.
func (f *FS) checkItem(op access.Op, sub string, c target, dst *target) error {
	inner := func(req, can string, fold bool) error {
		return f.sub.Decide(op, access.Target{
			Requested: path.Join(f.reqBase, req), Canonical: path.Join(f.canBase, can), Fold: fold, Inner: true,
		})
	}
	if f.guarded(c.info) || inner(c.req, c.can, c.fold) != nil {
		return ErrTree
	}
	if dst != nil && (inner(path.Join(dst.req, sub), path.Join(dst.can, sub), dst.fold) != nil || f.reservedPlace(path.Join(f.canBase, dst.can, sub))) {
		return ErrTree
	}
	return nil
}

func within(p, dir string, fold bool) bool {
	if fold {
		p, dir = strings.ToLower(p), strings.ToLower(dir)
	}
	return p == dir || strings.HasPrefix(p, dir+"/")
}

// landing checks the destination of a move or copy.
func (f *FS) landing(op access.Op, src target, to string, overwrite bool) (target, error) {
	dst, err := f.place(op, to)
	if err != nil {
		return dst, err
	}
	same := dst.info != nil && os.SameFile(src.info, dst.info)
	if !same && (src.info.IsDir() && within(dst.can, src.can, f.sub.Fold) || within(dst.req, src.req, f.sub.Fold)) {
		return dst, ErrInside
	}
	if dst.info == nil || (op == access.Rename && src.can != dst.can && os.SameFile(src.info, dst.info) && strings.EqualFold(src.can, dst.can)) {
		return dst, nil
	}
	if src.can == dst.can || os.SameFile(src.info, dst.info) {
		return dst, ErrExists
	}
	if !overwrite {
		return dst, ErrExists
	}
	if dst.info.IsDir() || src.info.IsDir() {
		return dst, ErrExists // folders are never replaced
	}
	return dst, f.decide(access.Modify, dst)
}

// rename is replaced in tests, to act like two disks.
var rename = (*os.Root).Rename

// Move renames or moves a file or folder. A link is moved as a link.
func (f *FS) Move(from, to string, overwrite bool) error {
	err := f.move(from, to, overwrite)
	if errors.Is(err, syscall.EXDEV) {
		// Another disk, or another volume mounted into the folder. Once begun,
		// this goes on even if the browser is closed.
		_, err = f.transfer(context.Background(), access.Rename, from, to, overwrite)
	}
	return err
}

func (f *FS) move(from, to string, overwrite bool) error {
	mu.Lock()
	defer mu.Unlock()
	src, err := f.find(access.Rename, from, false)
	if err != nil {
		return err
	}
	dst, err := f.landing(access.Rename, src, to, overwrite)
	if err != nil {
		return err
	}
	if err := f.checkTree(access.Rename, src, &dst); err != nil {
		return err
	}
	return rename(f.root, rel(src.can), rel(dst.can))
}

// Remove deletes a file or a whole folder. A link is removed, not its target.
func (f *FS) Remove(p string) error {
	mu.RLock()
	was, err := f.find(access.Delete, p, false)
	if err == nil {
		err = f.checkTree(access.Delete, was, nil)
	}
	mu.RUnlock()
	if err != nil {
		return err
	}
	mu.Lock()
	t, err := f.find(access.Delete, p, false)
	if err == nil && (t.can != was.can || !os.SameFile(t.info, was.info)) {
		err = ErrChanged
	}
	if err != nil || !t.info.IsDir() {
		if err == nil {
			err = f.root.Remove(rel(t.can))
		}
		mu.Unlock()
		return err
	}
	// Emptying a large folder takes time. Put it aside under a private name
	// first, so nothing can be moved into its place meanwhile.
	aside := path.Join(path.Dir(t.can), tempName("delete"))
	err = f.root.Rename(rel(t.can), rel(aside))
	mu.Unlock()
	if err != nil {
		return err
	}
	return f.empty(aside, t.can)
}

// empty deletes something that was put aside. If that fails, what is left is
// shown again under its old name instead of being hidden.
func (f *FS) empty(aside, was string) error {
	err := f.root.RemoveAll(rel(aside))
	if err != nil {
		mu.Lock()
		defer mu.Unlock()
		if _, serr := f.root.Lstat(rel(was)); errors.Is(serr, fs.ErrNotExist) {
			f.root.Rename(rel(aside), rel(was))
		}
	}
	return err
}

// Copy copies a file or folder. The copy appears under its name only when it
// is complete. It returns how many pipes, devices and sockets were left out.
func (f *FS) Copy(ctx context.Context, from, to string, overwrite bool) (skipped int, err error) {
	return f.transfer(ctx, access.Copy, from, to, overwrite)
}

// version identifies the state of one item, to notice changes during a move.
func version(fi fs.FileInfo) string {
	if fi.IsDir() {
		return "dir"
	}
	return fi.Mode().Type().String() + Tag(fi)
}

// transfer copies, for Copy. For a move to another disk (Rename) it copies
// links as links, leaves nothing out, and then removes the original, but only
// if that did not change meanwhile.
func (f *FS) transfer(ctx context.Context, op access.Op, from, to string, overwrite bool) (skipped int, err error) {
	moving := op == access.Rename
	mu.RLock()
	src, err := f.find(op, from, !moving)
	var dst target
	if err == nil {
		dst, err = f.landing(op, src, to, overwrite)
	}
	if err == nil && !src.info.IsDir() && !src.info.Mode().IsRegular() && !(moving && src.info.Mode()&fs.ModeSymlink != 0) {
		err = ErrSpecial
	}
	if err == nil {
		err = f.checkTree(op, src, &dst)
	}
	mu.RUnlock()
	if err != nil {
		return 0, err
	}
	stage := path.Join(path.Dir(dst.can), tempName("copy"))
	defer func() {
		if err != nil {
			f.root.RemoveAll(rel(stage))
		}
	}()
	type stamp struct {
		p  string
		fi fs.FileInfo
	}
	var dirs []stamp
	seen := map[string]string{} // what was copied, for a move
	err = f.walk(src, "", func(sub string, c target) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		c, err := f.again(c, !moving && c.can == src.can)
		if err == nil {
			err = f.checkItem(op, sub, c, &dst)
		}
		if err != nil {
			return err
		}
		if moving {
			seen[sub] = version(c.info)
		}
		out := path.Join(stage, sub)
		switch m := c.info.Mode(); {
		case m.IsDir():
			dirs = append(dirs, stamp{out, c.info})
			return f.root.Mkdir(rel(out), m.Perm()|0o700)
		case m&fs.ModeSymlink != 0:
			// Copy the content a link stands for: the link itself would point
			// somewhere else from its new place. Links to folders, and links
			// the user may not follow, are copied as links.
			if !moving {
				mu.RLock()
				real, err := f.find(access.Copy, c.req, true)
				mu.RUnlock()
				if err == nil && real.info.Mode().IsRegular() {
					return f.copyFile(ctx, real, out)
				}
			}
			dest, err := f.root.Readlink(rel(c.can))
			if err != nil {
				return err
			}
			return f.root.Symlink(dest, rel(out))
		case m.IsRegular():
			return f.copyFile(ctx, c, out)
		case moving:
			return ErrSpecial // it would be lost
		default:
			skipped++
			return nil
		}
	})
	if err != nil {
		return 0, err
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		f.root.Chtimes(rel(dirs[i].p), dirs[i].fi.ModTime(), dirs[i].fi.ModTime())
		f.root.Chmod(rel(dirs[i].p), dirs[i].fi.Mode().Perm())
	}
	aside := path.Join(path.Dir(src.can), tempName("move"))
	err = func() error {
		mu.Lock()
		defer mu.Unlock()
		now, err := f.landing(op, src, to, overwrite)
		if err != nil {
			return err
		}
		if now.can != dst.can {
			return ErrChanged
		}
		if !moving {
			return f.root.Rename(rel(stage), rel(dst.can))
		}
		if err := f.unchanged(from, src, seen); err != nil {
			return err
		}
		if err := f.root.Rename(rel(src.can), rel(aside)); err != nil {
			return err
		}
		if err := f.root.Rename(rel(stage), rel(dst.can)); err != nil {
			return errors.Join(err, f.root.Rename(rel(aside), rel(src.can)))
		}
		return nil
	}()
	if err != nil {
		return 0, err
	}
	if moving {
		// The copy is complete and in place, so keep it whatever happens now.
		if err := f.empty(aside, src.can); err != nil {
			return 0, fmt.Errorf("%w: %w", ErrLeftover, err)
		}
	}
	return skipped, nil
}

// unchanged checks that a tree is still exactly what was copied.
func (f *FS) unchanged(from string, src target, seen map[string]string) error {
	now, err := f.find(access.Rename, from, false)
	if err != nil {
		return err
	}
	if now.can != src.can || !os.SameFile(now.info, src.info) {
		return ErrChanged
	}
	n := 0
	err = f.walk(now, "", func(sub string, c target) error {
		if n++; seen[sub] != version(c.info) {
			return ErrChanged
		}
		return nil
	})
	if err == nil && n != len(seen) {
		err = ErrChanged
	}
	return err
}

// again resolves an item found by walk once more, because it may have been
// replaced since. openTarget then insists on exactly this file.
func (f *FS) again(c target, follow bool) (target, error) {
	mu.RLock()
	defer mu.RUnlock()
	now, err := f.resolve(c.req, follow)
	if err != nil {
		return now, err
	}
	if now.info == nil || now.can != c.can || !os.SameFile(now.info, c.info) {
		return now, ErrChanged
	}
	return now, nil
}

// still checks that a resolved folder is where it was, and that no part of the
// way there became a link. Otherwise the items below it would be judged by the
// old path but read from the new place. The caller holds mu until it has the
// info of the item it wants; openTarget then insists on exactly that file.
func (f *FS) still(t target) error {
	now, err := f.resolve(t.can, false)
	if err != nil {
		return err
	}
	if now.info == nil || now.can != t.can || !os.SameFile(now.info, t.info) {
		return ErrChanged
	}
	return nil
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

func (f *FS) copyFile(ctx context.Context, c target, out string) error {
	in, fi, err := f.openTarget(c)
	if err != nil {
		return err
	}
	defer in.Close()
	w, err := f.root.OpenFile(rel(out), os.O_WRONLY|os.O_CREATE|os.O_EXCL, fi.Mode().Perm()|0o200)
	if err != nil {
		return err
	}
	_, err = io.Copy(w, ctxReader{ctx, in})
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		f.root.Chmod(rel(out), fi.Mode().Perm())
		f.root.Chtimes(rel(out), fi.ModTime(), fi.ModTime())
	}
	return err
}

// --- text ---

// MaxText is the largest file the text viewer and editor accept.
const MaxText = 1 << 20

// Tag identifies a version of a file, to notice a change by someone else.
func Tag(fi fs.FileInfo) string {
	return fmt.Sprintf("%x-%x", fi.ModTime().UnixNano(), fi.Size())
}

// ReadText returns the content of a text file.
func (f *FS) ReadText(p string) (text, tag string, err error) {
	h, fi, err := f.OpenFile(p)
	if err != nil {
		return "", "", err
	}
	defer h.Close()
	if fi.Size() > MaxText {
		return "", "", ErrTooLong
	}
	b, err := io.ReadAll(io.LimitReader(h, MaxText+1))
	if err != nil {
		return "", "", err
	}
	if len(b) > MaxText {
		return "", "", ErrTooLong
	}
	if !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 {
		return "", "", ErrBinary
	}
	return string(b), Tag(fi), nil
}

// WriteText replaces the content of an existing file. If tag is not empty the
// file must still be that version.
func (f *FS) WriteText(p, text, tag string) (string, error) {
	mu.RLock()
	t, err := f.find(access.Modify, p, true)
	mu.RUnlock()
	if err != nil {
		return "", err
	}
	if t.info.IsDir() {
		return "", ErrIsDir
	}
	if !t.info.Mode().IsRegular() {
		return "", ErrSpecial
	}
	stage := path.Join(path.Dir(t.can), tempName("save"))
	w, err := f.root.OpenFile(rel(stage), os.O_WRONLY|os.O_CREATE|os.O_EXCL, t.info.Mode().Perm()|0o200)
	if err != nil {
		return "", err
	}
	_, err = io.WriteString(w, text)
	if err == nil {
		err = w.Sync()
	}
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = f.root.Chmod(rel(stage), t.info.Mode().Perm())
	}
	if err == nil {
		err = func() error {
			mu.Lock()
			defer mu.Unlock()
			now, err := f.find(access.Modify, p, true)
			if err != nil {
				return err
			}
			if now.can != t.can || (tag != "" && Tag(now.info) != tag) {
				return ErrChanged
			}
			return f.root.Rename(rel(stage), rel(t.can))
		}()
	}
	if err != nil {
		f.root.Remove(rel(stage))
		return "", err
	}
	fi, err := f.root.Lstat(rel(t.can))
	if err != nil {
		return "", err
	}
	return Tag(fi), nil
}

// --- uploads ---

// StartUpload checks that path may be written and creates the hidden part file
// beside it. Missing folders are created. The result names the part file.
func (f *FS) StartUpload(p string, overwrite bool) (part string, err error) {
	mu.Lock()
	defer mu.Unlock()
	req, err := Clean(p)
	if err != nil {
		return "", err
	}
	// Ask about the whole path before creating folders for it.
	if err := f.decide(access.Create, target{req: req, can: req}); err != nil {
		return "", err
	}
	if err := f.ensureDir(path.Dir(req)); err != nil {
		return "", err
	}
	t, err := f.uploadTarget(req, overwrite)
	if err != nil {
		return "", err
	}
	part = path.Join(path.Dir(t.can), tempName("upload"))
	w, err := f.root.OpenFile(rel(part), os.O_WRONLY|os.O_CREATE|os.O_EXCL, f.opt.FileMode|0o200)
	if err != nil {
		return "", err
	}
	return part, w.Close()
}

func (f *FS) uploadTarget(p string, overwrite bool) (target, error) {
	if _, err := f.place(access.Create, p); err != nil {
		return target{}, err
	}
	t, err := f.resolve(p, true)
	if err != nil {
		return t, err
	}
	if t.dangling {
		return t, ErrExists
	}
	if err := f.decide(access.Create, t); err != nil {
		return t, err
	}
	if t.info != nil {
		if !t.info.Mode().IsRegular() || !overwrite {
			return t, ErrExists
		}
		if err := f.decide(access.Modify, t); err != nil {
			return t, err
		}
	}
	return t, nil
}

func validPart(part string) error {
	if part == "" || part[0] != '/' || path.Clean(part) != part || !strings.HasPrefix(path.Base(part), access.Reserved+"upload-") {
		return ErrInvalid
	}
	return nil
}

// UploadOffset says how much of an upload has arrived.
func (f *FS) UploadOffset(part string) (int64, error) {
	if err := validPart(part); err != nil {
		return 0, err
	}
	fi, err := f.root.Lstat(rel(part))
	if err != nil {
		return 0, err
	}
	if !fi.Mode().IsRegular() {
		return 0, ErrSpecial
	}
	return fi.Size(), nil
}

// Append adds data at offset, never letting the file grow past size. It
// returns the new offset; what arrived before an error is kept.
func (f *FS) Append(part string, offset, size int64, r io.Reader) (int64, error) {
	cur, err := f.UploadOffset(part)
	if err != nil {
		return 0, err
	}
	if cur != offset {
		return cur, ErrOffset
	}
	w, err := f.root.OpenFile(rel(part), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return cur, err
	}
	n, err := io.Copy(w, io.LimitReader(r, size-offset+1))
	if offset+n > size {
		err = errors.Join(ErrTooBig, w.Truncate(offset))
		n = 0
	}
	if err == nil && offset+n == size {
		err = w.Sync()
	}
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	return offset + n, err
}

// FinishUpload puts a complete part file in place. The user's rights are
// checked again, because they may have changed since the upload began.
func (f *FS) FinishUpload(part, p string, overwrite bool) error {
	if err := validPart(part); err != nil {
		return err
	}
	mu.Lock()
	defer mu.Unlock()
	t, err := f.uploadTarget(p, overwrite)
	if err != nil {
		return err
	}
	if t.info != nil {
		f.root.Chmod(rel(part), t.info.Mode().Perm())
	}
	return f.root.Rename(rel(part), rel(t.can))
}

// DropUpload deletes a part file and nothing else.
func (f *FS) DropUpload(part string) error {
	if err := validPart(part); err != nil {
		return err
	}
	return f.root.Remove(rel(part))
}

// --- zip ---

// CheckZip reports an early error for Zip, before any output is written.
func (f *FS) CheckZip(ps []string) error {
	mu.RLock()
	defer mu.RUnlock()
	for _, p := range ps {
		if _, err := f.find(access.Read, p, true); err != nil {
			return err
		}
	}
	return nil
}

// Zip writes the given items. Items the user may not read are left out. Items
// that could not be read are named in a note inside the archive.
func (f *FS) Zip(ctx context.Context, w io.Writer, ps []string) error {
	z := zip.NewWriter(w)
	var failed []string
	for _, p := range ps {
		mu.RLock()
		t, err := f.find(access.Read, p, true)
		mu.RUnlock()
		if err != nil {
			continue
		}
		name := path.Base(t.req)
		if t.req == "/" {
			name = ""
		}
		if err := f.zipItem(ctx, z, t, name, nil, &failed); err != nil {
			return err
		}
	}
	if len(failed) > 0 {
		h, err := z.Create("_not-included.txt")
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "These items could not be read and are missing from this archive:\n\n%s\n", strings.Join(failed, "\n"))
	}
	return z.Close()
}

func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if r < ' ' {
			return '_'
		}
		return r
	}, s)
}

func (f *FS) zipItem(ctx context.Context, z *zip.Writer, t target, name string, above []fs.FileInfo, failed *[]string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// A backslash is a separator to some unpackers.
	name = strings.ReplaceAll(name, `\`, "_")
	fail := func() error {
		*failed = append(*failed, printable(name))
		return nil
	}
	hdr := &zip.FileHeader{Name: name, Modified: t.info.ModTime(), Method: zip.Store}
	hdr.SetMode(t.info.Mode().Perm())
	if !t.info.IsDir() {
		if !t.info.Mode().IsRegular() {
			return nil
		}
		mu.RLock()
		h, _, err := f.openTarget(t)
		mu.RUnlock()
		if err != nil {
			return fail()
		}
		defer h.Close()
		out, err := z.CreateHeader(hdr)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, ctxReader{ctx, h})
		return err
	}
	for _, a := range above {
		if os.SameFile(a, t.info) {
			return nil // a link back up the tree
		}
	}
	above = append(above[:len(above):len(above)], t.info)
	if name != "" {
		hdr.Name += "/"
		hdr.SetMode(t.info.Mode().Perm() | fs.ModeDir)
		if _, err := z.CreateHeader(hdr); err != nil {
			return err
		}
	}
	mu.RLock()
	var names []string
	err := f.still(t)
	if err == nil {
		names, err = f.names(t)
	}
	mu.RUnlock()
	if err != nil {
		return fail()
	}
	for _, n := range names {
		mu.RLock()
		if err := f.still(t); err != nil {
			mu.RUnlock()
			return fail() // what is there now was never approved
		}
		// The name comes from the folder itself, so only links need resolving.
		c, err := f.child(t, n)
		if err == nil && c.info.Mode()&fs.ModeSymlink != 0 {
			c, err = f.find(access.Read, path.Join(t.req, n), true)
		} else if err == nil {
			err = f.decide(access.Read, c)
		}
		mu.RUnlock()
		if err != nil {
			if !errors.Is(err, access.ErrDenied) && !errors.Is(err, ErrOutside) && !strings.HasPrefix(n, access.Reserved) {
				*failed = append(*failed, printable(path.Join(name, n)))
			}
			continue
		}
		if err := f.zipItem(ctx, z, c, path.Join(name, n), above, failed); err != nil {
			return err
		}
	}
	return nil
}
