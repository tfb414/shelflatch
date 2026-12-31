// Package web serves the interface and the API. It never opens users' files
// itself; that is the job of package vfs.
package web

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/tfb414/shelflatch/internal/access"
	"github.com/tfb414/shelflatch/internal/store"
	"github.com/tfb414/shelflatch/internal/vfs"
)

//go:embed ui
var ui embed.FS

// Config is what the server needs to run.
type Config struct {
	Store   *store.Store
	Root    string   // the served folder
	Protect []string // files never to serve, such as the databases
	BaseURL string   // "" or "/files"
	Proxies []netip.Prefix
	NoAuth  bool // everyone is user 1
	TLS     bool
	Version string
	Log     *log.Logger
}

// Server handles requests. Create it with New.
type Server struct {
	Config
	logins  limiter
	bcrypts chan struct{}
	busy    sync.Map // upload ID -> *sync.Mutex
	known   sync.Map // name + address that logged in before
	assets  string   // content hash, so browsers may cache for good
	shell   string
	warned  sync.Once
}

// New prepares a server.
func New(c Config) (*Server, error) {
	if c.Log == nil {
		c.Log = log.New(io.Discard, "", 0)
	}
	c.BaseURL = strings.TrimSuffix("/"+strings.Trim(c.BaseURL, "/"), "/")
	s := &Server{Config: c, bcrypts: make(chan struct{}, 4)}
	h := sha256.New()
	err := fs.WalkDir(ui, "ui", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := ui.ReadFile(p)
		h.Write([]byte(p))
		h.Write(b)
		return err
	})
	if err != nil {
		return nil, err
	}
	s.assets = hex.EncodeToString(h.Sum(nil)[:8])
	b, err := ui.ReadFile("ui/index.html")
	if err != nil {
		return nil, err
	}
	s.shell = strings.NewReplacer("{{base}}", html.EscapeString(s.BaseURL), "{{assets}}", html.EscapeString(s.BaseURL+"/assets/"+s.assets)).Replace(string(b))
	return s, nil
}

const uiPolicy = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; media-src 'self'; connect-src 'self'; frame-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'self'"

// Handler returns the complete HTTP handler.
func (s *Server) Handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, map[string]string{"status": "OK"}) })

	open := func(pat string, fn func(*req) error) { m.HandleFunc(pat, s.wrap(fn)) }
	user := func(pat string, fn func(*req) error) {
		open(pat, func(c *req) error {
			if err := c.signIn(); err != nil {
				return err
			}
			return fn(c)
		})
	}
	admin := func(pat string, fn func(*req) error) {
		user(pat, func(c *req) error {
			if !c.user.Perm.Admin {
				return access.ErrDenied
			}
			return fn(c)
		})
	}

	open("POST /api/login", (*req).login)
	open("GET /api/hello", (*req).hello)
	user("POST /api/logout", (*req).logout)
	user("GET /api/me", (*req).me)
	user("POST /api/password", (*req).password)
	user("GET /api/sessions", (*req).sessions)
	user("DELETE /api/sessions/{id}", (*req).endSession)

	user("GET /api/files", (*req).list)
	user("DELETE /api/files", (*req).remove)
	user("GET /api/raw", (*req).raw)
	user("GET /api/zip", (*req).zip)
	user("GET /api/text", (*req).text)
	user("PUT /api/text", (*req).saveText)
	user("POST /api/mkdir", (*req).mkdir)
	user("POST /api/move", (*req).move)
	user("POST /api/copy", (*req).copy)
	user("POST /api/uploads", (*req).startUpload)
	user("GET /api/uploads/{id}", (*req).uploadState)
	user("PATCH /api/uploads/{id}", (*req).uploadChunk)
	user("DELETE /api/uploads/{id}", (*req).dropUpload)

	user("GET /api/shares", (*req).shares)
	user("POST /api/shares", (*req).addShare)
	user("DELETE /api/shares/{hash}", (*req).deleteShare)

	admin("GET /api/users", (*req).users)
	admin("POST /api/users", (*req).addUser)
	admin("PUT /api/users/{id}", (*req).changeUser)
	admin("DELETE /api/users/{id}", (*req).deleteUser)
	admin("GET /api/settings", (*req).settings)
	admin("PUT /api/settings", (*req).saveSettings)

	open("GET /api/public/share/{hash}", (*req).publicList)
	open("GET /api/public/share/{hash}/{path...}", (*req).publicList)
	open("POST /api/public/unlock/{hash}", (*req).publicUnlock)
	open("GET /api/public/dl/{hash}", (*req).publicDownload)
	open("GET /api/public/dl/{hash}/{path...}", (*req).publicDownload)

	m.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 404, problem{"no such address"}) })
	m.HandleFunc("GET /assets/{hash}/{file...}", s.asset)
	page := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		io.WriteString(w, s.shell)
	}
	for _, p := range []string{"GET /{$}", "GET /files", "GET /files/{path...}", "GET /share/{path...}", "GET /links", "GET /account", "GET /people", "GET /login"} {
		m.HandleFunc(p, page)
	}
	m.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml")
		b, _ := ui.ReadFile("ui/icon.svg")
		w.Write(b)
	})

	cross := http.NewCrossOriginProtection()
	cross.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 403, problem{"this request seems to come from another website; behind a reverse proxy, make it pass the Host header on unchanged"})
	}))
	var h http.Handler = cross.Handler(m)
	inner := h
	h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Our own paths never need "%2F" or "//"; do not let the router
		// redirect, just serve what the path says.
		hd := w.Header()
		hd.Set("X-Content-Type-Options", "nosniff")
		hd.Set("Referrer-Policy", "same-origin")
		hd.Set("Cross-Origin-Resource-Policy", "same-origin")
		hd.Set("Cross-Origin-Opener-Policy", "same-origin")
		hd.Set("Content-Security-Policy", uiPolicy)
		hd.Set("Cache-Control", "no-store")
		defer func() {
			if v := recover(); v != nil {
				if v == http.ErrAbortHandler {
					panic(v)
				}
				s.Log.Printf("internal error on %s %s: %v\n%s", r.Method, routeName(r), v, debug.Stack())
				writeJSON(w, 500, problem{"internal error"})
			}
		}()
		inner.ServeHTTP(w, r)
	})
	if s.BaseURL == "" {
		return h
	}
	strip := http.StripPrefix(s.BaseURL, h)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/health": // so container checks need no base URL
			h.ServeHTTP(w, r)
		case r.URL.Path == s.BaseURL || r.URL.Path == "/":
			http.Redirect(w, r, s.BaseURL+"/", http.StatusFound)
		default:
			strip.ServeHTTP(w, r)
		}
	})
}

// routeName hides share addresses, which are secrets, from the log.
func routeName(r *http.Request) string {
	if r.Pattern != "" {
		return r.Pattern
	}
	return "(unknown)"
}

func (s *Server) asset(w http.ResponseWriter, r *http.Request) {
	name := path.Clean("/" + r.PathValue("file"))[1:]
	b, err := ui.ReadFile("ui/" + name)
	types := map[string]string{".js": "text/javascript; charset=utf-8", ".css": "text/css; charset=utf-8", ".svg": "image/svg+xml"}
	if err != nil || types[path.Ext(name)] == "" {
		writeJSON(w, 404, problem{"not found"})
		return
	}
	w.Header().Set("Content-Type", types[path.Ext(name)])
	if r.PathValue("hash") == s.assets {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	}
	w.Write(b)
}

// Sweep removes expired records and abandoned uploads until ctx ends.
func (s *Server) Sweep(ctx context.Context) {
	for {
		s.sweepOnce(24 * time.Hour)
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Hour):
		}
	}
}

func (s *Server) sweepOnce(age time.Duration) {
	if set, err := s.Store.Settings(); err == nil {
		if err := s.Store.Sweep(set); err != nil {
			s.Log.Printf("cleaning up: %v", err)
		}
	}
	s.logins.sweep()
	ups, _ := s.Store.Uploads()
	for _, u := range ups {
		if time.Since(u.Touched) < age {
			continue
		}
		s.discard(u)
	}
}

func (s *Server) discard(u store.Upload) {
	if f, err := vfs.Open(vfs.Options{Root: s.Root, Scope: u.Scope, Subject: &access.Subject{}}); err == nil {
		f.DropUpload(u.Part)
		f.Close()
	}
	s.Store.DeleteUpload(u.ID)
	s.busy.Delete(u.ID)
}

// --- requests ---

type req struct {
	s       *Server
	w       http.ResponseWriter
	r       *http.Request
	user    store.User
	session store.Session
	set     store.Settings
}

type problem struct {
	Error string `json:"error"`
}

// failure is an error with a chosen status.
type failure struct {
	status int
	msg    string
}

func (f failure) Error() string { return f.msg }

func bad(format string, a ...any) error { return failure{400, fmt.Sprintf(format, a...)} }

var errSignIn = failure{401, "please log in"}

func writeJSON(w http.ResponseWriter, status int, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	w.Write(b)
	return nil
}

func (c *req) json(v any) error { return writeJSON(c.w, 200, v) }

func (c *req) done() error { c.w.WriteHeader(204); return nil }

// body reads a JSON request.
func (c *req) body(v any) error { return c.bodyMax(v, 64<<10) }

func (c *req) bodyMax(v any, limit int64) error {
	http.NewResponseController(c.w).SetReadDeadline(time.Now().Add(30 * time.Second))
	d := json.NewDecoder(http.MaxBytesReader(c.w, c.r.Body, limit))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		if stalled(err) {
			return err
		}
		var big *http.MaxBytesError
		if errors.As(err, &big) {
			return failure{413, "the request is too large"}
		}
		return bad("the request is not valid")
	}
	http.NewResponseController(c.w).SetReadDeadline(time.Time{})
	return nil
}

// stalled reports whether the sender went quiet for too long.
func stalled(err error) bool {
	var n net.Error
	return errors.As(err, &n) && n.Timeout()
}

func status(err error) (int, string) {
	var f failure
	switch {
	case errors.As(err, &f):
		return f.status, f.msg
	case errors.Is(err, access.ErrDenied):
		return 403, "you are not allowed to do this"
	case errors.Is(err, vfs.ErrOutside):
		return 403, vfs.ErrOutside.Error()
	case errors.Is(err, fs.ErrPermission):
		return 403, "the server has no permission for this file or folder"
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, store.ErrNotFound):
		return 404, "not found"
	case errors.Is(err, vfs.ErrTooBig):
		return 413, vfs.ErrTooBig.Error()
	case errors.Is(err, syscall.ENOSPC):
		return 507, "the disk is full"
	case errors.Is(err, syscall.EBUSY):
		return 409, "this is in use on the server; a mounted folder cannot be moved or deleted here"
	case stalled(err):
		return 408, "the data stopped arriving"
	case errors.Is(err, syscall.EROFS):
		return 403, "this folder is read-only on the server"
	}
	for _, e := range []error{vfs.ErrExists, vfs.ErrTree, vfs.ErrInside, vfs.ErrChanged, vfs.ErrOffset, vfs.ErrLeftover, store.ErrTaken, store.ErrLastAdmin} {
		if errors.Is(err, e) {
			return 409, e.Error()
		}
	}
	for _, e := range []error{vfs.ErrInvalid, vfs.ErrIsDir, vfs.ErrNotDir, vfs.ErrSpecial, vfs.ErrBinary, vfs.ErrTooLong} {
		if errors.Is(err, e) {
			return 400, e.Error()
		}
	}
	return 500, "something went wrong on the server; its log has the details"
}

func (s *Server) wrap(fn func(*req) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c := &req{s: s, w: w, r: r}
		var err error
		if c.set, err = s.Store.Settings(); err == nil {
			err = fn(c)
		}
		if err == nil {
			return
		}
		// Always answer. Returning without a word would mean "200 OK", and the
		// connection may well be alive when only the request's body stalled.
		code, msg := status(err)
		if code >= 500 && r.Context().Err() == nil {
			s.Log.Printf("%s: %v", routeName(r), err)
		}
		writeJSON(w, code, problem{msg})
	}
}

// addr is the visitor's address. Forwarded headers count only when they come
// from a configured proxy.
func (c *req) addr() string {
	host, _, err := net.SplitHostPort(c.r.RemoteAddr)
	if err != nil {
		return c.r.RemoteAddr // a socket
	}
	forwarded := strings.Join(c.r.Header.Values("X-Forwarded-For"), ",")
	if !c.viaProxy() {
		if forwarded != "" {
			c.s.warned.Do(func() {
				c.s.Log.Printf("requests arrive through a proxy at %s that is not listed: use --trusted-proxy so that login limits count visitors and not the proxy", host)
			})
		}
		return host
	}
	hops := strings.Split(forwarded, ",")
	for i := len(hops) - 1; i >= 0; i-- {
		a, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			break
		}
		host = a.Unmap().String()
		if !c.s.trusted(host) {
			break
		}
	}
	return host
}

func (s *Server) trusted(host string) bool {
	a, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	a = a.Unmap().WithZone("")
	for _, p := range s.Proxies {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

func (c *req) viaProxy() bool {
	host, _, err := net.SplitHostPort(c.r.RemoteAddr)
	return err == nil && c.s.trusted(host)
}

// secure reports whether the browser uses HTTPS. The header is believed from
// anyone: it can only make the visitor's own cookie stricter.
func (c *req) secure() bool {
	return c.s.TLS || strings.EqualFold(c.r.Header.Get("X-Forwarded-Proto"), "https")
}

func (s *Server) subject(u store.User, set store.Settings) (*access.Subject, error) {
	if u.Disabled {
		return nil, access.ErrDenied
	}
	return access.New(u.Perm, u.HideDotfiles, set.Rules, u.Rules)
}

func (s *Server) openFS(u store.User, set store.Settings) (*vfs.FS, error) {
	sub, err := s.subject(u, set)
	if err != nil {
		return nil, err
	}
	f, err := vfs.Open(vfs.Options{Root: s.Root, Scope: u.Scope, Subject: sub, Protect: s.Protect, FileMode: set.FileMode, DirMode: set.DirMode})
	if errors.Is(err, fs.ErrNotExist) {
		return nil, failure{404, "your folder does not exist on the server; ask an admin"}
	}
	return f, err
}

// files opens the user's folder for one request.
func (c *req) files() (*vfs.FS, error) { return c.s.openFS(c.user, c.set) }

func (c *req) with(fn func(*vfs.FS) error) error {
	f, err := c.files()
	if err != nil {
		return err
	}
	defer f.Close()
	return fn(f)
}

func (c *req) q(name string) string { return c.r.URL.Query().Get(name) }

func cookiePath(base string) string {
	if base == "" {
		return "/"
	}
	return base
}

func attachment(name string, inline bool) string {
	kind := "attachment"
	if inline {
		kind = "inline"
	}
	return kind + "; filename*=UTF-8''" + url.PathEscape(name)
}
