package web

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/tfb414/shelflatch/internal/access"
	"github.com/tfb414/shelflatch/internal/store"
	"github.com/tfb414/shelflatch/internal/vfs"
)

const sessionCookie = "shelflatch_session"

// limiter counts failures per key in a sliding quarter of an hour.
type limiter struct {
	mu sync.Mutex
	m  map[string][]time.Time
}

const (
	limitWindow  = 15 * time.Minute
	accountLimit = 10
	addressLimit = 40
)

func recent(ts []time.Time) []time.Time {
	cut := time.Now().Add(-limitWindow)
	i := 0
	for i < len(ts) && ts[i].Before(cut) {
		i++
	}
	return ts[i:]
}

func (l *limiter) blocked(key string, limit int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(recent(l.m[key])) >= limit
}

func (l *limiter) fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.m == nil {
		l.m = map[string][]time.Time{}
	}
	if len(l.m) > 50_000 {
		clear(l.m) // a flood of names; the address limit still slows it down
	}
	ts := recent(l.m[key])
	if len(ts) < 100 {
		ts = append(slices.Clone(ts), time.Now())
	}
	l.m[key] = ts
}

func (l *limiter) reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.m, key)
}

func (l *limiter) sweep() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for k, ts := range l.m {
		if len(recent(ts)) == 0 {
			delete(l.m, k)
		}
	}
}

var hashCost = bcrypt.DefaultCost // lowered in tests

// dummy is checked when a name is unknown, so both cases take equally long.
var dummy, _ = bcrypt.GenerateFromPassword([]byte("no such user"), bcrypt.DefaultCost)

func (s *Server) checkPassword(hash, pw string) bool {
	s.bcrypts <- struct{}{} // hashing is slow on purpose; do not let it take every core
	defer func() { <-s.bcrypts }()
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(pw)) == nil
}

// HashPassword checks length and hashes.
func HashPassword(pw string, minLen int) (string, error) {
	if len([]rune(pw)) < minLen {
		return "", bad("the password needs at least %d characters", minLen)
	}
	if len(pw) > 72 {
		return "", bad("the password is too long; use at most 72 letters")
	}
	h, err := bcrypt.GenerateFromPassword([]byte(pw), hashCost)
	return string(h), err
}

var errTooMany = failure{429, "too many failed attempts; wait 15 minutes"}

func (c *req) setSession(value string, age int) {
	http.SetCookie(c.w, &http.Cookie{
		Name: sessionCookie, Value: value, Path: cookiePath(c.s.BaseURL), MaxAge: age,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: c.secure(),
	})
}

func (c *req) login() error {
	if c.s.NoAuth || c.set.AuthHeader != "" {
		return failure{403, "password login is off on this server"}
	}
	var in struct{ Username, Password string }
	if err := c.body(&in); err != nil {
		return err
	}
	addr := c.addr()
	byName, byAddr, pair := "u\x00"+in.Username, "a\x00"+addr, in.Username+"\x00"+addr
	_, familiar := c.s.known.Load(pair)
	// A stranger failing on purpose must not lock out someone who has logged
	// in from their own address before.
	if (!familiar && (c.s.logins.blocked(byAddr, addressLimit) || c.s.logins.blocked(byName, accountLimit))) ||
		(familiar && c.s.logins.blocked("p\x00"+pair, accountLimit)) {
		c.w.Header().Set("Retry-After", "900")
		return errTooMany
	}
	u, err := c.s.Store.UserByName(in.Username)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	hash := u.Hash
	if err != nil {
		hash = string(dummy)
	}
	if !c.s.checkPassword(hash, in.Password) || err != nil || u.Disabled {
		c.s.logins.fail(byName)
		c.s.logins.fail(byAddr)
		c.s.logins.fail("p\x00" + pair)
		c.s.Log.Printf("failed login for %.100q from %s", in.Username, addr)
		return failure{401, "wrong user name or password"}
	}
	c.s.known.Store(pair, true)
	c.s.logins.reset("p\x00" + pair)
	id, err := c.s.Store.NewSession(u.ID, addr, c.r.UserAgent())
	if err != nil {
		return err
	}
	c.setSession(id, int(c.set.SessionMax/time.Second))
	c.user = u
	return c.me()
}

// signIn finds out who is asking.
func (c *req) signIn() error {
	switch {
	case c.s.NoAuth:
		u, err := c.s.Store.User(1)
		if err != nil || u.Disabled {
			return errSignIn
		}
		c.user = u
		return nil
	case c.set.AuthHeader != "":
		// Only the proxy itself may say who is there.
		vals := c.r.Header.Values(c.set.AuthHeader)
		if !c.viaProxy() || len(vals) != 1 {
			return failure{401, "this server is reached through its login page only"}
		}
		u, err := c.s.Store.UserByName(vals[0])
		if err != nil || u.Disabled {
			return failure{401, "there is no account for you here"}
		}
		c.user = u
		return nil
	}
	ck, err := c.r.Cookie(sessionCookie)
	if err != nil {
		return errSignIn
	}
	c.session, c.user, err = c.s.Store.Session(ck.Value, c.set)
	if errors.Is(err, store.ErrNotFound) {
		return errSignIn
	}
	return err
}

func (c *req) logout() error {
	if c.session.Key != "" {
		if err := c.s.Store.EndSession(c.session.Key, c.user.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
	}
	c.setSession("", -1)
	return c.done()
}

// hello is what the login page may know.
func (c *req) hello() error {
	login := "password"
	if c.s.NoAuth {
		login = "none"
	} else if c.set.AuthHeader != "" {
		login = "proxy"
	}
	return c.json(map[string]any{"login": login})
}

func (c *req) me() error {
	return c.json(map[string]any{
		"id": c.user.ID, "name": c.user.Name, "perm": c.user.Perm, "lockPassword": c.user.LockPassword,
		"passwordLogin": !c.s.NoAuth && c.set.AuthHeader == "",
		"minPassword":   c.set.MinPassword, "maxText": vfs.MaxText, "version": c.s.Version,
	})
}

func (c *req) password() error {
	var in struct{ Current, New string }
	if err := c.body(&in); err != nil {
		return err
	}
	if c.user.LockPassword || c.session.Key == "" {
		return access.ErrDenied
	}
	if err := c.confirm(in.Current); err != nil {
		return err
	}
	h, err := HashPassword(in.New, c.set.MinPassword)
	if err != nil {
		return err
	}
	c.user.Hash = h
	if err := c.s.Store.SaveUser(&c.user); err != nil { // ends every session
		return err
	}
	id, err := c.s.Store.NewSession(c.user.ID, c.addr(), c.r.UserAgent())
	if err != nil {
		return err
	}
	c.setSession(id, int(c.set.SessionMax/time.Second))
	return c.done()
}

// confirm asks for the password again before something sensitive, so that an
// open browser is not enough.
func (c *req) confirm(pw string) error {
	if c.session.Key == "" {
		return nil // no password login on this server
	}
	key := "c\x00" + c.user.Name
	if c.s.logins.blocked(key, accountLimit) {
		return errTooMany
	}
	if !c.s.checkPassword(c.user.Hash, pw) {
		c.s.logins.fail(key)
		return failure{403, "your current password is not right"}
	}
	c.s.logins.reset(key)
	return nil
}

func (c *req) sessions() error {
	who := c.user.ID
	if c.q("all") == "1" {
		if !c.user.Perm.Admin {
			return access.ErrDenied
		}
		who = 0
	}
	list, err := c.s.Store.Sessions(who, c.set)
	if err != nil {
		return err
	}
	names, err := c.names()
	if err != nil {
		return err
	}
	out := []map[string]any{}
	for _, v := range list {
		out = append(out, map[string]any{
			"id": v.Key, "user": names[v.UserID], "created": v.Created, "seen": v.Seen, "addr": v.Addr, "agent": v.Agent, "current": v.Key == c.session.Key,
		})
	}
	return c.json(out)
}

func (c *req) names() (map[uint64]string, error) {
	us, err := c.s.Store.Users()
	m := map[uint64]string{}
	for _, u := range us {
		m[u.ID] = u.Name
	}
	return m, err
}

func (c *req) endSession() error {
	who := c.user.ID
	if c.user.Perm.Admin {
		who = 0
	}
	if err := c.s.Store.EndSession(c.r.PathValue("id"), who); err != nil {
		return err
	}
	return c.done()
}

// --- users and settings, for admins ---

type userOut struct {
	ID           uint64        `json:"id"`
	Name         string        `json:"name"`
	Scope        string        `json:"scope"`
	Perm         access.Perm   `json:"perm"`
	Rules        []access.Rule `json:"rules"`
	HideDotfiles bool          `json:"hideDotfiles"`
	LockPassword bool          `json:"lockPassword"`
	Disabled     bool          `json:"disabled"`
	Note         string        `json:"note,omitempty"`
}

func show(u store.User) userOut {
	if u.Rules == nil {
		u.Rules = []access.Rule{}
	}
	return userOut{u.ID, u.Name, u.Scope, u.Perm, u.Rules, u.HideDotfiles, u.LockPassword, u.Disabled, u.Note}
}

func (c *req) users() error {
	us, err := c.s.Store.Users()
	if err != nil {
		return err
	}
	out := []userOut{}
	for _, u := range us {
		out = append(out, show(u))
	}
	return c.json(out)
}

type userIn struct {
	Name            string        `json:"name"`
	Scope           string        `json:"scope"`
	Perm            access.Perm   `json:"perm"`
	Rules           []access.Rule `json:"rules"`
	HideDotfiles    bool          `json:"hideDotfiles"`
	LockPassword    bool          `json:"lockPassword"`
	Disabled        bool          `json:"disabled"`
	Password        string        `json:"password"`
	CurrentPassword string        `json:"currentPassword"`
}

func checkRules(rs []access.Rule) error {
	for _, r := range rs {
		if err := r.Validate(); err != nil {
			return bad("rule %q: %v", r.Path, err)
		}
		if !r.Regex && r.Path != "" && !strings.HasPrefix(r.Path, "/") {
			return bad("rule %q must start with /", r.Path)
		}
	}
	return nil
}

func (c *req) apply(u *store.User) error {
	var in userIn
	if err := c.body(&in); err != nil {
		return err
	}
	if err := c.confirm(in.CurrentPassword); err != nil {
		return err
	}
	if in.Name = strings.TrimSpace(in.Name); in.Name == "" {
		return bad("the user needs a name")
	}
	if in.Perm.Share && !in.Perm.Download {
		return bad("sharing also needs the download permission")
	}
	if err := checkRules(in.Rules); err != nil {
		return err
	}
	if in.Scope == "" {
		return bad("choose a folder; / is the whole served folder")
	}
	scope, err := vfs.Clean(in.Scope)
	if err != nil {
		return err
	}
	if in.Password != "" {
		if u.Hash, err = HashPassword(in.Password, c.set.MinPassword); err != nil {
			return err
		}
	} else if u.ID == 0 {
		return bad("the new user needs a password")
	}
	if !in.Disabled {
		u.Note = ""
	}
	u.Name, u.Scope, u.Perm, u.Rules, u.HideDotfiles, u.LockPassword, u.Disabled = in.Name, scope, in.Perm, in.Rules, in.HideDotfiles, in.LockPassword, in.Disabled
	probe := *u
	probe.Disabled = false
	f, err := c.s.openFS(probe, c.set)
	if err != nil {
		return bad("the folder %s does not exist or cannot be opened", scope)
	}
	f.Close()
	return c.s.Store.SaveUser(u)
}

func (c *req) addUser() error {
	var u store.User
	if err := c.apply(&u); err != nil {
		return err
	}
	return writeJSON(c.w, 201, show(u))
}

func (c *req) target() (store.User, error) {
	us, err := c.s.Store.Users()
	if err != nil {
		return store.User{}, err
	}
	for _, u := range us {
		if formatID(u.ID) == c.r.PathValue("id") {
			return u, nil
		}
	}
	return store.User{}, store.ErrNotFound
}

func (c *req) changeUser() error {
	u, err := c.target()
	if err != nil {
		return err
	}
	if err := c.apply(&u); err != nil {
		return err
	}
	return c.json(show(u))
}

func (c *req) deleteUser() error {
	u, err := c.target()
	if err != nil {
		return err
	}
	var in struct{ CurrentPassword string }
	if err := c.body(&in); err != nil {
		return err
	}
	if err := c.confirm(in.CurrentPassword); err != nil {
		return err
	}
	if u.ID == c.user.ID {
		return failure{409, "you cannot delete your own account"}
	}
	if err := c.s.Store.DeleteUser(u.ID); err != nil {
		return err
	}
	return c.done()
}

func (c *req) settings() error {
	rs := c.set.Rules
	if rs == nil {
		rs = []access.Rule{}
	}
	return c.json(map[string]any{"rules": rs})
}

func (c *req) saveSettings() error {
	var in struct {
		Rules           []access.Rule `json:"rules"`
		CurrentPassword string        `json:"currentPassword"`
	}
	if err := c.body(&in); err != nil {
		return err
	}
	if err := c.confirm(in.CurrentPassword); err != nil {
		return err
	}
	if err := checkRules(in.Rules); err != nil {
		return err
	}
	c.set.Rules = in.Rules
	if err := c.s.Store.SaveSettings(c.set); err != nil {
		return err
	}
	return c.done()
}
