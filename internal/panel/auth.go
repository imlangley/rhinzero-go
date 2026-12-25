package panel

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/store"
)

const (
	cookieName = "__Host-rhinzero"
	// plainCookie is used over http, where browsers refuse __Host- cookies.
	plainCookie = "rhinzero"
	// directLogin names the visitor when only the password identifies them.
	directLogin = "password"
	userHeader  = "Tailscale-User-Login"

	maxLoginFailures = 5
	loginWindow      = 15 * time.Minute
	// confirmWindow is how long a password entry covers irreversible actions.
	confirmWindow = 10 * time.Minute
	// touchEvery spares the database a write on every request.
	touchEvery = time.Minute

	keyIterations = 210_000
)

// auth holds only keys derived from the password, never the password itself.
type auth struct {
	db      *store.DB
	direct  bool // opened at a Tailscale IP, without Tailscale Serve
	allowed []string
	salt    []byte
	key     []byte // password check
	tag     string // binds sessions to this password
	ids     cipher.AEAD
	idKey   []byte

	mu       sync.Mutex
	failures []time.Time
}

func newAuth(env config.Env, db *store.DB) (*auth, error) {
	a := &auth{db: db, direct: tailscaleIP(env.PanelHost), allowed: env.PanelAllowedUsers, salt: []byte("rhinzero-panel-v1")}
	master, err := pbkdf2.Key(sha256.New, env.PanelPassword, a.salt, keyIterations, 32)
	if err != nil {
		return nil, fmt.Errorf("panel: derive key: %w", err)
	}
	a.key = master
	a.tag = hex.EncodeToString(mac(master, "session")[:16])
	a.idKey = mac(master, "id-nonce")
	block, err := aes.NewCipher(mac(master, "id"))
	if err != nil {
		return nil, fmt.Errorf("panel: id cipher: %w", err)
	}
	if a.ids, err = cipher.NewGCM(block); err != nil {
		return nil, fmt.Errorf("panel: id cipher: %w", err)
	}
	return a, nil
}

func mac(key []byte, msg string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(msg))
	return h.Sum(nil)
}

// seal turns a JID into the stable id used in addresses, so no phone number
// reaches the browser history.
func (a *auth) seal(jid string) string { return a.sealFor("id", jid) }

func (a *auth) open(id string) (string, bool) { return a.openFor("id", id) }

// sealFor binds the value to one purpose, so an id handed out for one thing
// never opens as another.
func (a *auth) sealFor(purpose, value string) string {
	if value == "" {
		return ""
	}
	nonce := mac(a.idKey, purpose+"\x00"+value)[:a.ids.NonceSize()]
	return base64.RawURLEncoding.EncodeToString(a.ids.Seal(nonce, nonce, []byte(value), []byte(purpose)))
}

func (a *auth) openFor(purpose, id string) (string, bool) {
	raw, err := base64.RawURLEncoding.DecodeString(id)
	if err != nil || len(raw) <= a.ids.NonceSize() {
		return "", false
	}
	n := a.ids.NonceSize()
	jid, err := a.ids.Open(nil, raw[:n], raw[n:], []byte(purpose))
	return string(jid), err == nil
}

// tailscaleIP reports whether host is an IPv4 address Tailscale hands out.
func tailscaleIP(host string) bool {
	ip, err := netip.ParseAddr(host)
	return err == nil && tailnet.Contains(ip)
}

var tailnet = netip.MustParsePrefix("100.64.0.0/10")

// allowedUser names the visitor. Tailscale Serve names the account; a direct
// visitor must come from the tailnet, and a sent header means nothing.
func (a *auth) allowedUser(r *http.Request) (string, bool) {
	if a.direct {
		from, err := netip.ParseAddrPort(r.RemoteAddr)
		return directLogin, err == nil && tailnet.Contains(from.Addr().Unmap())
	}
	values := r.Header.Values(userHeader)
	if len(values) != 1 {
		return "", false
	}
	login := strings.ToLower(strings.TrimSpace(values[0]))
	return login, login != "" && slices.Contains(a.allowed, login)
}

var (
	errTooManyLogins = errors.New("panel: too many failed logins")
	errWrongPassword = errors.New("panel: wrong password")
)

// check compares the password in constant time and counts failures.
func (a *auth) check(password string, now time.Time) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.failures = slices.DeleteFunc(a.failures, func(t time.Time) bool { return now.Sub(t) >= loginWindow })
	if len(a.failures) >= maxLoginFailures {
		return errTooManyLogins
	}
	got, err := pbkdf2.Key(sha256.New, password, a.salt, keyIterations, 32)
	if err != nil || subtle.ConstantTimeCompare(got, a.key) != 1 {
		a.failures = append(a.failures, now)
		return errWrongPassword
	}
	a.failures = nil
	return nil
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func newToken() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("panel: session token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func (a *auth) cookieName() string {
	if a.direct {
		return plainCookie
	}
	return cookieName
}

func (a *auth) sessionCookie(value string, maxAge int) *http.Cookie {
	return &http.Cookie{Name: a.cookieName(), Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: !a.direct, SameSite: http.SameSiteStrictMode}
}

func (a *auth) session(r *http.Request, login string, now time.Time) (store.PanelSession, error) {
	c, err := r.Cookie(a.cookieName())
	if err != nil || c.Value == "" {
		return store.PanelSession{}, store.ErrNotFound
	}
	sess, err := a.db.GetPanelSession(r.Context(), tokenHash(c.Value), a.tag, now)
	if err != nil {
		return sess, err
	}
	if sess.Login != login {
		return store.PanelSession{}, store.ErrNotFound
	}
	if now.UnixMilli()-sess.LastSeenAt > touchEvery.Milliseconds() {
		if err := a.db.TouchPanelSession(r.Context(), sess.TokenHash, now, false); err != nil {
			return sess, err
		}
	}
	return sess, nil
}

// deviceName names a browser for the session list without keeping its full
// user agent.
func deviceName(ua string) string {
	pick := func(pairs ...[2]string) string {
		for _, p := range pairs {
			if strings.Contains(ua, p[0]) {
				return p[1]
			}
		}
		return ""
	}
	browser := pick([2]string{"Edg", "Edge"}, [2]string{"Firefox", "Firefox"}, [2]string{"Chrome", "Chrome"}, [2]string{"Safari", "Safari"})
	system := pick([2]string{"Android", "Android"}, [2]string{"iPhone", "iPhone"}, [2]string{"iPad", "iPad"},
		[2]string{"Windows", "Windows"}, [2]string{"Mac OS", "Mac"}, [2]string{"Linux", "Linux"})
	switch {
	case browser != "" && system != "":
		return browser + " di " + system
	case browser+system != "":
		return browser + system
	}
	return "Perangkat lain"
}
