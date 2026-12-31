package web

import (
	"errors"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tfb414/shelflatch/internal/access"
	"github.com/tfb414/shelflatch/internal/store"
	"github.com/tfb414/shelflatch/internal/vfs"
)

func formatID(id uint64) string { return strconv.FormatUint(id, 10) }

func (c *req) list() error {
	return c.with(func(f *vfs.FS) error {
		es, err := f.List(c.q("path"))
		if err != nil {
			return err
		}
		return c.json(map[string]any{"items": es})
	})
}

// safeInline are the only types a browser may display directly. Everything
// else is a download, so nothing a user uploads can run as part of this site.
var safeInline = map[string]string{
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp",
	".avif": "image/avif", ".bmp": "image/bmp", ".ico": "image/x-icon", ".jfif": "image/jpeg",
	".mp4": "video/mp4", ".m4v": "video/mp4", ".webm": "video/webm", ".ogv": "video/ogg", ".mov": "video/quicktime", ".mkv": "video/x-matroska",
	".mp3": "audio/mpeg", ".m4a": "audio/mp4", ".aac": "audio/aac", ".ogg": "audio/ogg", ".oga": "audio/ogg", ".opus": "audio/ogg", ".flac": "audio/flac", ".wav": "audio/wav",
	".pdf": "application/pdf", ".txt": "text/plain; charset=utf-8", ".log": "text/plain; charset=utf-8", ".md": "text/plain; charset=utf-8",
}

func serve(w http.ResponseWriter, r *http.Request, f *vfs.FS, p, name string, inline bool) error {
	h, fi, err := f.OpenFile(p)
	if err != nil {
		return err
	}
	defer h.Close()
	hd := w.Header()
	ct := safeInline[strings.ToLower(path.Ext(name))]
	policy := "sandbox; default-src 'none'; frame-ancestors 'self'"
	if inline && ct == "application/pdf" {
		// The browser's PDF viewer does not start inside a sandbox.
		policy = "default-src 'none'; object-src 'self'; style-src 'unsafe-inline'; frame-ancestors 'self'"
	}
	if !inline || ct == "" {
		inline, ct = false, "application/octet-stream"
	}
	hd.Set("Content-Security-Policy", policy)
	hd.Set("Content-Type", ct)
	hd.Set("Content-Disposition", attachment(name, inline))
	hd.Set("Cache-Control", "private, no-cache")
	hd.Set("ETag", `"`+vfs.Tag(fi)+`"`)
	http.ServeContent(w, r, "", fi.ModTime(), h)
	return nil
}

func (c *req) raw() error {
	return c.with(func(f *vfs.FS) error {
		p := c.q("path")
		return serve(c.w, c.r, f, p, path.Base(path.Clean("/"+p)), c.q("inline") == "1")
	})
}

func zipOut(w http.ResponseWriter, r *http.Request, f *vfs.FS, ps []string, name string) error {
	if err := f.CheckZip(ps); err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", attachment(name+".zip", false))
	if err := f.Zip(r.Context(), w, ps); err != nil {
		// Too late for an error page. Break the connection so that the
		// browser reports a failed download, not a complete one.
		panic(http.ErrAbortHandler)
	}
	return nil
}

func (c *req) zip() error {
	return c.with(func(f *vfs.FS) error {
		ps := c.r.URL.Query()["path"]
		if len(ps) == 0 || len(ps) > 1000 {
			return bad("choose what to download")
		}
		name := path.Base(path.Clean("/" + ps[0]))
		if len(ps) > 1 {
			name = path.Base(path.Dir(path.Clean("/" + ps[0])))
		}
		if name == "/" {
			name = "files"
		}
		return zipOut(c.w, c.r, f, ps, name)
	})
}

func (c *req) text() error {
	return c.with(func(f *vfs.FS) error {
		text, tag, err := f.ReadText(c.q("path"))
		if err != nil {
			return err
		}
		return c.json(map[string]any{"text": text, "tag": tag})
	})
}

func (c *req) saveText() error {
	var in struct{ Path, Text, Tag string }
	if err := c.bodyMax(&in, 8*vfs.MaxText); err != nil {
		return err
	}
	if len(in.Text) > vfs.MaxText {
		return vfs.ErrTooLong
	}
	return c.with(func(f *vfs.FS) error {
		tag, err := f.WriteText(in.Path, in.Text, in.Tag)
		if err != nil {
			return err
		}
		return c.json(map[string]string{"tag": tag})
	})
}

func (c *req) mkdir() error {
	var in struct{ Path string }
	if err := c.body(&in); err != nil {
		return err
	}
	return c.with(func(f *vfs.FS) error {
		if err := f.Mkdir(in.Path); err != nil {
			return err
		}
		c.w.WriteHeader(201)
		return nil
	})
}

func (c *req) remove() error {
	return c.with(func(f *vfs.FS) error {
		p := c.q("path")
		real := f.Canonical(p)
		if err := f.Remove(p); err != nil {
			return err
		}
		if err := c.gone(p, real); err != nil {
			return err
		}
		return c.done()
	})
}

type fromTo struct {
	From, To  string
	Overwrite bool
}

func (c *req) move() error {
	var in fromTo
	if err := c.body(&in); err != nil {
		return err
	}
	return c.with(func(f *vfs.FS) error {
		real := f.Canonical(in.From)
		moved := f.Move(in.From, in.To, in.Overwrite)
		if moved != nil && !errors.Is(moved, vfs.ErrLeftover) {
			return moved
		}
		if err := c.gone(in.From, real); err != nil {
			return err
		}
		if moved != nil {
			return moved
		}
		return c.done()
	})
}

func (c *req) copy() error {
	var in fromTo
	if err := c.body(&in); err != nil {
		return err
	}
	return c.with(func(f *vfs.FS) error {
		skipped, err := f.Copy(c.r.Context(), in.From, in.To, in.Overwrite)
		if err != nil {
			return err
		}
		return c.json(map[string]int{"skipped": skipped})
	})
}

// gone removes links to something that was deleted or moved away, whoever made
// them. Otherwise a link would come back to life with whatever later takes the
// same name.
func (c *req) gone(ps ...string) error {
	us, err := c.s.Store.Users()
	if err != nil {
		return err
	}
	scopes := map[uint64]string{}
	for _, u := range us {
		scopes[u.ID] = u.Scope
	}
	fold := func(p string) string {
		if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
			return strings.ToLower(p)
		}
		return p
	}
	return c.s.Store.DropShares(func(sh store.Share) bool {
		at := fold(path.Join("/", scopes[sh.Owner], sh.Path))
		for _, p := range ps {
			if p == "" {
				continue
			}
			top := fold(path.Join("/", c.user.Scope, p))
			if at == top || strings.HasPrefix(at, top+"/") {
				return true
			}
		}
		return false
	})
}

// --- uploads ---

func (c *req) startUpload() error {
	var in struct {
		Path      string
		Size      int64
		Overwrite bool
	}
	if err := c.body(&in); err != nil {
		return err
	}
	if in.Size < 0 {
		return bad("the size is missing")
	}
	return c.with(func(f *vfs.FS) error {
		part, err := f.StartUpload(in.Path, in.Overwrite)
		if err != nil {
			return err
		}
		if in.Size == 0 {
			if err := f.FinishUpload(part, in.Path, in.Overwrite); err != nil {
				f.DropUpload(part)
				return err
			}
			return writeJSON(c.w, 201, map[string]any{"id": "", "offset": 0, "done": true})
		}
		up := store.Upload{ID: store.Token(16), User: c.user.ID, Scope: c.user.Scope, Path: in.Path, Part: part, Size: in.Size, Overwrite: in.Overwrite}
		if err := c.s.Store.SaveUpload(up); err != nil {
			f.DropUpload(part)
			return err
		}
		return writeJSON(c.w, 201, map[string]any{"id": up.ID, "offset": 0, "done": false})
	})
}

func (c *req) upload(fn func(store.Upload, *vfs.FS) error) error {
	id := c.r.PathValue("id")
	up, err := c.s.Store.Upload(id)
	if err != nil {
		return err
	}
	if up.User != c.user.ID || up.Scope != c.user.Scope {
		return store.ErrNotFound
	}
	if !c.user.Perm.Create {
		return access.ErrDenied
	}
	l, _ := c.s.busy.LoadOrStore(id, &sync.Mutex{})
	mu := l.(*sync.Mutex)
	if !mu.TryLock() {
		return failure{409, "this upload is busy"}
	}
	defer mu.Unlock()
	return c.with(func(f *vfs.FS) error { return fn(up, f) })
}

func (c *req) uploadState() error {
	return c.upload(func(up store.Upload, f *vfs.FS) error {
		n, err := f.UploadOffset(up.Part)
		if err != nil {
			return err
		}
		return c.json(map[string]any{"id": up.ID, "offset": n, "size": up.Size})
	})
}

func (c *req) uploadChunk() error {
	return c.upload(func(up store.Upload, f *vfs.FS) error {
		at, err := strconv.ParseInt(c.r.Header.Get("Upload-Offset"), 10, 64)
		if err != nil || at < 0 {
			return bad("the Upload-Offset header is missing")
		}
		if c.r.ContentLength > up.Size-at {
			return vfs.ErrTooBig
		}
		n, err := f.Append(up.Part, at, up.Size, idleReader{c.r.Body, http.NewResponseController(c.w)})
		c.w.Header().Set("Upload-Offset", strconv.FormatInt(n, 10))
		if err != nil {
			return err
		}
		if n < up.Size {
			if err := c.s.Store.SaveUpload(up); err != nil {
				return err
			}
			return c.json(map[string]any{"offset": n, "done": false})
		}
		if err := f.FinishUpload(up.Part, up.Path, up.Overwrite); err != nil {
			if !errors.Is(err, vfs.ErrExists) {
				c.s.discard(up)
			}
			return err
		}
		c.s.busy.Delete(up.ID)
		if err := c.s.Store.DeleteUpload(up.ID); err != nil {
			return err
		}
		return c.json(map[string]any{"offset": n, "done": true})
	})
}

var uploadIdle = time.Minute // shorter in tests

// idleReader gives up on a sender that has gone quiet.
type idleReader struct {
	r  io.Reader
	rc *http.ResponseController
}

func (i idleReader) Read(p []byte) (int, error) {
	i.rc.SetReadDeadline(time.Now().Add(uploadIdle))
	return i.r.Read(p)
}

func (c *req) dropUpload() error {
	return c.upload(func(up store.Upload, f *vfs.FS) error {
		if err := f.DropUpload(up.Part); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		c.s.busy.Delete(up.ID)
		if err := c.s.Store.DeleteUpload(up.ID); err != nil {
			return err
		}
		return c.done()
	})
}

func init() {
	// Go would otherwise look at the machine's own list of file types.
	mime.AddExtensionType(".js", "text/javascript; charset=utf-8")
}
