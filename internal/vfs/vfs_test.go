package vfs

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/tfb414/shelflatch/internal/access"
)

var full = access.Perm{Admin: true, Create: true, Rename: true, Modify: true, Delete: true, Share: true, Download: true}

// tree builds files from "path=content", "dir/" and "link -> target".
func tree(t *testing.T, items ...string) string {
	t.Helper()
	base := t.TempDir()
	add(t, base, items...)
	return base
}

func add(t *testing.T, base string, items ...string) {
	t.Helper()
	for _, it := range items {
		var err error
		if l, to, ok := strings.Cut(it, " -> "); ok {
			err = os.Symlink(to, filepath.Join(base, l))
		} else if strings.HasSuffix(it, "/") {
			err = os.MkdirAll(filepath.Join(base, it), 0o755)
		} else {
			n, c, _ := strings.Cut(it, "=")
			os.MkdirAll(filepath.Dir(filepath.Join(base, n)), 0o755)
			err = os.WriteFile(filepath.Join(base, n), []byte(c), 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

func open(t *testing.T, root, scope string, perm access.Perm, rules ...access.Rule) *FS {
	t.Helper()
	s, err := access.New(perm, false, rules)
	if err != nil {
		t.Fatal(err)
	}
	f, err := Open(Options{Root: root, Scope: scope, Subject: s})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

func read(f *FS, p string) (string, error) {
	h, _, err := f.OpenFile(p)
	if err != nil {
		return "", err
	}
	defer h.Close()
	b, err := io.ReadAll(h)
	return string(b), err
}

func names(t *testing.T, f *FS, p string) []string {
	t.Helper()
	es, err := f.List(p)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		out = append(out, e.Name)
	}
	slices.Sort(out)
	return out
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

func deny(p string) access.Rule { return access.Rule{Path: p} }

func TestConfine(t *testing.T) {
	root := tree(t, "outside.txt=secret", "bob/in.txt=ok", "bobby/x.txt=other")
	add(t, root, "bob/abs -> "+filepath.Join(root, "outside.txt"), "bob/up -> ../outside.txt", "bob/updir -> ..", "bob/etc -> /etc",
		"bob/chain -> up", "bob/loop -> loop", "bob/sneaky -> in.txt/../../outside.txt", "bob/sibling -> "+filepath.Join(root, "bobby"))
	f := open(t, root, "/bob", full)
	if got, err := read(f, "/in.txt"); err != nil || got != "ok" {
		t.Fatalf("normal read: %q %v", got, err)
	}
	for _, p := range []string{"../outside.txt", "/../outside.txt", "/a/../../outside.txt", "..", "/abs", "/up", "/updir/outside.txt", "/etc/hosts",
		"/chain", "/loop", "/sneaky", "/sibling/x.txt", filepath.Join(root, "outside.txt"), "/in.txt\x00", "/up/", "//up"} {
		if got, err := read(f, p); err == nil {
			t.Errorf("read %q gave %q", p, got)
		}
	}
	// Writing through the same links must not reach the outside either.
	for _, p := range []string{"/updir/new", "/abs", "/up", "/chain", "/sibling/new", "../new", "/etc/new"} {
		if part, err := f.StartUpload(p, true); err == nil {
			t.Errorf("upload to %q accepted: %s", p, part)
		}
		if err := f.Mkdir(p); err == nil {
			t.Errorf("mkdir %q accepted", p)
		}
		if _, err := f.WriteText(p, "x", ""); err == nil {
			t.Errorf("write %q accepted", p)
		}
		if err := f.Move("/in.txt", p+"/in.txt", true); err == nil {
			t.Errorf("move into %q accepted", p)
		}
		if _, err := f.Copy(context.Background(), "/in.txt", p+"/in.txt", true); err == nil {
			t.Errorf("copy into %q accepted", p)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(root, "outside.txt")); string(b) != "secret" {
		t.Fatal("outside file changed")
	}
	if exists(filepath.Join(root, "new")) || exists(filepath.Join(root, "bobby/new")) || exists(filepath.Join(root, "in.txt")) {
		t.Fatal("something was created outside")
	}
	// A link that leads out cannot be moved or deleted; one that stays inside can.
	if f.Remove("/updir") == nil || f.Move("/updir", "/x", false) == nil || !exists(filepath.Join(root, "bob/updir")) {
		t.Error("changed a link that leads out")
	}
	add(t, root, "bob/fine -> in.txt")
	if err := f.Remove("/fine"); err != nil || exists(filepath.Join(root, "bob/fine")) || !exists(filepath.Join(root, "bob/in.txt")) {
		t.Fatalf("deleting a link: %v", err)
	}
	for _, p := range []string{"/", ""} {
		if f.Remove(p) == nil {
			t.Fatal("deleted the top folder")
		}
	}
}

func TestSymlinkInScope(t *testing.T) {
	root := tree(t, "u/pub/a.txt=a", "u/private/key=k")
	add(t, root, "u/pub/abs -> "+filepath.Join(root, "u/pub/a.txt"), "u/pub/rel -> a.txt", "u/pub/leak -> ../private/key", "u/pub/leakdir -> ../private", "u/gone -> pub/nothing")
	f := open(t, root, "/u", full, deny("/private"))
	for _, p := range []string{"/pub/abs", "/pub/rel"} {
		if got, err := read(f, p); err != nil || got != "a" {
			t.Errorf("%s: %q %v", p, got, err)
		}
	}
	for _, p := range []string{"/pub/leak", "/pub/leakdir/key", "/private/key"} {
		if _, err := read(f, p); !errors.Is(err, access.ErrDenied) {
			t.Errorf("%s: %v, want denied", p, err)
		}
	}
	if _, err := f.List("/pub/leakdir"); !errors.Is(err, access.ErrDenied) {
		t.Errorf("listed a denied folder through a link: %v", err)
	}
	if got := names(t, f, "/pub"); !slices.Equal(got, []string{"a.txt", "abs", "rel"}) {
		t.Errorf("listing shows %v", got)
	}
	if err := f.Mkdir("/pub/leakdir/new"); err == nil {
		t.Error("created inside a denied folder through a link")
	}
	if _, err := f.StartUpload("/gone", true); err == nil {
		t.Error("uploaded through a dangling link")
	}
	var buf bytes.Buffer
	if err := f.Zip(context.Background(), &buf, []string{"/pub"}); err != nil {
		t.Fatal(err)
	}
	if got := zipNames(t, buf.Bytes()); !slices.Equal(got, []string{"pub/", "pub/a.txt", "pub/abs", "pub/rel"}) {
		t.Errorf("zip holds %v", got)
	}
}

func zipNames(t *testing.T, b []byte) []string {
	t.Helper()
	z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, h := range z.File {
		out = append(out, h.Name)
	}
	slices.Sort(out)
	return out
}

// A path spelled differently must not slip past a rule on a disk that ignores
// case.
func TestAlias(t *testing.T) {
	root := tree(t, "u/Secret/key.txt=k", "u/Cafe\u0301/x=1", "u/Plain/y=2")
	if exists(filepath.Join(root, "u/sECRET")) == false {
		t.Skip("this disk distinguishes case")
	}
	f := open(t, root, "/u", full, deny("/secret"), deny("/caf\u00e9"), access.Rule{Regex: true, Path: `^/Plain/y$`})
	for _, p := range []string{"/Secret/key.txt", "/SECRET/key.txt", "/secret/KEY.TXT", "/Caf\u00e9/x", "/cafe\u0301/x", "/CAF\u00c9/x", "/plain/Y", "/PLAIN/y"} {
		if got, err := read(f, p); err == nil {
			t.Errorf("%q gave %q", p, got)
		}
	}
	if got := names(t, f, "/"); !slices.Equal(got, []string{"Plain"}) {
		t.Errorf("listing shows %v", got)
	}
	if err := f.Move("/plain", "/SECRET/z", false); err == nil {
		t.Error("moved into a denied folder")
	}
	// Renaming only the case still works.
	add(t, root, "u/note.txt=n")
	if err := f.Move("/note.txt", "/Note.txt", false); err != nil {
		t.Errorf("case rename: %v", err)
	}
	if !slices.Contains(names(t, f, "/"), "Note.txt") {
		t.Error("case rename had no effect")
	}
}

func TestSpecialFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip()
	}
	root := tree(t, "a.txt=a")
	if err := mkfifo(filepath.Join(root, "pipe")); err != nil {
		t.Skip(err)
	}
	f := open(t, root, "/", full)
	if _, err := read(f, "/pipe"); !errors.Is(err, ErrSpecial) {
		t.Errorf("pipe: %v", err)
	}
	if _, err := f.WriteText("/pipe", "x", ""); !errors.Is(err, ErrSpecial) {
		t.Errorf("write to pipe: %v", err)
	}
	es, _ := f.List("/")
	if len(es) != 2 {
		t.Errorf("pipe is not listed: %v", es)
	}
	if n, err := f.Copy(context.Background(), "/", "/x", false); err == nil {
		t.Errorf("copied the top folder into itself (%d)", n)
	}
	add(t, root, "d/f=1")
	mkfifo(filepath.Join(root, "d/p"))
	if n, err := f.Copy(context.Background(), "/d", "/e", false); err != nil || n != 1 {
		t.Errorf("copy with a pipe inside: %d %v", n, err)
	}
	var buf bytes.Buffer
	if err := f.Zip(context.Background(), &buf, []string{"/d"}); err != nil {
		t.Errorf("zip with a pipe inside: %v", err)
	}
}

func snapshot(t *testing.T, root string) string {
	t.Helper()
	var b strings.Builder
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			t.Fatal(err)
		}
		r, _ := filepath.Rel(root, p)
		b.WriteString(r + ":" + d.Type().String())
		if d.Type().IsRegular() {
			c, _ := os.ReadFile(p)
			b.Write(c)
		}
		b.WriteByte('\n')
		return nil
	})
	return b.String()
}

func TestTree(t *testing.T) {
	root := tree(t, "docs/a.txt=a", "docs/deep/secret/k=k", "docs/deep/b=b", "free/x=x", "target/")
	f := open(t, root, "/", full, deny("/docs/deep/secret"), access.Rule{Regex: true, Path: `/target/.*x$`})
	before := snapshot(t, root)
	ctx := context.Background()
	for name, err := range map[string]error{
		"delete parent":           f.Remove("/docs"),
		"delete inner parent":     f.Remove("/docs/deep"),
		"move parent":             f.Move("/docs", "/docs2", false),
		"move to denied child":    f.Move("/free", "/target/free", false),
		"move inside itself":      f.Move("/free", "/free/y", false),
		"copy parent":             second(f.Copy(ctx, "/docs", "/docs2", false)),
		"copy to denied child":    second(f.Copy(ctx, "/free", "/target/free", false)),
		"copy inside itself":      second(f.Copy(ctx, "/free", "/free/sub", false)),
		"copy onto itself":        second(f.Copy(ctx, "/free/x", "/free/x", true)),
		"replace a folder":        f.Move("/docs/a.txt", "/free", true),
		"replace without consent": f.Move("/docs/a.txt", "/free/x", false),
		"copy a missing file":     second(f.Copy(ctx, "/nope", "/free/z", false)),
		"into a missing folder":   f.Move("/free/x", "/no/x", false),
	} {
		if err == nil {
			t.Errorf("%s was allowed", name)
		}
	}
	if after := snapshot(t, root); after != before {
		t.Fatalf("a refused operation changed the disk:\n%s\n---\n%s", before, after)
	}
	var buf bytes.Buffer
	if err := f.Zip(ctx, &buf, []string{"/docs", "/free/x"}); err != nil {
		t.Fatal(err)
	}
	if got := zipNames(t, buf.Bytes()); !slices.Equal(got, []string{"docs/", "docs/a.txt", "docs/deep/", "docs/deep/b", "x"}) {
		t.Errorf("zip holds %v", got)
	}
	// And what is allowed works.
	if n, err := f.Copy(ctx, "/free", "/copy", false); err != nil || n != 0 {
		t.Fatal(err)
	}
	if got, _ := read(f, "/copy/x"); got != "x" {
		t.Error("copy is incomplete")
	}
	if err := f.Move("/copy", "/moved", false); err != nil {
		t.Fatal(err)
	}
	if err := f.Remove("/moved"); err != nil || exists(filepath.Join(root, "moved")) {
		t.Fatalf("delete: %v", err)
	}
	ents, _ := os.ReadDir(root)
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), access.Reserved) {
			t.Errorf("left behind: %s", e.Name())
		}
	}
}

func second(_ int, err error) error { return err }

func TestPermissionsPerOperation(t *testing.T) {
	ctx := context.Background()
	ops := map[string]struct {
		perm access.Perm
		do   func(*FS) error
	}{
		"read":   {access.Perm{Download: true}, func(f *FS) error { _, err := read(f, "/a"); return err }},
		"mkdir":  {access.Perm{Create: true}, func(f *FS) error { return f.Mkdir("/d") }},
		"upload": {access.Perm{Create: true}, func(f *FS) error { _, err := f.StartUpload("/n", false); return err }},
		"replace": {access.Perm{Create: true, Modify: true}, func(f *FS) error {
			_, err := f.StartUpload("/a", true)
			return err
		}},
		"edit":   {access.Perm{Modify: true}, func(f *FS) error { _, err := f.WriteText("/a", "n", ""); return err }},
		"rename": {access.Perm{Rename: true}, func(f *FS) error { return f.Move("/a", "/z", false) }},
		"move over": {access.Perm{Rename: true, Modify: true}, func(f *FS) error {
			return f.Move("/a", "/b", true)
		}},
		"copy":   {access.Perm{Create: true}, func(f *FS) error { return second(f.Copy(ctx, "/a", "/z", false)) }},
		"delete": {access.Perm{Delete: true}, func(f *FS) error { return f.Remove("/a") }},
		"zip":    {access.Perm{Download: true}, func(f *FS) error { return f.CheckZip([]string{"/"}) }},
		"share":  {access.Perm{Share: true, Download: true}, func(f *FS) error { _, err := f.Stat(access.Share, "/a"); return err }},
	}
	for name, op := range ops {
		if err := op.do(open(t, tree(t, "a=1", "b=2"), "/", op.perm)); err != nil {
			t.Errorf("%s refused with the right permission: %v", name, err)
		}
		// Take away each needed permission in turn, granting everything else.
		for i := range 6 {
			all := full
			need := op.perm
			pa := []*bool{&all.Create, &all.Rename, &all.Modify, &all.Delete, &all.Share, &all.Download}
			pn := []*bool{&need.Create, &need.Rename, &need.Modify, &need.Delete, &need.Share, &need.Download}
			if !*pn[i] {
				continue
			}
			*pa[i] = false
			root := tree(t, "a=1", "b=2")
			before := snapshot(t, root)
			if err := op.do(open(t, root, "/", all)); err == nil {
				t.Errorf("%s allowed without permission %d", name, i)
			}
			if snapshot(t, root) != before {
				t.Errorf("%s changed the disk although refused", name)
			}
		}
	}
}

func TestShareView(t *testing.T) {
	root := tree(t, "u/shared/a=a", "u/shared/hide/x=x", "u/other/o=o", "u/shared/deep/d=d")
	add(t, root, "u/shared/out -> ../other/o", "u/shared/in -> a", "u/alias -> shared")
	f := open(t, root, "/u", full, deny("/shared/hide"))
	for _, p := range []string{"/shared", "/alias"} {
		s, err := f.Sub(p)
		if err != nil {
			t.Fatal(err)
		}
		for q, ok := range map[string]bool{"/a": true, "/in": true, "/deep/d": true, "/out": false, "/hide/x": false, "/../other/o": false} {
			if _, err := read(s, q); (err == nil) != ok {
				t.Errorf("share %s, %s: %v", p, q, err)
			}
		}
		s.Close()
	}
	if _, err := f.Sub("/shared/hide"); !errors.Is(err, access.ErrDenied) {
		t.Errorf("shared a denied folder: %v", err)
	}
}

func TestGuardedFiles(t *testing.T) {
	root := tree(t, "u/shelflatch.db=state", "u/a=a")
	s, _ := access.New(full, false)
	f, err := Open(Options{Root: root, Scope: "/", Subject: s, Protect: []string{filepath.Join(root, "u/shelflatch.db")}})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	os.Link(filepath.Join(root, "u/shelflatch.db"), filepath.Join(root, "u/hard"))
	if got := names(t, f, "/u"); !slices.Equal(got, []string{"a"}) {
		t.Errorf("listing shows %v", got)
	}
	if _, err := read(f, "/u/shelflatch.db"); err == nil {
		t.Error("read our own database")
	}
	if f.Remove("/u") == nil || f.Move("/u", "/v", false) == nil {
		t.Error("removed the folder holding our own database")
	}
	if err := f.Remove("/u/a"); err != nil {
		t.Error(err)
	}
}

func TestUpload(t *testing.T) {
	root := tree(t, "have=old", "d/")
	f := open(t, root, "/", full)
	if _, err := f.StartUpload("/have", false); !errors.Is(err, ErrExists) {
		t.Errorf("silently replacing: %v", err)
	}
	if _, err := f.StartUpload("/d", true); !errors.Is(err, ErrExists) {
		t.Errorf("replacing a folder: %v", err)
	}
	part, err := f.StartUpload("/new/sub/file", false)
	if err != nil {
		t.Fatal(err)
	}
	if got := names(t, f, "/new/sub"); len(got) != 0 {
		t.Errorf("part file is visible: %v", got)
	}
	if _, err := read(f, part); err == nil {
		t.Error("part file can be read")
	}
	if f.Remove(part) == nil || f.Move(part, "/x", false) == nil {
		t.Error("part file can be changed")
	}
	if off, err := f.Append(part, 0, 6, strings.NewReader("abc")); off != 3 || err != nil {
		t.Fatal(off, err)
	}
	if off, err := f.Append(part, 0, 6, strings.NewReader("abc")); off != 3 || !errors.Is(err, ErrOffset) {
		t.Errorf("wrong offset: %d %v", off, err)
	}
	if off, err := f.Append(part, 3, 6, strings.NewReader("defg")); off != 3 || !errors.Is(err, ErrTooBig) {
		t.Errorf("too much data: %d %v", off, err)
	}
	if n, _ := f.UploadOffset(part); n != 3 {
		t.Errorf("rejected data was kept: %d", n)
	}
	if off, err := f.Append(part, 3, 6, io.MultiReader(strings.NewReader("d"), broken{})); off != 4 || err == nil {
		t.Errorf("interrupted: %d %v", off, err)
	}
	if off, err := f.Append(part, 4, 6, strings.NewReader("ef")); off != 6 || err != nil {
		t.Fatal(off, err)
	}
	add(t, root, "new/sub/file=quick")
	if err := f.FinishUpload(part, "/new/sub/file", false); !errors.Is(err, ErrExists) {
		t.Errorf("replaced a file that appeared meanwhile: %v", err)
	}
	if err := f.FinishUpload(part, "/new/sub/file", true); err != nil {
		t.Fatal(err)
	}
	if got, _ := read(f, "/new/sub/file"); got != "abcdef" {
		t.Errorf("content %q", got)
	}
	for _, p := range []string{"/have", "have", "/../x", "/d/" + access.Reserved + "copy-1", ""} {
		if f.DropUpload(p) == nil {
			t.Errorf("DropUpload removed %q", p)
		}
		if _, err := f.Append(p, 3, 9, strings.NewReader("x")); err == nil {
			t.Errorf("Append wrote to %q", p)
		}
	}
	// Rights lost during the upload count.
	part, _ = f.StartUpload("/late", false)
	ro := open(t, root, "/", access.Perm{Download: true})
	if err := ro.FinishUpload(part, "/late", false); !errors.Is(err, access.ErrDenied) {
		t.Errorf("finish without rights: %v", err)
	}
	// Folders are not created for a refused path.
	ru := open(t, root, "/", full, deny("/no/way"))
	if _, err := ru.StartUpload("/no/way/x", false); err == nil || exists(filepath.Join(root, "no")) {
		t.Errorf("refused upload created folders: %v", err)
	}
}

type broken struct{}

func (broken) Read([]byte) (int, error) { return 0, syscall.ECONNRESET }

func TestText(t *testing.T) {
	root := tree(t, "a=one", "bin=a\x00b", "big="+strings.Repeat("x", MaxText+1))
	os.Chmod(filepath.Join(root, "a"), 0o604)
	add(t, root, "l -> a")
	f := open(t, root, "/", full)
	if _, _, err := f.ReadText("/bin"); !errors.Is(err, ErrBinary) {
		t.Error(err)
	}
	if _, _, err := f.ReadText("/big"); !errors.Is(err, ErrTooLong) {
		t.Error(err)
	}
	text, tag, err := f.ReadText("/l")
	if text != "one" || err != nil {
		t.Fatal(text, err)
	}
	tag2, err := f.WriteText("/l", "two!", tag)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteText("/a", "three", tag); !errors.Is(err, ErrChanged) {
		t.Errorf("overwrote a newer version: %v", err)
	}
	if _, err := f.WriteText("/a", "three", tag2); err != nil {
		t.Error(err)
	}
	if _, err := f.WriteText("/new", "x", ""); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("saving created a file: %v", err)
	}
	fi, _ := os.Lstat(filepath.Join(root, "l"))
	if fi.Mode()&fs.ModeSymlink == 0 {
		t.Error("saving through a link replaced the link")
	}
	fi, _ = os.Stat(filepath.Join(root, "a"))
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o604 {
		t.Errorf("mode changed to %v", fi.Mode())
	}
}

// One user swaps a folder for a link to a denied folder, over and over, while
// reading, zipping, copying and deleting through it.
func TestSymlinkSwapRace(t *testing.T) {
	root := tree(t, "u/real/f=ok", "u/denied/f=SECRET")
	add(t, root, "u/link -> denied")
	f := open(t, root, "/u", full, deny("/denied"))
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			f.Move("/real", "/x", false)
			f.Move("/link", "/real", false)
			f.Move("/real", "/link", false)
			f.Move("/x", "/real", false)
		}
	}()
	ctx := context.Background()
	for i := range 1500 {
		if got, _ := read(f, "/real/f"); strings.Contains(got, "SECRET") {
			t.Fatal("read the secret")
		}
		var buf bytes.Buffer
		f.Zip(ctx, &buf, []string{"/real"})
		if bytes.Contains(buf.Bytes(), []byte("SECRET")) {
			t.Fatal("zipped the secret")
		}
		if i%3 == 0 {
			f.Copy(ctx, "/real", "/copy", false)
			if b, _ := os.ReadFile(filepath.Join(root, "u/copy/f")); bytes.Contains(b, []byte("SECRET")) {
				if fi, _ := os.Lstat(filepath.Join(root, "u/copy")); fi.Mode()&fs.ModeSymlink == 0 {
					t.Fatal("copied the secret")
				}
			}
			f.Remove("/copy")
		}
		f.WriteText("/real/f", "ok", "")
	}
	close(stop)
	<-done
	if b, _ := os.ReadFile(filepath.Join(root, "u/denied/f")); string(b) != "SECRET" {
		t.Fatalf("denied file was changed to %q", b)
	}
}

// A config file that does not exist yet must not be created by a user: the
// server would obey it at the next start.
func TestProtectedPlaces(t *testing.T) {
	root := tree(t, "home/x=x", "evil/.filebrowser.json={}", "a.json={}", "other/")
	add(t, root, "way -> home")
	s, _ := access.New(full, false)
	f, err := Open(Options{Root: root, Scope: "/", Subject: s, Protect: []string{filepath.Join(root, "home/.filebrowser.json"), filepath.Join(root, "later/.filebrowser.json")}})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	ctx := context.Background()
	before := snapshot(t, root)
	for name, err := range map[string]error{
		"upload":              second2(f.StartUpload("/home/.filebrowser.json", false)),
		"upload, other case":  second2(f.StartUpload("/home/.FileBrowser.json", false)),
		"upload through link": second2(f.StartUpload("/way/.filebrowser.json", false)),
		"folder":              f.Mkdir("/home/.filebrowser.json"),
		"rename":              f.Move("/a.json", "/home/.filebrowser.json", false),
		"copy":                second(f.Copy(ctx, "/a.json", "/home/.filebrowser.json", false)),
		"move the folder":     f.Move("/home", "/gone", false),
		"delete the folder":   f.Remove("/home"),
		"bring it in a tree":  f.Move("/evil", "/later", false),
		"copy it in a tree":   second(f.Copy(ctx, "/evil", "/later", false)),
	} {
		if err == nil {
			t.Errorf("%s was allowed", name)
		}
	}
	if snapshot(t, root) != before {
		t.Error("a refused operation changed the disk")
	}
	// The same name elsewhere is an ordinary file, and so is the rest.
	if err := f.Move("/a.json", "/other/.filebrowser.json", false); err != nil {
		t.Error(err)
	}
	if err := f.Move("/home/x", "/home/y", false); err != nil {
		t.Error(err)
	}
}

func second2(_ string, err error) error { return err }

// Moving between two disks, or two volumes mounted into the folder.
func TestMoveAcrossDisks(t *testing.T) {
	defer func(old func(*os.Root, string, string) error) { rename = old }(rename)
	rename = func(*os.Root, string, string) error {
		return &os.LinkError{Op: "renameat", Err: syscall.EXDEV}
	}
	root := tree(t, "a=1", "d/x=x", "d/in/y=y", "old=old", "disk/", "no/deny/z=z", "no/w=w")
	add(t, root, "d/link -> x")
	f := open(t, root, "/", full, deny("/no/deny"))
	if err := f.Move("/a", "/disk/a", false); err != nil || exists(filepath.Join(root, "a")) {
		t.Fatalf("file: %v", err)
	}
	if err := f.Move("/disk/a", "/old", false); !errors.Is(err, ErrExists) {
		t.Errorf("replaced without consent: %v", err)
	}
	if err := f.Move("/disk/a", "/old", true); err != nil {
		t.Error(err)
	}
	if got, _ := read(f, "/old"); got != "1" {
		t.Errorf("content is %q", got)
	}
	if err := f.Move("/d", "/disk/d", false); err != nil || exists(filepath.Join(root, "d")) {
		t.Fatalf("folder: %v", err)
	}
	if to, _ := os.Readlink(filepath.Join(root, "disk/d/link")); to != "x" {
		t.Errorf("the link became %q", to)
	}
	if got, _ := read(f, "/disk/d/in/y"); got != "y" {
		t.Error("the folder is incomplete")
	}
	before := snapshot(t, root)
	if f.Move("/no", "/disk/no", false) == nil || snapshot(t, root) != before {
		t.Error("moved a folder that holds a denied one")
	}
	if ents, _ := os.ReadDir(root); slices.ContainsFunc(ents, func(e os.DirEntry) bool { return strings.HasPrefix(e.Name(), access.Reserved) }) {
		t.Error("temporary files were left behind")
	}

	// If the original changes while it is copied, nothing is removed.
	seen := map[string]string{"": "stale"}
	src, err := f.find(access.Rename, "/old", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.unchanged("/old", src, seen); !errors.Is(err, ErrChanged) {
		t.Errorf("a changed file: %v", err)
	}
}

// Zipping must not read the whole folder again for every file in it.
func TestZipManyFilesWithRules(t *testing.T) {
	root := t.TempDir()
	for i := range 1000 {
		os.WriteFile(filepath.Join(root, fmt.Sprintf("file-%d", i)), nil, 0o644)
	}
	f := open(t, root, "/", full, deny("/file-7"))
	var buf bytes.Buffer
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if err := f.Zip(context.Background(), &buf, []string{"/"}); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	if n := len(zipNames(t, buf.Bytes())); n != 999 {
		t.Errorf("%d items", n)
	}
	// Counted, not timed: reading the folder again takes 1000 each time.
	if n := (after.Mallocs - before.Mallocs) / 1000; n > 300 {
		t.Errorf("%d allocations for each file", n)
	}
}

// swapAt replaces a folder on disk when it is asked for the nth time.
type swapAt struct {
	context.Context
	n    int
	swap func()
}

func (c *swapAt) Err() error {
	if c.n--; c.n == 0 {
		c.swap()
	}
	return nil
}

// The folder being zipped becomes a link to a denied one, at every step.
func TestZipFolderSwapped(t *testing.T) {
	for _, via := range []string{"/real", "/up/real"} {
		for _, what := range []string{"the folder", "the folder above"} {
			for n := range 5 {
				t.Run(fmt.Sprintf("%s, %s, step %d", via, what, n), func(t *testing.T) {
					root := tree(t, "u/up/real/a=ok", "u/up/real/b=ok", "u/denied/a=SECRET", "u/denied/b=SECRET", "u/denied/hush=SECRET",
						"u/other/real/a=SECRET", "u/other/real/b=SECRET", "u/other/real/hush=SECRET")
					add(t, root, "u/real -> up/real")
					f := open(t, root, "/u", full, deny("/denied"), deny("/other"))
					u := filepath.Join(root, "u")
					swap := func() {
						at, to := "up/real", "../denied"
						if what == "the folder above" {
							at, to = "up", "other"
						}
						if err := os.Rename(filepath.Join(u, at), filepath.Join(u, "was")); err != nil {
							t.Fatal(err)
						}
						if err := os.Symlink(to, filepath.Join(u, at)); err != nil {
							t.Fatal(err)
						}
					}
					top, err := f.find(access.Read, via, true)
					if err != nil {
						t.Fatal(err)
					}
					if n == 0 {
						swap()
					}
					var buf bytes.Buffer
					var failed []string
					z := zip.NewWriter(&buf)
					f.zipItem(&swapAt{context.Background(), n, swap}, z, top, "real", nil, &failed)
					z.Close()
					if bytes.Contains(buf.Bytes(), []byte("SECRET")) {
						t.Error("zipped the secret")
					}
					if s := buf.String() + strings.Join(failed, " "); strings.Contains(s, "hush") {
						t.Error("gave away a name")
					}
				})
			}
		}
	}
}
