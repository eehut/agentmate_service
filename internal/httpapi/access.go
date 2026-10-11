package httpapi

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"agentmate/internal/securestore"
)

const panelCookie = "agentmate_panel"
const passwordIterations = 600000
const sessionLifetime = 24 * time.Hour

type panelCredential struct {
	Salt string `json:"salt"`
	Hash string `json:"hash"`
}

// PanelAccess persists only a salted password hash. Login sessions stay in memory.
type PanelAccess struct {
	mu         sync.Mutex
	path       string
	credential panelCredential
	sessions   map[[32]byte]time.Time
	attempts   float64
	refilled   time.Time
	now        func() time.Time
}

func LoadPanelAccess(path string) (*PanelAccess, error) {
	a := &PanelAccess{path: path, sessions: make(map[[32]byte]time.Time), attempts: 5, refilled: time.Now(), now: time.Now}
	if err := securestore.Read(path, &a.credential); err != nil {
		if os.IsNotExist(err) {
			return a, nil
		}
		return nil, fmt.Errorf("load panel password: %w", err)
	}
	salt, err := hex.DecodeString(a.credential.Salt)
	hash, hashErr := hex.DecodeString(a.credential.Hash)
	if err != nil || hashErr != nil || len(salt) != 32 || len(hash) != 32 {
		return nil, errors.New("invalid panel password configuration")
	}
	return a, nil
}

func (a *PanelAccess) HasPassword() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.credential.Hash != ""
}

func (a *PanelAccess) authenticated(r *http.Request) bool {
	cookie, err := r.Cookie(panelCookie)
	if err != nil || len(cookie.Value) != 64 {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	key := sha256.Sum256([]byte(cookie.Value))
	expires, ok := a.sessions[key]
	if !ok || !a.now().Before(expires) {
		delete(a.sessions, key)
		return false
	}
	return true
}

func sameOrigin(r *http.Request) bool {
	origin, err := url.Parse(r.Header.Get("Origin"))
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return err == nil && origin.Scheme == scheme && origin.User == nil && origin.Path == "" && origin.RawQuery == "" && origin.Fragment == "" && strings.EqualFold(origin.Host, r.Host)
}

func (s *Server) requireWrite(w http.ResponseWriter, r *http.Request) bool {
	if s.access == nil {
		return requireLocal(w, r)
	}
	if !s.access.authenticated(r) {
		http.Error(w, "login required", 401)
		return false
	}
	if !sameOrigin(r) {
		http.Error(w, "same-origin request required", 403)
		return false
	}
	return true
}

func (s *Server) protectPanel(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
		public := r.URL.Path == "/" || strings.HasPrefix(r.URL.Path, "/images/") || r.URL.Path == "/healthz" || r.URL.Path == "/v1/auth" || strings.HasPrefix(r.URL.Path, "/v1/auth/") || r.URL.Path == "/v1/events" || r.URL.Path == "/v1/context-usage"
		if !public && !s.access.authenticated(r) {
			http.Error(w, "login required", 401)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Existing explicit HTTP hook endpoints remain available to local non-browser clients.
func (s *Server) panelHook(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.access != nil && (!localConnection(r) || r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Site") != "") {
			http.Error(w, "local hook client required", 403)
			return
		}
		next(w, r)
	}
}

func (s *Server) authStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]bool{"password_set": s.access.HasPassword(), "authenticated": s.access.authenticated(r), "can_setup": localConnection(r)})
}

// allowAttemptLocked bounds password derivation and online guessing across clients.
func (a *PanelAccess) allowAttemptLocked() bool {
	now := a.now()
	a.attempts = min(5, a.attempts+now.Sub(a.refilled).Seconds()/3)
	a.refilled = now
	if a.attempts < 1 {
		return false
	}
	a.attempts--
	return true
}

func (a *PanelAccess) matchesLocked(password string) bool {
	salt, _ := hex.DecodeString(a.credential.Salt)
	expected, _ := hex.DecodeString(a.credential.Hash)
	hash, err := pbkdf2.Key(sha256.New, password, salt, passwordIterations, 32)
	return err == nil && subtle.ConstantTimeCompare(hash, expected) == 1
}

func (s *Server) authAction(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		http.Error(w, "same-origin request required", 403)
		return
	}
	action := r.PathValue("action")
	if action != "setup" && action != "login" && action != "logout" && action != "password" {
		http.NotFound(w, r)
		return
	}
	if action == "setup" && !localConnection(r) {
		http.Error(w, "set the first password from localhost", 403)
		return
	}
	if (action == "password" || action == "logout") && !s.requireWrite(w, r) {
		return
	}
	var input *struct {
		Password        string `json:"password"`
		CurrentPassword string `json:"current_password"`
	}
	if err := decodeDeviceJSON(w, r, &input); err != nil {
		return
	}
	if input == nil {
		http.Error(w, "JSON object required", 400)
		return
	}
	a := s.access
	a.mu.Lock()
	defer a.mu.Unlock()
	if action == "logout" {
		if cookie, err := r.Cookie(panelCookie); err == nil {
			delete(a.sessions, sha256.Sum256([]byte(cookie.Value)))
		}
		http.SetCookie(w, &http.Cookie{Name: panelCookie, Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: r.TLS != nil})
		writeJSON(w, 200, map[string]bool{"authenticated": false})
		return
	}
	if action == "setup" && a.credential.Hash != "" {
		http.Error(w, "password already set", 409)
		return
	}
	if action != "setup" {
		if !a.allowAttemptLocked() {
			w.Header().Set("Retry-After", "3")
			http.Error(w, "too many login attempts; try again shortly", 429)
			return
		}
		password := input.Password
		if action == "password" {
			password = input.CurrentPassword
		}
		if a.credential.Hash == "" || !a.matchesLocked(password) {
			http.Error(w, "incorrect password", 401)
			return
		}
	}
	if action == "setup" || action == "password" {
		if utf8.RuneCountInString(input.Password) < 8 || utf8.RuneCountInString(input.Password) > 64 {
			http.Error(w, "password must contain 8 to 64 characters", 400)
			return
		}
		salt := make([]byte, 32)
		if _, err := rand.Read(salt); err != nil {
			http.Error(w, "could not generate password salt", 500)
			return
		}
		hash, err := pbkdf2.Key(sha256.New, input.Password, salt, passwordIterations, 32)
		if err != nil {
			http.Error(w, "could not hash password", 500)
			return
		}
		credential := panelCredential{Salt: hex.EncodeToString(salt), Hash: hex.EncodeToString(hash)}
		if err := securestore.Write(a.path, credential); err != nil {
			s.logger.Warn("panel password save failed", "error", err)
			http.Error(w, "could not save password", 500)
			return
		}
		a.credential = credential
		clear(a.sessions)
		s.logger.Info("panel password configured")
	}
	token := make([]byte, 32)
	if _, err := rand.Read(token); err != nil {
		http.Error(w, "could not create login session", 500)
		return
	}
	value := hex.EncodeToString(token)
	now := a.now()
	for key, expires := range a.sessions {
		if !now.Before(expires) {
			delete(a.sessions, key)
		}
	}
	if len(a.sessions) >= 64 {
		var oldest [32]byte
		var expiry time.Time
		for key, expires := range a.sessions {
			if expiry.IsZero() || expires.Before(expiry) {
				oldest, expiry = key, expires
			}
		}
		delete(a.sessions, oldest)
	}
	a.sessions[sha256.Sum256([]byte(value))] = now.Add(sessionLifetime)
	http.SetCookie(w, &http.Cookie{Name: panelCookie, Value: value, Path: "/", MaxAge: int(sessionLifetime.Seconds()), HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: r.TLS != nil})
	writeJSON(w, 200, map[string]bool{"authenticated": true})
}
