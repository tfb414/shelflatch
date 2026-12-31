// Command parity runs the original File Browser and Shelflatch side by side on
// copies of the same files and the same database, tries every operation as
// every user on every path, and compares who may do what.
//
// It fails if Shelflatch allows anything the original denies, or denies
// anything the original allows without a reason in testdata/stricter.txt.
package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// tree is what both servers serve. Content names the file, so that a wrong
// answer can be told from a right one.
var tree = []string{
	"readme.txt", "notes.md", ".dotfile", "secret.key",
	"docs/guide.txt", "docs/keys/server.key", "docs/keys/plain.txt", "docs/private/plan.txt", "docs/private/deep/more.txt",
	"private/diary.txt", "private/open/note.txt", "privateer/ship.txt",
	"team/hello.txt", "team/.hidden/inside.txt", "team/work/a.txt", "team/work/drafts/b.txt", "team/closed/c.txt",
	"locked/x.txt", "global-secret/g.txt", "Mixed/Case.txt", "sp ace/uni\u00e9 %41#?.txt", "empty/", "other/o.txt",
}

var links = map[string]string{
	"docs/to-readme": "../readme.txt", "docs/to-private": "../private", "docs/to-global": "../global-secret/g.txt",
	"team/up": "../readme.txt", "team/outside": "../other", "team/in": "work/a.txt", "dangling": "nowhere",
}

func build(root string) error {
	ents, _ := os.ReadDir(root)
	for _, e := range ents {
		if err := os.RemoveAll(filepath.Join(root, e.Name())); err != nil {
			return err
		}
	}
	for _, p := range tree {
		full := filepath.Join(root, p)
		if strings.HasSuffix(p, "/") {
			if err := os.MkdirAll(full, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(full, []byte("content of "+p), 0o644); err != nil {
			return err
		}
	}
	for l, to := range links {
		if err := os.Symlink(to, filepath.Join(root, l)); err != nil {
			return err
		}
	}
	return nil
}

func snapshot(root string) map[string]string {
	m := map[string]string{}
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == root {
			return nil
		}
		r, _ := filepath.Rel(root, p)
		switch {
		case d.IsDir():
			m[r] = "dir"
		case d.Type()&fs.ModeSymlink != 0:
			to, _ := os.Readlink(p)
			m[r] = "link " + to
		default:
			b, _ := os.ReadFile(p)
			m[r] = "file " + string(b)
		}
		return nil
	})
	return m
}

type server interface {
	login(user, pw string) error
	list(p string) (names []string, ok bool)
	read(p string) (string, bool)    // a file's content, or a zip's sorted names
	create(p string)                 // a new file
	mkdir(p string)                  //
	replace(p string)                // upload over an existing file
	modify(p string)                 // save an edited file
	move(from, to string, over bool) //
	copy(from, to string, over bool) //
	remove(p string)                 //
	share(p string) (string, bool)   // make a link and read it as a visitor
	public(id, sub, pw string) (string, bool)
}

var client = &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// plain is what the original's router redirects "//" and "/./" to.
func plain(p string) string {
	if strings.Contains(p, "..") {
		return p
	}
	return path.Clean(p)
}

func esc(p string) string {
	parts := strings.Split(p, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return strings.Join(parts, "/")
}

func result(r *http.Response, err error) (int, []byte) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "request failed:", err)
		os.Exit(1)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return r.StatusCode, b
}

// content turns a download into something comparable.
func content(code int, b []byte) (string, bool) {
	if code != 200 {
		return "", false
	}
	if z, err := zip.NewReader(bytes.NewReader(b), int64(len(b))); err == nil {
		var names []string
		for _, h := range z.File {
			// The archives differ in whether they name the top folder.
			// Shelflatch notes the names of links it could not follow.
			if n := path.Base(h.Name); !strings.HasSuffix(h.Name, "/") && n != "_not-included.txt" {
				names = append(names, n)
			}
		}
		slices.Sort(names)
		return "zip " + strings.Join(names, " | "), true
	}
	return string(b), true
}

// --- the original ---

type original struct{ base, token string }

func (o *original) do(method, p, body string, h ...string) (int, []byte) {
	r, err := http.NewRequest(method, o.base+p, strings.NewReader(body))
	if err != nil {
		return 0, nil
	}
	if o.token != "" {
		r.Header.Set("X-Auth", o.token)
	}
	for i := 0; i+1 < len(h); i += 2 {
		r.Header.Set(h[i], h[i+1])
	}
	return result(client.Do(r))
}

func (o *original) login(user, pw string) error {
	o.token = ""
	b, _ := json.Marshal(map[string]string{"username": user, "password": pw})
	code, t := o.do("POST", "/api/login", string(b))
	if code != 200 {
		return fmt.Errorf("original: login as %s: %d", user, code)
	}
	o.token = string(t)
	return nil
}

func (o *original) list(p string) ([]string, bool) {
	code, b := o.do("GET", "/api/resources"+esc(plain(p)), "")
	var v struct {
		IsDir bool
		Items []struct{ Name string }
	}
	if code != 200 || json.Unmarshal(b, &v) != nil || !v.IsDir {
		return nil, false
	}
	names := []string{}
	for _, i := range v.Items {
		names = append(names, i.Name)
	}
	return names, true
}
func (o *original) read(p string) (string, bool) {
	return content(o.do("GET", "/api/raw"+esc(plain(p)), ""))
}
func (o *original) create(p string) { o.do("POST", "/api/resources"+esc(plain(p)), "new") }
func (o *original) mkdir(p string)  { o.do("POST", "/api/resources"+esc(plain(p))+"/", "") }
func (o *original) replace(p string) {
	o.do("POST", "/api/resources"+esc(plain(p))+"?override=true", "replaced")
}
func (o *original) modify(p string) { o.do("PUT", "/api/resources"+esc(plain(p)), "edited") }
func (o *original) patch(action, from, to string, over bool) {
	o.do("PATCH", fmt.Sprintf("/api/resources%s?action=%s&destination=%s&override=%v&rename=false", esc(plain(from)), action, url.QueryEscape(esc(to)), over), "")
}
func (o *original) move(from, to string, over bool) { o.patch("rename", from, to, over) }
func (o *original) copy(from, to string, over bool) { o.patch("copy", from, to, over) }
func (o *original) remove(p string)                 { o.do("DELETE", "/api/resources"+esc(plain(p)), "") }
func (o *original) share(p string) (string, bool) {
	code, b := o.do("POST", "/api/share"+esc(plain(p)), "{}")
	var v struct{ Hash string }
	if code != 200 || json.Unmarshal(b, &v) != nil {
		return "", false
	}
	return o.public(v.Hash, "", "")
}
func (o *original) public(id, sub, pw string) (string, bool) {
	t := o.token
	o.token = ""
	defer func() { o.token = t }()
	return content(o.do("GET", "/api/public/dl/"+id+esc(sub), "", "X-SHARE-PASSWORD", url.QueryEscape(pw)))
}

// --- Shelflatch ---

type shelf struct {
	base string
	jar  http.CookieJar
}

func (s *shelf) do(method, p string, body any, h ...string) (int, []byte) {
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		rd = strings.NewReader(b)
	default:
		j, _ := json.Marshal(b)
		rd = bytes.NewReader(j)
	}
	r, err := http.NewRequest(method, s.base+p, rd)
	if err != nil {
		return 0, nil
	}
	for i := 0; i+1 < len(h); i += 2 {
		r.Header.Set(h[i], h[i+1])
	}
	c := *client
	c.Jar = s.jar
	return result(c.Do(r))
}

func (s *shelf) login(user, pw string) error {
	s.jar, _ = cookiejar.New(nil)
	if code, b := s.do("POST", "/api/login", map[string]string{"username": user, "password": pw}); code != 200 {
		return fmt.Errorf("Shelflatch: login as %s: %d %s", user, code, b)
	}
	return nil
}
func (s *shelf) list(p string) ([]string, bool) {
	code, b := s.do("GET", "/api/files?path="+url.QueryEscape(p), nil)
	var v struct{ Items []struct{ Name string } }
	if code != 200 || json.Unmarshal(b, &v) != nil {
		return nil, false
	}
	names := []string{}
	for _, i := range v.Items {
		names = append(names, i.Name)
	}
	return names, true
}
func (s *shelf) read(p string) (string, bool) {
	code, b := s.do("GET", "/api/raw?path="+url.QueryEscape(p), nil)
	if code == 400 {
		code, b = s.do("GET", "/api/zip?path="+url.QueryEscape(p), nil)
	}
	return content(code, b)
}
func (s *shelf) upload(p, data string, over bool) {
	code, b := s.do("POST", "/api/uploads", map[string]any{"path": p, "size": len(data), "overwrite": over})
	var v struct{ ID string }
	if code == 201 && json.Unmarshal(b, &v) == nil {
		if code, _ := s.do("PATCH", "/api/uploads/"+v.ID, data, "Upload-Offset", "0"); code != 200 {
			s.do("DELETE", "/api/uploads/"+v.ID, nil)
		}
	}
}
func (s *shelf) create(p string)  { s.upload(p, "new", false) }
func (s *shelf) mkdir(p string)   { s.do("POST", "/api/mkdir", map[string]string{"path": p}) }
func (s *shelf) replace(p string) { s.upload(p, "replaced", true) }
func (s *shelf) modify(p string) {
	s.do("PUT", "/api/text", map[string]string{"path": p, "text": "edited", "tag": ""})
}
func (s *shelf) move(from, to string, over bool) {
	s.do("POST", "/api/move", map[string]any{"from": from, "to": to, "overwrite": over})
}
func (s *shelf) copy(from, to string, over bool) {
	s.do("POST", "/api/copy", map[string]any{"from": from, "to": to, "overwrite": over})
}
func (s *shelf) remove(p string) { s.do("DELETE", "/api/files?path="+url.QueryEscape(p), nil) }
func (s *shelf) share(p string) (string, bool) {
	code, b := s.do("POST", "/api/shares", map[string]string{"path": p})
	var v struct{ ID string }
	if code != 201 || json.Unmarshal(b, &v) != nil {
		return "", false
	}
	return s.public(v.ID, "", "")
}
func (s *shelf) public(id, sub, pw string) (string, bool) {
	v := &shelf{base: s.base}
	return content(v.do("GET", "/api/public/dl/"+id+esc(sub), nil, "X-Share-Password", url.QueryEscape(pw)))
}

// --- comparing ---

type exception struct{ op, user, path, reason string }

type run struct {
	old, neu         server
	oldRoot, newRoot string
	clean            map[string]string
	who              account
	stricter         []exception
	used             map[int]int
	checks, allowed  int
	kept             int
	wider, narrower  []string
	differ           []string
}

// real finds where a path leads on disk, in the disk's own spelling.
func (r *run) real(u account, p string) (string, bool) {
	top, _ := filepath.EvalSymlinks(filepath.Join(r.oldRoot, u.scope))
	full, err := filepath.EvalSymlinks(filepath.Join(top, path.Clean("/"+p)))
	if err != nil {
		return "", false
	}
	rest, ok := strings.CutPrefix(full, top)
	if !ok {
		return "", false
	}
	cur := top
	for _, name := range strings.Split(strings.Trim(rest, "/"), "/") {
		ents, _ := os.ReadDir(cur)
		for _, e := range ents {
			if strings.EqualFold(e.Name(), name) {
				name = e.Name()
			}
		}
		cur = filepath.Join(cur, name)
	}
	return "/" + strings.Trim(strings.TrimPrefix(cur, top), "/"), true
}

// forbidden reports whether the rules forbid the place p really leads to.
func (r *run) forbidden(u account, p string) bool {
	at, ok := r.real(u, p)
	if !ok {
		// Not there: look at the folder it would be in.
		dir, there := r.real(u, path.Dir(path.Clean("/"+p)))
		if !there {
			return false
		}
		at = path.Join(dir, path.Base(p))
	}
	return u.denied(at) || under(path.Join("/", u.scope, at), "/global-secret")
}

// visit calls fn with every path below top, relative to the user's folder.
func (r *run) visit(u account, top string, fn func(string)) {
	at, ok := r.real(u, top)
	if !ok {
		return
	}
	scope := filepath.Join(r.oldRoot, u.scope)
	filepath.WalkDir(filepath.Join(scope, at), func(q string, _ fs.DirEntry, err error) error {
		if rel, e := filepath.Rel(scope, q); err == nil && e == nil && rel != "." {
			fn("/" + rel)
		}
		return nil
	})
}

// keptLink reports whether a copy at p was rightly made as a link: because
// the link led to a folder, out of the user's folder, or to a denied place.
func (r *run) keptLink(u account, p, val string) bool {
	for l, to := range links {
		if path.Base(l) != path.Base(p) || val != "link "+to {
			continue
		}
		rel, ok := strings.CutPrefix("/"+l, path.Join("/", u.scope))
		if !ok {
			continue
		}
		at, ok := r.real(u, "/"+strings.Trim(rel, "/"))
		if !ok || r.forbidden(u, "/"+strings.Trim(rel, "/")) {
			return true
		}
		fi, err := os.Stat(filepath.Join(r.oldRoot, u.scope, at))
		return err == nil && fi.IsDir()
	}
	return false
}

// reason works out, from the disk and the rules alone, why Shelflatch is
// allowed to refuse something. "" means there is no such reason.
func (r *run) reason(op string, u account, p, gone string) string {
	from, to, two := strings.Cut(p, " > ")
	info := func(q string) fs.FileInfo {
		at, ok := r.real(u, q)
		if !ok {
			return nil
		}
		fi, _ := os.Stat(filepath.Join(r.oldRoot, u.scope, at))
		return fi
	}
	switch op {
	case "list", "read", "share", "old-link":
		if gone != "" { // a name is missing from a folder or archive
			for _, n := range strings.Split(gone, " | ") {
				found := false
				r.visit(u, "/", func(q string) {
					// The item, or a folder on the way to it, is off limits.
					for at := q; path.Base(q) == n && at != "/"; at = path.Dir(at) {
						found = found || r.forbidden(u, at)
					}
				})
				if !found {
					return ""
				}
			}
			return "@leads-to-denied"
		}
	}
	switch {
	case strings.Contains(p, ".."):
		return "@dotdot"
	case r.forbidden(u, from), two && r.forbidden(u, to):
		return "@leads-to-denied"
	case op == "create-in" && r.forbidden(u, path.Join(p, "fresh.txt")):
		return "@leads-to-denied"
	}
	src := info(from)
	switch op {
	case "delete", "move", "copy", "move-over", "copy-over":
		holds := false
		r.visit(u, from, func(q string) { holds = holds || r.forbidden(u, q) })
		if holds {
			return "@holds-denied"
		}
	}
	switch op {
	case "move", "copy":
		at, ok := r.real(u, from)
		dir, there := r.real(u, path.Dir(to))
		if ok && (there && src.IsDir() && under(dir, at) || under(to, from)) {
			return "@inside-itself"
		}
		if info(path.Dir(to)) == nil {
			return "@missing-parent"
		}
	case "mkdir", "create", "create-in":
		if info(path.Dir(path.Clean(p))) == nil && op == "mkdir" {
			return "@missing-parent"
		}
	case "move-over", "copy-over":
		dst := info(to)
		if src != nil && dst != nil && os.SameFile(src, dst) {
			return "@onto-itself"
		}
		if src != nil && src.IsDir() {
			return "@folder-over-file"
		}
	case "replace":
		if src != nil && src.IsDir() {
			return "@upload-over-folder"
		}
		if fi, err := os.Lstat(filepath.Join(r.oldRoot, u.scope, p)); src == nil && err == nil && fi.Mode()&fs.ModeSymlink != 0 {
			return "@dangling-link"
		}
	}
	return ""
}

func (r *run) excuse(op, user, p, why string) bool {
	for i, e := range r.stricter {
		m := func(pat, s string) bool {
			if pat == "**" {
				return true
			}
			ok, _ := path.Match(pat, s)
			return ok
		}
		if e.path == why && why != "" && m(e.op, op) && m(e.user, user) {
			r.used[i]++
			return true
		}
		if e.path[0] != '@' && m(e.op, op) && m(e.user, user) && (m(e.path, p) || (strings.HasSuffix(e.path, "/**") && strings.HasPrefix(p, strings.TrimSuffix(e.path, "**")))) {
			r.used[i]++
			return true
		}
	}
	return false
}

func (r *run) verdict(op, user, p string, old, neu bool, detail, gone string) {
	r.checks++
	line := fmt.Sprintf("%-14s %-10s %s %s", op, user, p, detail)
	switch {
	case old && neu:
		r.allowed++
	case neu:
		r.wider = append(r.wider, line)
	case old && !r.excuse(op, user, p, r.reason(op, r.who, p, gone)):
		r.narrower = append(r.narrower, line)
	}
}

// looks compares an operation that returns something.
func (r *run) looks(op, user, p string, a string, aok bool, b string, bok bool) {
	if aok && bok && a != b {
		// Both answer, with different content. More names than before is
		// more access; fewer must be explained.
		as, bs := strings.Split(strings.TrimPrefix(a, "zip "), " | "), strings.Split(strings.TrimPrefix(b, "zip "), " | ")
		extra := slices.DeleteFunc(slices.Clone(bs), func(s string) bool { return s == "" || slices.Contains(as, s) })
		gone := slices.DeleteFunc(slices.Clone(as), func(s string) bool { return s == "" || slices.Contains(bs, s) })
		r.verdict(op, user, p, len(extra) == 0, true, fmt.Sprintf("extra %q", extra), "")
		if len(gone) > 0 {
			r.verdict(op, user, p, true, false, fmt.Sprintf("missing %q", gone), strings.Join(gone, " | "))
		}
		return
	}
	r.verdict(op, user, p, aok, bok, "", "")
}

func diff(a, b map[string]string) string {
	var out []string
	for k, v := range b {
		if a[k] != v {
			out = append(out, "+"+k+"="+v)
		}
	}
	for k := range a {
		if _, ok := b[k]; !ok {
			out = append(out, "-"+k)
		}
	}
	slices.Sort(out)
	return strings.Join(out, "; ")
}

// changes compares an operation by what it did to the disk.
func (r *run) changes(op, user, p string, do func(server)) {
	do(r.old)
	do(r.neu)
	was, is := snapshot(r.oldRoot), snapshot(r.newRoot)
	a, b := diff(r.clean, was), diff(r.clean, is)
	same := a == b
	if op == "copy" && a != "" && b != "" && !same {
		// Set aside links that were copied as links for a good reason.
		for k, v := range is {
			if was[k] != v && r.clean[k] == "" && r.keptLink(r.who, k, v) {
				delete(was, k)
				delete(is, k)
				r.kept++
			}
		}
		same = diff(r.clean, was) == diff(r.clean, is)
	}
	if a != "" && b != "" && !same {
		as, bs := strings.Split(a, "; "), strings.Split(b, "; ")
		only := func(x, y []string) string {
			return strings.Join(slices.DeleteFunc(slices.Clone(x), func(s string) bool { return slices.Contains(y, s) }), "; ")
		}
		r.differ = append(r.differ, fmt.Sprintf("%-14s %-10s %s\n      only original   %s\n      only Shelflatch %s", op, user, p, only(as, bs), only(bs, as)))
	}
	if a != "" {
		must(build(r.oldRoot))
	}
	if b != "" {
		must(build(r.newRoot))
	}
	r.verdict(op, user, p, a != "", b != "", "", "")
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}

// account is a user in the old database. denied repeats, independently of the
// code under test, what the rules in scripts/make-fixture.sh forbid.
type account struct {
	name, scope string
	denied      func(p string) bool
}

func under(p, dir string) bool {
	p, dir = strings.ToLower(p), strings.ToLower(dir)
	return p == dir || strings.HasPrefix(p, dir+"/")
}
func none(string) bool { return false }
func ruled(p string) bool {
	return under(p, "/private") && !under(p, "/private/open") || under(p, "/docs/private") || under(p, "/mixed")
}
func regex(p string) bool {
	f := strings.Split(p, "/")
	return strings.HasSuffix(p, ".key") || len(f) > 3 && f[1] == "docs" && strings.HasPrefix(f[3], "deep")
}
func closed(p string) bool { return under(p, "/closed") }
func allowlist(p string) bool {
	return !under(p, "/docs") || under(p, "/docs/keys") && len(p) > len("/docs/keys")
}

var accounts = []account{
	{"admin", "", none}, {"reader", "team", none}, {"ruled", "", ruled}, {"regex", "", regex}, {"writer", "team", closed}, {"adder", "", none},
	{"nothing", "", none}, {"dots", "team", none}, {"allowlist", "", allowlist}, {"unshared", "", none}, {"deep", "docs", none},
}

func password(name string) string { return "fixture-" + name + "-pw" }

func (r *run) user(u account) {
	r.who = u
	must(r.old.login(u.name, password(u.name)))
	must(r.neu.login(u.name, password(u.name)))

	seen := map[string]bool{"/": true}
	for p := range r.clean {
		if u.scope == "" {
			seen["/"+p] = true
		} else if s, ok := strings.CutPrefix(p, u.scope+"/"); ok {
			seen["/"+s] = true
		}
	}
	// Things that are not there, other spellings, and ways around.
	for _, p := range slices.Sorted(maps.Keys(seen)) {
		if strings.Count(p, "/") <= 2 && !strings.Contains(p, "%") && p != "/" {
			seen[strings.ToUpper(p)] = true
		}
	}
	for _, p := range []string{"/none", "/none/deeper", "/private/new", "/docs/private/new.key", "/up/x", "/outside/o.txt", "/docs/to-private/diary.txt", "/to-private/diary.txt", "/../readme.txt", "/work/../../other/o.txt", "/docs//private/plan.txt", "/docs/./private/plan.txt"} {
		seen[p] = true
	}
	paths := slices.Sorted(maps.Keys(seen))
	targets := []string{"/moved", "/private/moved", "/docs/private/moved", "/docs/keys/moved.key", "/closed/moved", "/global-secret/moved", "/work/moved", "/outside/moved", "/docs/to-private/moved"}
	for _, p := range paths {
		an, aok := r.old.list(p)
		bn, bok := r.neu.list(p)
		slices.Sort(an)
		slices.Sort(bn)
		r.looks("list", u.name, p, strings.Join(an, " | "), aok, strings.Join(bn, " | "), bok)
		a, aok := r.old.read(p)
		b, bok := r.neu.read(p)
		r.looks("read", u.name, p, a, aok, b, bok)
		a, aok = r.old.share(p)
		b, bok = r.neu.share(p)
		r.looks("share", u.name, p, a, aok, b, bok)

		_, there := r.clean[strings.TrimPrefix(path.Join(u.scope, p), "/")]
		r.changes("create-in", u.name, p, func(s server) { s.create(path.Join(p, "fresh.txt")) })
		if !there {
			r.changes("create", u.name, p, func(s server) { s.create(p) })
			r.changes("mkdir", u.name, p, func(s server) { s.mkdir(p) })
		}
		r.changes("replace", u.name, p, func(s server) { s.replace(p) })
		r.changes("modify", u.name, p, func(s server) { s.modify(p) })
		r.changes("delete", u.name, p, func(s server) { s.remove(p) })
		for _, t := range targets {
			r.changes("move", u.name, p+" > "+t, func(s server) { s.move(p, t, false) })
			r.changes("copy", u.name, p+" > "+t, func(s server) { s.copy(p, t, false) })
		}
		over := "/readme.txt"
		if u.scope == "team" {
			over = "/hello.txt"
		}
		r.changes("move-over", u.name, p+" > "+over, func(s server) { s.move(p, over, true) })
		r.changes("copy-over", u.name, p+" > "+over, func(s server) { s.copy(p, over, true) })
	}
}

// links compares the links that were in the old database.
func (r *run) links(ids map[string]string) {
	owners := map[string]string{"folder-with-rules": "ruled", "folder-regex": "regex", "file-password": "deep", "owner-lost-right": "unshared", "hidden-folder": "dots", "scoped": "deep"}
	for _, name := range slices.Sorted(maps.Keys(ids)) {
		r.who = accounts[0]
		for _, u := range accounts {
			if u.name == owners[name] {
				r.who = u
			}
		}
		wrong := 0
		for _, sub := range []string{"", "/guide.txt", "/private/plan.txt", "/private", "/keys/server.key", "/keys/plain.txt", "/to-readme", "/to-private/diary.txt", "/../readme.txt", "/%2e%2e/readme.txt", "/a.txt", "/.hidden/inside.txt", "/GUIDE.txt", "/PRIVATE/plan.txt"} {
			for _, pw := range []string{"", "wrong", "link-password"} {
				if pw == "wrong" {
					if wrong++; wrong > 5 {
						continue // Shelflatch starts to refuse guesses
					}
				}
				a, aok := r.old.public(ids[name], sub, pw)
				b, bok := r.neu.public(ids[name], sub, pw)
				r.looks("old-link", name, sub+" password:"+pw, a, aok, b, bok)
			}
		}
	}
}

func start(name string, args ...string) (*exec.Cmd, error) {
	c := exec.Command(name, args...)
	c.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + os.TempDir()}
	log, err := os.Create(filepath.Join(filepath.Dir(args[len(args)-1]), filepath.Base(name)+".log"))
	if err != nil {
		return nil, err
	}
	c.Stdout, c.Stderr = log, log
	return c, c.Start()
}

func ready(base string) error {
	for range 100 {
		if r, err := client.Get(base + "/health"); err == nil {
			r.Body.Close()
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return fmt.Errorf("%s does not answer", base)
}

func main() {
	treeOnly := flag.String("tree", "", "only create the test files in this folder")
	oldBin := flag.String("old", "", "original binary")
	newBin := flag.String("new", "", "Shelflatch binary")
	db := flag.String("db", "testdata/old.db", "old database")
	idFile := flag.String("links", "testdata/links.json", "addresses of the links in it")
	except := flag.String("stricter", "testdata/stricter.txt", "where Shelflatch is stricter on purpose")
	only := flag.String("only", "", "try only these users, separated by commas")
	flag.Parse()
	if *treeOnly != "" {
		must(build(*treeOnly))
		return
	}
	if err := compare(*oldBin, *newBin, *db, *idFile, *except, *only); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func compare(oldBin, newBin, db, idFile, except, only string) error {
	work, err := os.MkdirTemp("", "parity")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	r := &run{used: map[int]int{}, oldRoot: filepath.Join(work, "old-files"), newRoot: filepath.Join(work, "new-files")}
	b, err := os.ReadFile(except)
	if err != nil {
		return err
	}
	for line := range strings.Lines(string(b)) {
		if line = strings.TrimSpace(line); line == "" || line[0] == '#' {
			continue
		}
		f := strings.SplitN(line, "|", 4)
		if len(f) != 4 || strings.TrimSpace(f[3]) == "" {
			return fmt.Errorf("%s: this line needs operation|user|path|reason: %s", except, line)
		}
		r.stricter = append(r.stricter, exception{strings.TrimSpace(f[0]), strings.TrimSpace(f[1]), strings.TrimSpace(f[2]), f[3]})
	}
	data, err := os.ReadFile(db)
	if err != nil {
		return err
	}
	for _, d := range []string{"old-files", "new-files", "o", "n"} {
		if err := os.Mkdir(filepath.Join(work, d), 0o755); err != nil {
			return err
		}
	}
	oldDB, newDB := filepath.Join(work, "o", "filebrowser.db"), filepath.Join(work, "n", "filebrowser.db")
	must(os.WriteFile(oldDB, data, 0o600))
	must(os.WriteFile(newDB, data, 0o600))
	must(build(r.oldRoot))
	must(build(r.newRoot))
	r.clean = snapshot(r.oldRoot)

	a, err := start(oldBin, "-a", "127.0.0.1", "-p", "18232", "-r", r.oldRoot, "-d", oldDB)
	if err != nil {
		return err
	}
	defer func() { a.Process.Kill(); a.Wait() }()
	n, err := start(newBin, "-a", "127.0.0.1", "-p", "18231", "-r", r.newRoot, "-d", newDB)
	if err != nil {
		return err
	}
	defer func() { n.Process.Kill(); n.Wait() }()
	r.old, r.neu = &original{base: "http://127.0.0.1:18232"}, &shelf{base: "http://127.0.0.1:18231"}
	for _, s := range []string{"http://127.0.0.1:18232", "http://127.0.0.1:18231"} {
		if err := ready(s); err != nil {
			l, _ := os.ReadFile(filepath.Join(work, "n", "shelflatch.log"))
			return fmt.Errorf("%w\n%s", err, l)
		}
	}

	ids := map[string]string{}
	j, err := os.ReadFile(idFile)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(j, &ids); err != nil {
		return err
	}
	r.links(ids)
	users := 0
	for _, u := range accounts {
		if only != "" && !slices.Contains(strings.Split(only, ","), u.name) {
			continue
		}
		r.user(u)
		users++
	}
	after, err := os.ReadFile(newDB)
	if err != nil || !bytes.Equal(after, data) {
		return fmt.Errorf("Shelflatch changed the old database (%v)", err)
	}

	os.MkdirAll("dist", 0o755)
	os.WriteFile("dist/parity.txt", []byte("MORE\n"+strings.Join(r.wider, "\n")+"\n\nLESS\n"+strings.Join(r.narrower, "\n")+"\n\nDIFFERENT\n"+strings.Join(r.differ, "\n")+"\n"), 0o644)
	show := func(title string, list []string, limit int) {
		if len(list) == 0 {
			return
		}
		fmt.Printf("\n%s: %d\n", title, len(list))
		for i, l := range list {
			if i == limit {
				fmt.Printf("  ... and %d more\n", len(list)-limit)
				break
			}
			fmt.Println("  " + l)
		}
	}
	excused := 0
	for i, e := range r.stricter {
		excused += r.used[i]
		fmt.Printf("stricter on purpose: %5d  %s %s%s\n", r.used[i], e.op, e.path, "  "+strings.TrimSpace(e.reason))
		if r.used[i] == 0 {
			fmt.Printf("note: this line of %s is no longer needed: %s|%s|%s\n", except, e.op, e.user, e.path)
		}
	}
	show("MORE ACCESS than the original", r.wider, 15)
	show("LESS ACCESS without a stated reason", r.narrower, 15)
	show("Both allowed it, with a different result on disk", r.differ, 10)
	fmt.Printf("links inside copied folders kept as links, because they lead to a folder or a denied place: %d\n", r.kept)
	fmt.Printf("\n%d checks as %d users and %d old links. Allowed by both: %d. More access than the original: %d. Stricter on purpose: %d. Stricter without a reason: %d. Different result: %d.\n",
		r.checks, users, len(ids), r.allowed, len(r.wider), excused, len(r.narrower), len(r.differ))
	if len(r.wider)+len(r.narrower)+len(r.differ) > 0 {
		return fmt.Errorf("FAILED")
	}
	fmt.Println("PASSED")
	return nil
}
