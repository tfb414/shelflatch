// Package store keeps Shelflatch's own state in one bbolt file.
package store

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"slices"
	"strings"
	"time"

	"go.etcd.io/bbolt"
	berrors "go.etcd.io/bbolt/errors"

	"github.com/tfb414/shelflatch/internal/access"
)

var (
	ErrNotFound  = errors.New("not found")
	ErrTaken     = errors.New("that user name is already taken")
	ErrLastAdmin = errors.New("this is the last working admin account")
	ErrInUse     = errors.New("the database is in use by another program")
	ErrFormat    = errors.New("this is not a Shelflatch database, or a newer version wrote it")
)

var (
	bMeta     = []byte("shelflatch")
	bUsers    = []byte("users")
	bNames    = []byte("names")
	bSessions = []byte("sessions")
	bShares   = []byte("shares")
	bUploads  = []byte("uploads")
	kFormat   = []byte("format")
	kSettings = []byte("settings")
)

const format = "1"

// User is one account.
type User struct {
	ID           uint64        `json:"id"`
	Name         string        `json:"name"`
	Hash         string        `json:"hash"` // bcrypt
	Scope        string        `json:"scope"`
	Perm         access.Perm   `json:"perm"`
	Rules        []access.Rule `json:"rules"`
	HideDotfiles bool          `json:"hideDotfiles"`
	LockPassword bool          `json:"lockPassword"`
	Disabled     bool          `json:"disabled"`
	Note         string        `json:"note,omitempty"` // why it is disabled
}

// Session is one signed-in browser. The ID the browser holds is not stored.
type Session struct {
	Key     string    `json:"-"` // SHA-256 of the ID; also names it in the interface
	UserID  uint64    `json:"user"`
	Created time.Time `json:"created"`
	Seen    time.Time `json:"seen"`
	Addr    string    `json:"addr"`
	Agent   string    `json:"agent"`
}

// Share is a public link.
type Share struct {
	ID      string    `json:"id"`
	Path    string    `json:"path"` // relative to the owner's scope
	Owner   uint64    `json:"owner"`
	Expires time.Time `json:"expires,omitzero"`
	Hash    string    `json:"hash,omitempty"` // bcrypt, if it has a password
	Created time.Time `json:"created,omitzero"`
}

// Expired reports whether the link has run out.
func (s Share) Expired(now time.Time) bool { return !s.Expires.IsZero() && !now.Before(s.Expires) }

// Upload is a file on its way in.
type Upload struct {
	ID        string    `json:"id"`
	User      uint64    `json:"user"`
	Scope     string    `json:"scope"`
	Path      string    `json:"path"`
	Part      string    `json:"part"`
	Size      int64     `json:"size"`
	Overwrite bool      `json:"overwrite"`
	Touched   time.Time `json:"touched"`
}

// Settings apply to everyone.
type Settings struct {
	Rules       []access.Rule `json:"rules"`
	MinPassword int           `json:"minPassword"`
	FileMode    fs.FileMode   `json:"fileMode"`
	DirMode     fs.FileMode   `json:"dirMode"`
	SessionIdle time.Duration `json:"sessionIdle"`
	SessionMax  time.Duration `json:"sessionMax"`
	Key         []byte        `json:"key"` // signs unlocked-share cookies
	AuthHeader  string        `json:"authHeader,omitempty"`
	// Server holds the old server settings, used when no flag says otherwise.
	Server map[string]string `json:"server,omitempty"`
}

// Defaults are the settings of a fresh install.
func Defaults() Settings {
	key := make([]byte, 32)
	rand.Read(key)
	return Settings{MinPassword: 12, FileMode: 0o640, DirMode: 0o750, SessionIdle: 24 * time.Hour, SessionMax: 30 * 24 * time.Hour, Key: key}
}

// Store is an open database.
type Store struct{ db *bbolt.DB }

// Open opens or creates the database.
func Open(path string) (*Store, error) {
	db, err := bbolt.Open(path, 0o600, &bbolt.Options{Timeout: time.Second})
	if errors.Is(err, berrors.ErrTimeout) {
		return nil, ErrInUse
	}
	if err != nil {
		return nil, err
	}
	err = db.Update(func(tx *bbolt.Tx) error {
		if m := tx.Bucket(bMeta); m != nil {
			if string(m.Get(kFormat)) != format {
				return ErrFormat
			}
		} else if k, _ := tx.Cursor().First(); k != nil {
			return ErrFormat
		}
		for _, b := range [][]byte{bMeta, bUsers, bNames, bSessions, bShares, bUploads} {
			if _, err := tx.CreateBucketIfNotExists(b); err != nil {
				return err
			}
		}
		m := tx.Bucket(bMeta)
		if m.Get(kSettings) == nil {
			if err := put(m, kSettings, Defaults()); err != nil {
				return err
			}
		}
		return m.Put(kFormat, []byte(format))
	})
	if err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func put(b *bbolt.Bucket, k []byte, v any) error {
	j, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return b.Put(k, j)
}

func idKey(id uint64) []byte { return binary.BigEndian.AppendUint64(nil, id) }

// Token returns a random, URL-safe secret of n bytes.
func Token(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// --- settings ---

func (s *Store) Settings() (out Settings, err error) {
	err = s.db.View(func(tx *bbolt.Tx) error {
		return json.Unmarshal(tx.Bucket(bMeta).Get(kSettings), &out)
	})
	return
}

func (s *Store) SaveSettings(v Settings) error {
	for _, r := range v.Rules {
		if err := r.Validate(); err != nil {
			return err
		}
	}
	return s.db.Update(func(tx *bbolt.Tx) error { return put(tx.Bucket(bMeta), kSettings, v) })
}

// --- users ---

func getUser(tx *bbolt.Tx, id uint64) (u User, err error) {
	v := tx.Bucket(bUsers).Get(idKey(id))
	if v == nil {
		return u, ErrNotFound
	}
	return u, json.Unmarshal(v, &u)
}

func (s *Store) User(id uint64) (u User, err error) {
	err = s.db.View(func(tx *bbolt.Tx) error { u, err = getUser(tx, id); return err })
	return
}

func (s *Store) UserByName(name string) (u User, err error) {
	err = s.db.View(func(tx *bbolt.Tx) error {
		if name == "" || len(name) > 1024 {
			return ErrNotFound
		}
		id := tx.Bucket(bNames).Get([]byte(name))
		if id == nil {
			return ErrNotFound
		}
		u, err = getUser(tx, binary.BigEndian.Uint64(id))
		return err
	})
	return
}

func allUsers(tx *bbolt.Tx) (out []User, err error) {
	err = tx.Bucket(bUsers).ForEach(func(_, v []byte) error {
		var u User
		if err := json.Unmarshal(v, &u); err != nil {
			return err
		}
		out = append(out, u)
		return nil
	})
	return
}

func (s *Store) Users() (out []User, err error) {
	err = s.db.View(func(tx *bbolt.Tx) error { out, err = allUsers(tx); return err })
	return
}

func usable(u User) bool { return u.Perm.Admin && !u.Disabled }

// SaveUser adds (ID 0) or changes a user. Any change ends the user's sessions.
func (s *Store) SaveUser(u *User) error {
	if u.Name == "" || len(u.Name) > 255 || strings.ContainsFunc(u.Name, func(r rune) bool { return r < ' ' }) {
		return errors.New("that user name is not valid")
	}
	for _, r := range u.Rules {
		if err := r.Validate(); err != nil {
			return err
		}
	}
	return s.db.Update(func(tx *bbolt.Tx) error {
		users, names := tx.Bucket(bUsers), tx.Bucket(bNames)
		if owner := names.Get([]byte(u.Name)); owner != nil && binary.BigEndian.Uint64(owner) != u.ID {
			return ErrTaken
		}
		if u.ID == 0 {
			id, err := users.NextSequence()
			if err != nil {
				return err
			}
			u.ID = id
		} else if old, err := getUser(tx, u.ID); err == nil {
			if err := names.Delete([]byte(old.Name)); err != nil {
				return err
			}
			if usable(old) && !usable(*u) {
				if err := otherAdmin(tx, u.ID); err != nil {
					return err
				}
			}
		} else if users.Sequence() < u.ID { // import keeps old IDs
			if err := users.SetSequence(u.ID); err != nil {
				return err
			}
		}
		if err := names.Put([]byte(u.Name), idKey(u.ID)); err != nil {
			return err
		}
		if err := put(users, idKey(u.ID), u); err != nil {
			return err
		}
		return endSessions(tx, u.ID, "")
	})
}

func otherAdmin(tx *bbolt.Tx, id uint64) error {
	all, err := allUsers(tx)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(all, func(o User) bool { return o.ID != id && usable(o) }) {
		return ErrLastAdmin
	}
	return nil
}

// DeleteUser removes a user with their sessions and links.
func (s *Store) DeleteUser(id uint64) error {
	return s.db.Update(func(tx *bbolt.Tx) error {
		u, err := getUser(tx, id)
		if err != nil {
			return err
		}
		if usable(u) {
			if err := otherAdmin(tx, id); err != nil {
				return err
			}
		}
		if err := tx.Bucket(bNames).Delete([]byte(u.Name)); err != nil {
			return err
		}
		if err := tx.Bucket(bUsers).Delete(idKey(id)); err != nil {
			return err
		}
		if err := prune(tx.Bucket(bShares), func(_ string, sh Share) bool { return sh.Owner == id }); err != nil {
			return err
		}
		return endSessions(tx, id, "")
	})
}

// prune deletes the records for which drop is true.
func prune[T any](b *bbolt.Bucket, drop func(key string, v T) bool) error {
	var gone [][]byte
	err := b.ForEach(func(k, v []byte) error {
		var x T
		if err := json.Unmarshal(v, &x); err != nil {
			return err
		}
		if drop(string(k), x) {
			gone = append(gone, slices.Clone(k))
		}
		return nil
	})
	for _, k := range gone {
		if err == nil {
			err = b.Delete(k)
		}
	}
	return err
}

// --- sessions ---

func sessionKey(id string) string {
	h := sha256.Sum256([]byte(id))
	return hex.EncodeToString(h[:])
}

// NewSession signs a user in and returns the ID for the browser to keep.
func (s *Store) NewSession(user uint64, addr, agent string) (string, error) {
	id, now := Token(32), time.Now().UTC()
	if len(agent) > 300 {
		agent = agent[:300]
	}
	agent = strings.ToValidUTF8(agent, "?")
	return id, s.db.Update(func(tx *bbolt.Tx) error {
		return put(tx.Bucket(bSessions), []byte(sessionKey(id)), Session{UserID: user, Created: now, Seen: now, Addr: addr, Agent: agent})
	})
}

func (v Session) live(set Settings, now time.Time) bool {
	return now.Sub(v.Seen) < set.SessionIdle && now.Sub(v.Created) < set.SessionMax
}

// Session returns the live session and its user, or ErrNotFound.
func (s *Store) Session(id string, set Settings) (v Session, u User, err error) {
	if len(id) != 43 {
		return v, u, ErrNotFound
	}
	key, now := sessionKey(id), time.Now().UTC()
	err = s.db.View(func(tx *bbolt.Tx) error {
		j := tx.Bucket(bSessions).Get([]byte(key))
		if j == nil {
			return ErrNotFound
		}
		if err := json.Unmarshal(j, &v); err != nil {
			return err
		}
		if !v.live(set, now) {
			return ErrNotFound
		}
		u, err = getUser(tx, v.UserID)
		return err
	})
	if err == nil && u.Disabled {
		err = ErrNotFound
	}
	v.Key = key
	if err == nil && now.Sub(v.Seen) > min(time.Minute, set.SessionIdle/4) {
		err = s.db.Update(func(tx *bbolt.Tx) error {
			b := tx.Bucket(bSessions)
			if b.Get([]byte(key)) == nil {
				return ErrNotFound // ended a moment ago
			}
			v.Seen = now
			return put(b, []byte(key), v)
		})
	}
	return
}

// Sessions lists live sessions, of one user or, with 0, of everyone.
func (s *Store) Sessions(user uint64, set Settings) (out []Session, err error) {
	now := time.Now()
	err = s.db.View(func(tx *bbolt.Tx) error {
		return tx.Bucket(bSessions).ForEach(func(k, j []byte) error {
			var v Session
			if err := json.Unmarshal(j, &v); err != nil {
				return err
			}
			v.Key = string(k)
			if (user == 0 || v.UserID == user) && v.live(set, now) {
				out = append(out, v)
			}
			return nil
		})
	})
	slices.SortFunc(out, func(a, b Session) int { return b.Seen.Compare(a.Seen) })
	return
}

// EndSession ends one session by key. With user not 0 it must be theirs.
func (s *Store) EndSession(key string, user uint64) error {
	return s.db.Update(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bSessions)
		j := b.Get([]byte(key))
		var v Session
		if j == nil || json.Unmarshal(j, &v) != nil || (user != 0 && v.UserID != user) {
			return ErrNotFound
		}
		return b.Delete([]byte(key))
	})
}

func endSessions(tx *bbolt.Tx, user uint64, except string) error {
	return prune(tx.Bucket(bSessions), func(k string, v Session) bool { return v.UserID == user && k != except })
}

// EndSessions ends all sessions of a user, except possibly one.
func (s *Store) EndSessions(user uint64, except string) error {
	return s.db.Update(func(tx *bbolt.Tx) error { return endSessions(tx, user, except) })
}

// --- shares ---

func (s *Store) Share(id string) (v Share, err error) {
	err = s.db.View(func(tx *bbolt.Tx) error {
		if id == "" || len(id) > 1024 {
			return ErrNotFound
		}
		j := tx.Bucket(bShares).Get([]byte(id))
		if j == nil {
			return ErrNotFound
		}
		return json.Unmarshal(j, &v)
	})
	if err == nil && v.Expired(time.Now()) {
		return Share{}, ErrNotFound
	}
	return
}

func (s *Store) SaveShare(v Share) error {
	return s.db.Update(func(tx *bbolt.Tx) error { return put(tx.Bucket(bShares), []byte(v.ID), v) })
}

// Shares lists links, of one user or, with 0, of everyone.
func (s *Store) Shares(user uint64) (out []Share, err error) {
	now := time.Now()
	err = s.db.View(func(tx *bbolt.Tx) error {
		return tx.Bucket(bShares).ForEach(func(_, j []byte) error {
			var v Share
			if err := json.Unmarshal(j, &v); err != nil {
				return err
			}
			if (user == 0 || v.Owner == user) && !v.Expired(now) {
				out = append(out, v)
			}
			return nil
		})
	})
	return
}

// DeleteShare removes a link. With user not 0 it must be theirs.
func (s *Store) DeleteShare(id string, user uint64) error {
	v, err := s.Share(id)
	if err != nil || (user != 0 && v.Owner != user) {
		return ErrNotFound
	}
	return s.db.Update(func(tx *bbolt.Tx) error { return tx.Bucket(bShares).Delete([]byte(id)) })
}

// DropShares removes links for which drop is true.
func (s *Store) DropShares(drop func(Share) bool) error {
	return s.db.Update(func(tx *bbolt.Tx) error {
		return prune(tx.Bucket(bShares), func(_ string, v Share) bool { return drop(v) })
	})
}

// --- uploads ---

func (s *Store) Upload(id string) (v Upload, err error) {
	err = s.db.View(func(tx *bbolt.Tx) error {
		if id == "" || len(id) > 100 {
			return ErrNotFound
		}
		j := tx.Bucket(bUploads).Get([]byte(id))
		if j == nil {
			return ErrNotFound
		}
		return json.Unmarshal(j, &v)
	})
	return
}

func (s *Store) SaveUpload(v Upload) error {
	v.Touched = time.Now().UTC()
	return s.db.Update(func(tx *bbolt.Tx) error { return put(tx.Bucket(bUploads), []byte(v.ID), v) })
}

func (s *Store) DeleteUpload(id string) error {
	return s.db.Update(func(tx *bbolt.Tx) error { return tx.Bucket(bUploads).Delete([]byte(id)) })
}

// Uploads lists every unfinished upload.
func (s *Store) Uploads() (out []Upload, err error) {
	err = s.db.View(func(tx *bbolt.Tx) error {
		return tx.Bucket(bUploads).ForEach(func(_, j []byte) error {
			var v Upload
			if err := json.Unmarshal(j, &v); err != nil {
				return err
			}
			out = append(out, v)
			return nil
		})
	})
	return
}

// Sweep removes expired sessions and links.
func (s *Store) Sweep(set Settings) error {
	now := time.Now()
	return s.db.Update(func(tx *bbolt.Tx) error {
		return errors.Join(
			prune(tx.Bucket(bSessions), func(_ string, v Session) bool { return !v.live(set, now) }),
			prune(tx.Bucket(bShares), func(_ string, v Share) bool { return v.Expired(now) }))
	})
}
