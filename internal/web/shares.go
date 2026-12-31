package web

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/tfb414/shelflatch/internal/access"
	"github.com/tfb414/shelflatch/internal/store"
	"github.com/tfb414/shelflatch/internal/vfs"
)

func (c *req) shares() error {
	if !c.user.Perm.Can(access.Share) {
		return c.json([]any{})
	}
	who := c.user.ID
	if c.user.Perm.Admin {
		who = 0
	}
	list, err := c.s.Store.Shares(who)
	if err != nil {
		return err
	}
	names, err := c.names()
	if err != nil {
		return err
	}
	out := []map[string]any{}
	for _, v := range list {
		m := map[string]any{"id": v.ID, "path": v.Path, "owner": names[v.Owner], "mine": v.Owner == c.user.ID, "password": v.Hash != ""}
		if !v.Expires.IsZero() {
			m["expires"] = v.Expires
		}
		out = append(out, m)
	}
	return c.json(out)
}

func (c *req) addShare() error {
	var in struct {
		Path     string
		Password string
		Expires  time.Time
	}
	if err := c.body(&in); err != nil {
		return err
	}
	if !in.Expires.IsZero() && !in.Expires.After(time.Now()) {
		return bad("that date has already passed")
	}
	return c.with(func(f *vfs.FS) error {
		p, err := vfs.Clean(in.Path)
		if err != nil {
			return err
		}
		e, err := f.Stat(access.Share, p)
		if err != nil {
			return err
		}
		if e.Kind == vfs.KindSpecial {
			return vfs.ErrSpecial
		}
		sh := store.Share{ID: store.Token(16), Path: p, Owner: c.user.ID, Expires: in.Expires.UTC(), Created: time.Now().UTC()}
		if in.Password != "" {
			if sh.Hash, err = HashPassword(in.Password, 1); err != nil {
				return err
			}
		}
		if err := c.s.Store.SaveShare(sh); err != nil {
			return err
		}
		return writeJSON(c.w, 201, map[string]string{"id": sh.ID})
	})
}

func (c *req) deleteShare() error {
	who := c.user.ID
	if c.user.Perm.Admin {
		who = 0
	}
	if !c.user.Perm.Can(access.Share) {
		return access.ErrDenied
	}
	if err := c.s.Store.DeleteShare(c.r.PathValue("hash"), who); err != nil {
		return err
	}
	return c.done()
}

// --- visitors ---

type visit struct {
	f    *vfs.FS // the owner's folder, or the shared folder itself
	path string  // within f
	name string
	dir  bool // the share is a folder
}

func (v visit) close() { v.f.Close() }

var errNeedPassword = failure{401, "this link needs a password"}

// share looks a link up. The answer is the same for unknown, expired and
// revoked links.
func (c *req) share() (store.Share, error) { return c.s.Store.Share(c.r.PathValue("hash")) }

// visit opens a link for a visitor, checking what the owner may do right now.
func (c *req) visit() (visit, error) {
	sh, err := c.share()
	if err != nil {
		return visit{}, err
	}
	if sh.Hash != "" && !c.unlocked(sh) {
		pw := c.r.Header.Get("X-Share-Password")
		if pw == "" {
			return visit{}, errNeedPassword
		}
		if u, err := url.QueryUnescape(pw); err == nil {
			pw = u
		}
		if err := c.tryShare(sh, pw); err != nil {
			return visit{}, err
		}
	}
	owner, err := c.s.Store.User(sh.Owner)
	if err != nil || owner.Disabled || !owner.Perm.Can(access.Share) {
		return visit{}, store.ErrNotFound
	}
	f, err := c.s.openFS(owner, c.set)
	if err != nil {
		return visit{}, store.ErrNotFound
	}
	defer f.Close()
	e, err := f.Stat(access.Share, sh.Path)
	if err != nil {
		return visit{}, store.ErrNotFound
	}
	below, err := vfs.Clean(c.r.PathValue("path"))
	if err != nil {
		return visit{}, err
	}
	if e.Kind != vfs.KindDir {
		// Anything after a file's link is only a name for the download.
		own, err := c.s.openFS(owner, c.set)
		return visit{f: own, path: sh.Path, name: e.Name}, err
	}
	sub, err := f.Sub(sh.Path)
	if err != nil {
		return visit{}, store.ErrNotFound
	}
	v := visit{f: sub, path: below, name: path.Base(below), dir: true}
	if below == "/" {
		if v.name = path.Base(sh.Path); v.name == "/" {
			v.name = "files"
		}
	}
	return v, nil
}

func (c *req) unlockCookie(sh store.Share) (name, sig string) {
	h := sha256.Sum256([]byte(sh.ID))
	return "shelflatch_link_" + hex.EncodeToString(h[:8]), sh.ID + "\x00" + sh.Hash
}

func (c *req) sign(what string, until int64) string {
	m := hmac.New(sha256.New, c.set.Key)
	m.Write([]byte(strconv.FormatInt(until, 10) + "\x00" + what))
	return strconv.FormatInt(until, 10) + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func (c *req) unlocked(sh store.Share) bool {
	name, what := c.unlockCookie(sh)
	ck, err := c.r.Cookie(name)
	if err != nil {
		return false
	}
	t, _, _ := strings.Cut(ck.Value, ".")
	until, err := strconv.ParseInt(t, 10, 64)
	return err == nil && time.Now().Unix() < until && hmac.Equal([]byte(ck.Value), []byte(c.sign(what, until)))
}

func (c *req) tryShare(sh store.Share, pw string) error {
	byAddr, byLink := "a\x00"+c.addr(), "s\x00"+sh.ID+"\x00"+c.addr()
	if c.s.logins.blocked(byAddr, addressLimit) || c.s.logins.blocked(byLink, accountLimit) {
		return errTooMany
	}
	if !c.s.checkPassword(sh.Hash, pw) {
		c.s.logins.fail(byAddr)
		c.s.logins.fail(byLink)
		return failure{401, "that password is not right"}
	}
	return nil
}

func (c *req) publicUnlock() error {
	var in struct{ Password string }
	if err := c.body(&in); err != nil {
		return err
	}
	sh, err := c.share()
	if err != nil {
		return err
	}
	if sh.Hash == "" {
		return c.done()
	}
	if err := c.tryShare(sh, in.Password); err != nil {
		return err
	}
	name, what := c.unlockCookie(sh)
	http.SetCookie(c.w, &http.Cookie{
		Name: name, Value: c.sign(what, time.Now().Add(12*time.Hour).Unix()), Path: cookiePath(c.s.BaseURL), MaxAge: 12 * 3600,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: c.secure(),
	})
	return c.done()
}

func (c *req) publicList() error {
	v, err := c.visit()
	if err != nil {
		return err
	}
	defer v.close()
	e, err := v.f.Stat(access.List, v.path)
	if err != nil {
		return err
	}
	e.Name = v.name
	out := map[string]any{"item": e, "folder": v.dir}
	if e.Kind == vfs.KindDir {
		if out["items"], err = v.f.List(v.path); err != nil {
			return err
		}
	}
	return c.json(out)
}

func (c *req) publicDownload() error {
	v, err := c.visit()
	if err != nil {
		return err
	}
	defer v.close()
	// Links are public on purpose, so other sites may embed the picture.
	c.w.Header().Set("Cross-Origin-Resource-Policy", "cross-origin")
	inline := c.q("inline") == "1" || c.q("inline") == "true"
	err = serve(c.w, c.r, v.f, v.path, v.name, inline)
	if errors.Is(err, vfs.ErrIsDir) {
		return zipOut(c.w, c.r, v.f, []string{v.path}, v.name)
	}
	return err
}
