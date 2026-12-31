// Package importer reads a File Browser v2 database and turns it into
// Shelflatch users, links and settings. It never writes to the old file, and
// when something is unclear it gives less access, never more.
package importer

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"go.etcd.io/bbolt"
	berrors "go.etcd.io/bbolt/errors"
	"golang.org/x/crypto/bcrypt"

	"github.com/tfb414/shelflatch/internal/access"
	"github.com/tfb414/shelflatch/internal/store"
	"github.com/tfb414/shelflatch/internal/vfs"
)

var (
	ErrLocked = errors.New("the old database is in use: stop File Browser first")
	ErrNotOld = errors.New("this is not a File Browser v2 database")
)

// Raw is the old database as found: JSON records, not yet interpreted.
type Raw struct {
	Users, Links                [][]byte
	Settings, Server, Auth, Ver []byte
}

// Read loads the old database without changing it.
func Read(file string) (raw *Raw, err error) {
	// A damaged file can make bbolt panic or touch memory that is not there.
	defer debug.SetPanicOnFault(debug.SetPanicOnFault(true))
	defer func() {
		if r := recover(); r != nil {
			raw, err = nil, fmt.Errorf("the old database is damaged: %v", r)
		}
	}()
	if fi, err := os.Stat(file); err != nil {
		return nil, err
	} else if fi.IsDir() {
		return nil, fmt.Errorf("%s is a folder, not a database file", file)
	} else if fi.Size() == 0 {
		return nil, ErrNotOld // bbolt would try to write to it
	}
	db, err := bbolt.Open(file, 0o400, &bbolt.Options{ReadOnly: true, Timeout: time.Second})
	if errors.Is(err, berrors.ErrTimeout) {
		return nil, ErrLocked
	}
	if errors.Is(err, berrors.ErrInvalid) || errors.Is(err, berrors.ErrVersionMismatch) || errors.Is(err, berrors.ErrChecksum) {
		return nil, ErrNotOld
	}
	if err != nil {
		return nil, err
	}
	defer db.Close()
	raw = &Raw{}
	err = db.View(func(tx *bbolt.Tx) error {
		cfg := tx.Bucket([]byte("config"))
		if cfg == nil {
			return ErrNotOld
		}
		raw.Settings = slices.Clone(cfg.Get([]byte("settings")))
		raw.Server = slices.Clone(cfg.Get([]byte("server")))
		raw.Auth = slices.Clone(cfg.Get([]byte("auther")))
		raw.Ver = slices.Clone(cfg.Get([]byte("version")))
		for name, to := range map[string]*[][]byte{"User": &raw.Users, "Link": &raw.Links} {
			b := tx.Bucket([]byte(name))
			if b == nil {
				continue
			}
			if err := b.ForEach(func(k, v []byte) error {
				if v != nil && !strings.HasPrefix(string(k), "__storm") {
					*to = append(*to, slices.Clone(v))
				}
				return nil
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return raw, nil
}

type oldPerm struct{ Admin, Execute, Create, Rename, Modify, Delete, Share, Download bool }

type oldRule struct {
	Regex, Allow bool
	Path         string
	Regexp       *struct{ Raw string }
}

type oldUser struct {
	ID           uint64
	Username     string
	Password     string
	Scope        string
	Locale       string
	LockPassword bool
	HideDotfiles bool
	Perm         oldPerm
	Commands     []string
	Rules        []oldRule
}

type oldLink struct {
	Hash         string
	Path         string
	UserID       uint64
	Expire       int64
	PasswordHash string `json:"password_hash"`
	Token        string
}

type oldSettings struct {
	Signup                bool
	CreateUserDir         bool
	AuthMethod            string
	Commands              map[string][]string
	Branding              struct{ Name, Files, Theme, Color string }
	Rules                 []oldRule
	MinimumPasswordLength int
	FileMode, DirMode     uint32
}

// Server holds the old server settings that Shelflatch also has.
type Server struct {
	Root, BaseURL, Socket, TLSKey, TLSCert, Port, Address, TokenExpirationTime string
	EnableExec, FollowExternalSymlinks                                         bool
}

type oldAuth struct {
	Header    string
	Recaptcha *struct{ Secret string }
}

// Item is one line in the report.
type Item struct {
	What   string `json:"what"`
	Detail string `json:"detail"`
	// Flag is what allows starting anyway. Only set for decisions.
	Flag string `json:"flag,omitempty"`
}

// UserReport shows what one user has after the move.
type UserReport struct {
	Name         string   `json:"name"`
	Scope        string   `json:"scope"`
	Permissions  []string `json:"permissions"`
	Rules        []string `json:"rules"`
	HideDotfiles bool     `json:"hideDotfiles"`
	LockPassword bool     `json:"lockPassword"`
	Links        int      `json:"links"`
	Disabled     bool     `json:"disabled"`
	Notes        []string `json:"notes"`
}

// Report lists everything that was found. It holds no hashes, link addresses,
// tokens or keys.
type Report struct {
	Users       []UserReport `json:"users"`
	GlobalRules []string     `json:"globalRules"`
	Links       struct {
		Working      int `json:"working"`
		WithPassword int `json:"withPassword"`
		Expired      int `json:"expired"`
		Blocked      int `json:"blocked"` // the owner may not share, now as before
		Dead         int `json:"dead"`
	} `json:"links"`
	Login      string `json:"login"`
	Decisions  []Item `json:"decisions"`
	NotCarried []Item `json:"notCarriedOver"`
}

// Flags that settle a decision.
const (
	FlagLoss    = "--accept-loss"
	FlagNoAuth  = "--insecure-no-auth"
	FlagProxies = "--trusted-proxy"
)

// Plan is the converted database, not yet stored.
type Plan struct {
	Users    []store.User
	Shares   []store.Share
	Settings store.Settings
	Report   Report
}

// ServerSettings reads the old server record.
func (r *Raw) ServerSettings() (s Server, err error) {
	if len(r.Server) > 0 {
		if err = json.Unmarshal(r.Server, &s); err != nil {
			err = fmt.Errorf("the old server settings cannot be read: %w", err)
		}
	}
	return
}

// Options returns the settings that were set, by the name of their flag.
func (s Server) Options() map[string]string {
	m := map[string]string{"root": s.Root, "baseURL": s.BaseURL, "socket": s.Socket, "key": s.TLSKey, "cert": s.TLSCert, "port": s.Port, "address": s.Address}
	for k, v := range m {
		if v == "" && k != "address" { // no address meant every address
			delete(m, k)
		}
	}
	return m
}

func rules(in []oldRule) ([]access.Rule, error) {
	out := make([]access.Rule, 0, len(in))
	for _, r := range in {
		n := access.Rule{Allow: r.Allow, Regex: r.Regex, Path: r.Path}
		if r.Regex {
			if r.Regexp == nil {
				return nil, errors.New("a regular expression rule has no expression")
			}
			n.Path = r.Regexp.Raw
		}
		if err := n.Validate(); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, nil
}

// shut replaces the rules of a user whose record is unclear. If an admin
// switches the account on again without looking, it still opens nothing.
var shut = []access.Rule{{Path: "/"}}

func describe(r access.Rule) string {
	s := "deny "
	if r.Allow {
		s = "allow "
	}
	switch {
	case r.Regex:
		return s + "regex " + r.Path
	case r.Path == "":
		return s + "everything"
	case !strings.HasPrefix(r.Path, "/"):
		return s + r.Path + " (has no effect, as before: it does not start with /)"
	}
	return s + r.Path
}

func describeAll(rs []access.Rule) []string {
	out := []string{}
	for _, r := range rs {
		out = append(out, describe(r))
	}
	return out
}

func permNames(p access.Perm) []string {
	out := []string{}
	for _, x := range []struct {
		on   bool
		name string
	}{{p.Admin, "admin"}, {p.Create, "create"}, {p.Rename, "rename"}, {p.Modify, "modify"}, {p.Delete, "delete"}, {p.Share, "share"}, {p.Download, "download"}} {
		if x.on {
			out = append(out, x.name)
		}
	}
	return out
}

func hasDotDot(p string) bool {
	return slices.Contains(strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }), "..")
}

// Convert interprets the old records. root is the served folder; if it is not
// empty, users' folders are looked up in it. An error means nothing can be
// imported safely.
func Convert(raw *Raw, root string, now time.Time) (*Plan, error) {
	p := &Plan{Settings: store.Defaults()}
	rep := &p.Report
	rep.Users, rep.Decisions, rep.NotCarried = []UserReport{}, []Item{}, []Item{}
	decide := func(flag, what, detail string) { rep.Decisions = append(rep.Decisions, Item{what, detail, flag}) }
	drop := func(what, format string, a ...any) {
		rep.NotCarried = append(rep.NotCarried, Item{What: what, Detail: fmt.Sprintf(format, a...)})
	}

	if string(raw.Ver) != "2" {
		return nil, fmt.Errorf("unknown database version %.20q: only version 2 can be imported", raw.Ver)
	}
	if len(raw.Settings) == 0 {
		return nil, errors.New("the old settings are missing")
	}
	var set oldSettings
	if err := json.Unmarshal(raw.Settings, &set); err != nil {
		return nil, fmt.Errorf("the old settings cannot be read: %w", err)
	}
	srv, err := raw.ServerSettings()
	if err != nil {
		return nil, err
	}
	var auth oldAuth
	if len(raw.Auth) > 0 {
		if err := json.Unmarshal(raw.Auth, &auth); err != nil {
			return nil, fmt.Errorf("the old login settings cannot be read: %w", err)
		}
	}
	if p.Settings.Rules, err = rules(set.Rules); err != nil {
		return nil, fmt.Errorf("a global rule cannot be evaluated: %w", err)
	}
	rep.GlobalRules = describeAll(p.Settings.Rules)
	if set.MinimumPasswordLength > 0 && set.MinimumPasswordLength <= 72 {
		p.Settings.MinPassword = set.MinimumPasswordLength
	}
	if set.FileMode != 0 {
		p.Settings.FileMode = fs.FileMode(set.FileMode) & 0o777
	}
	if set.DirMode != 0 {
		p.Settings.DirMode = fs.FileMode(set.DirMode) & 0o777
	}
	p.Settings.SessionIdle = 2 * time.Hour // the old default
	if d, err := time.ParseDuration(srv.TokenExpirationTime); err == nil && d >= time.Minute {
		p.Settings.SessionIdle = d
	}
	p.Settings.SessionMax = max(p.Settings.SessionMax, p.Settings.SessionIdle)

	rep.Login = "password"
	switch set.AuthMethod {
	case "json":
	case "noauth":
		rep.Login = "none"
		decide(FlagNoAuth, "No login", "The old server let everyone in without a password. Shelflatch does so only if you ask for it.")
	case "proxy":
		if auth.Header == "" {
			return nil, errors.New("proxy login is on but names no header")
		}
		rep.Login = "proxy header " + auth.Header
		p.Settings.AuthHeader = auth.Header
		decide(FlagProxies, "Proxy login", "The old server trusted the header "+auth.Header+" from anyone. Shelflatch needs the address of your proxy, for example "+FlagProxies+" 172.18.0.0/16, and trusts nobody else.")
	case "hook":
		decide(FlagLoss, "Login by script", "Shelflatch never runs commands. Users would log in with the password stored in the old database.")
	default:
		return nil, fmt.Errorf("unknown login method %.40q", set.AuthMethod)
	}
	if auth.Recaptcha != nil && auth.Recaptcha.Secret != "" {
		drop("reCAPTCHA", "Not available. Failed logins are limited per account and per address instead.")
	}
	if srv.FollowExternalSymlinks {
		decide(FlagLoss, "Links to outside", "The old server followed symbolic links that lead out of a user's folder. Those links stop working. Mount the folders inside instead.")
	}
	if set.Signup {
		drop("Sign-up", "New visitors can no longer create accounts. An admin adds users.")
	}
	if set.CreateUserDir {
		drop("Automatic home folders", "Folders for new users are not created automatically.")
	}
	hooks := 0
	for _, c := range set.Commands {
		hooks += len(c)
	}
	if srv.EnableExec || hooks > 0 {
		drop("Commands", "Shelflatch never runs commands. %d event hooks and the command box are gone.", hooks)
	}
	if b := set.Branding; b.Name != "" || b.Files != "" || b.Theme != "" || b.Color != "" {
		drop("Branding", "Custom name, colours and style files are not used.")
	}

	p.Settings.Server = srv.Options()

	names, ids := map[string]bool{}, map[uint64]int{}
	locales := 0
	for i, j := range raw.Users {
		var o oldUser
		if err := json.Unmarshal(j, &o); err != nil {
			return nil, fmt.Errorf("user record %d cannot be read: %w", i+1, err)
		}
		if o.Username == "" || o.ID == 0 {
			return nil, fmt.Errorf("user record %d has no name or number", i+1)
		}
		if _, dup := ids[o.ID]; dup || names[o.Username] {
			return nil, fmt.Errorf("two users share the name or number of %q", o.Username)
		}
		names[o.Username] = true
		if o.Locale != "" && o.Locale != "en" {
			locales++
		}
		u := store.User{
			ID: o.ID, Name: o.Username, Hash: o.Password, Scope: path.Clean("/" + o.Scope),
			Perm:         access.Perm{Admin: o.Perm.Admin, Create: o.Perm.Create, Rename: o.Perm.Rename, Modify: o.Perm.Modify, Delete: o.Perm.Delete, Share: o.Perm.Share, Download: o.Perm.Download},
			HideDotfiles: o.HideDotfiles, LockPassword: o.LockPassword,
		}
		r := UserReport{Name: u.Name, HideDotfiles: u.HideDotfiles, LockPassword: u.LockPassword, Notes: []string{}}
		disable := func(why string) {
			u.Disabled = true
			if u.Note == "" {
				u.Note = why
			}
			r.Notes = append(r.Notes, why)
		}
		if u.Rules, err = rules(o.Rules); err != nil {
			disable("switched off: a rule cannot be evaluated: " + err.Error())
			u.Rules = shut
		}
		if hasDotDot(o.Scope) || strings.ContainsFunc(o.Scope, func(r rune) bool { return r < ' ' }) {
			disable("switched off: the folder " + fmt.Sprintf("%q", o.Scope) + " is not a plain path")
			u.Scope, u.Rules = "/", shut
		} else if root != "" {
			if fi, err := os.Stat(vfs.ScopeDir(root, u.Scope)); err != nil || !fi.IsDir() {
				r.Notes = append(r.Notes, "folder not found below the served folder; the user will see an error until it exists")
			}
		}
		if _, err := bcrypt.Cost([]byte(o.Password)); err != nil {
			disable("switched off: the stored password cannot be used")
		}
		if o.Scope == "" {
			r.Notes = append(r.Notes, "had an empty folder setting, which already meant the whole served folder")
		}
		r.Scope, r.Permissions, r.Rules, r.Disabled = u.Scope, permNames(u.Perm), describeAll(u.Rules), u.Disabled
		if u.Disabled {
			decide(FlagLoss, "User "+u.Name, u.Note)
		}
		ids[u.ID] = len(p.Users)
		p.Users = append(p.Users, u)
		rep.Users = append(rep.Users, r)
	}
	if len(p.Users) == 0 {
		return nil, errors.New("the old database has no users")
	}
	if !slices.ContainsFunc(p.Users, func(u store.User) bool { return u.Perm.Admin && !u.Disabled }) {
		decide(FlagLoss, "No admin", "No working admin account would remain. Add one afterwards with: shelflatch user add NAME --admin")
	}
	if set.AuthMethod == "noauth" {
		if _, ok := ids[1]; !ok {
			return nil, errors.New("the old server ran without login as user number 1, but there is no such user")
		}
	}

	tokens := 0
	for i, j := range raw.Links {
		var o oldLink
		if err := json.Unmarshal(j, &o); err != nil {
			return nil, fmt.Errorf("share record %d cannot be read: %w", i+1, err)
		}
		owner, known := ids[o.UserID]
		bad := !known || o.Hash == "" || strings.Contains(o.Hash, "/") || hasDotDot(o.Path) || strings.ContainsRune(o.Path, 0) || o.Expire < 0
		if o.PasswordHash != "" {
			if _, err := bcrypt.Cost([]byte(o.PasswordHash)); err != nil {
				bad = true
			}
		} else if o.Token != "" {
			bad = true // has a password that got lost; do not open it up
		}
		if bad {
			rep.Links.Dead++
			continue
		}
		s := store.Share{ID: o.Hash, Path: path.Clean("/" + o.Path), Owner: o.UserID, Hash: o.PasswordHash}
		if o.Expire > 0 {
			s.Expires = time.Unix(o.Expire, 0).UTC()
		}
		if s.Expired(now) {
			rep.Links.Expired++
			continue
		}
		p.Shares = append(p.Shares, s)
		if u := p.Users[owner]; u.Disabled || !u.Perm.Can(access.Share) {
			rep.Links.Blocked++
			continue
		}
		rep.Links.Working++
		rep.Users[owner].Links++
		if s.Hash != "" {
			rep.Links.WithPassword++
			tokens++
		}
	}
	if tokens > 0 {
		drop("Password bypass in share links", "%d password-protected links also had a direct address with a built-in token. That address no longer skips the password. The normal link and its password still work.", tokens)
	}
	if rep.Links.Dead > 0 {
		drop("Dead share links", "%d links have no owner or a damaged record. They are left out.", rep.Links.Dead)
	}
	if locales > 0 {
		drop("Languages", "The interface is English only. %d users had another language.", locales)
	}
	return p, nil
}

// Settled reports the decisions not covered by the given flags.
func (r *Report) Settled(flags ...string) (open []Item) {
	for _, d := range r.Decisions {
		if !slices.Contains(flags, d.Flag) {
			open = append(open, d)
		}
	}
	return
}

// Write stores a plan in a new database file. The file appears only when it is
// complete.
func (p *Plan) Write(file string) error {
	if _, err := os.Lstat(file); err == nil {
		return fmt.Errorf("%s already exists", file)
	}
	tmp := file + ".importing"
	os.Remove(tmp)
	err := func() error {
		s, err := store.Open(tmp)
		if err != nil {
			return err
		}
		defer s.Close()
		if err := s.SaveSettings(p.Settings); err != nil {
			return err
		}
		for i := range p.Users {
			u := p.Users[i]
			if err := s.SaveUser(&u); err != nil {
				return fmt.Errorf("user %s: %w", u.Name, err)
			}
		}
		for _, sh := range p.Shares {
			if err := s.SaveShare(sh); err != nil {
				return err
			}
		}
		return nil
	}()
	if err == nil {
		err = os.Rename(tmp, file)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}
