package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const (
	cookieName  = "ccr_s"
	tokenTTL    = 30 * 24 * time.Hour
	failWindow  = 15 * time.Minute
	maxFailIP   = 5
	maxFailAll  = 15
	lockoutTime = 15 * time.Minute
)

// hash de "senha-invalida" para gastar o mesmo tempo quando o usuário não existe.
var dummyHash, _ = bcrypt.GenerateFromPassword([]byte("senha-invalida-ccr"), 12)

type tokenInfo struct {
	Expires int64  `json:"expires"`
	Epoch   string `json:"epoch"`
	Created int64  `json:"created"`
	Agent   string `json:"agent"`
}

type Auth struct {
	mu       sync.Mutex
	tokens   map[string]tokenInfo // sha256(token) -> info
	fails    map[string][]time.Time
	allFails []time.Time
	locked   time.Time

	cfg      Config
	cfgMod   time.Time
	cfgError error
}

func tokensPath() string { return filepath.Join(stateDir(), "tokens.json") }

func newAuth() *Auth {
	a := &Auth{tokens: map[string]tokenInfo{}, fails: map[string][]time.Time{}}
	if b, err := os.ReadFile(tokensPath()); err == nil {
		_ = json.Unmarshal(b, &a.tokens)
	}
	return a
}

func (a *Auth) saveTokensLocked() {
	now := time.Now().Unix()
	for k, t := range a.tokens {
		if t.Expires < now {
			delete(a.tokens, k)
		}
	}
	b, _ := json.Marshal(a.tokens)
	tmp := tokensPath() + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, tokensPath())
	}
}

// config relida quando o arquivo muda (ccr passwd não exige reiniciar o hub).
func (a *Auth) configLocked() (Config, error) {
	st, err := os.Stat(configPath())
	if err != nil {
		return Config{}, err
	}
	if !st.ModTime().Equal(a.cfgMod) {
		a.cfg, a.cfgError = loadConfig()
		a.cfgMod = st.ModTime()
	}
	return a.cfg, a.cfgError
}

func (a *Auth) configured() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	c, err := a.configLocked()
	return err == nil && c.PasswordHash != ""
}

func hashToken(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}

func (a *Auth) check(r *http.Request) bool {
	ck, err := r.Cookie(cookieName)
	if err != nil || len(ck.Value) != 64 {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	cfg, err := a.configLocked()
	if err != nil || cfg.PasswordHash == "" {
		return false
	}
	t, ok := a.tokens[hashToken(ck.Value)]
	return ok && t.Expires > time.Now().Unix() && t.Epoch == cfg.TokenEpoch
}

func clientIP(r *http.Request) string {
	// Atrás do `tailscale serve` tudo chega de 127.0.0.1; o Tailscale manda o IP real.
	if ip := r.Header.Get("Tailscale-User-Login"); ip != "" {
		return "ts:" + ip
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func prune(ts []time.Time, now time.Time) []time.Time {
	out := ts[:0]
	for _, t := range ts {
		if now.Sub(t) < failWindow {
			out = append(out, t)
		}
	}
	return out
}

// login devolve (token, segundosDeBloqueio, ok).
func (a *Auth) login(r *http.Request, user, pass string) (string, int, bool) {
	ip := clientIP(r)
	now := time.Now()
	a.mu.Lock()
	if now.Before(a.locked) {
		wait := int(a.locked.Sub(now).Seconds()) + 1
		a.mu.Unlock()
		return "", wait, false
	}
	a.fails[ip] = prune(a.fails[ip], now)
	if len(a.fails[ip]) >= maxFailIP {
		wait := int(failWindow.Seconds()-now.Sub(a.fails[ip][0]).Seconds()) + 1
		a.mu.Unlock()
		return "", wait, false
	}
	cfg, err := a.configLocked()
	a.mu.Unlock()

	hash := dummyHash
	okUser := false
	if err == nil && cfg.PasswordHash != "" {
		hash = []byte(cfg.PasswordHash)
		okUser = subtle.ConstantTimeCompare([]byte(strings.TrimSpace(user)), []byte(cfg.Username)) == 1
	}
	okPass := bcrypt.CompareHashAndPassword(hash, []byte(pass)) == nil

	a.mu.Lock()
	defer a.mu.Unlock()
	if !(okUser && okPass) {
		a.fails[ip] = append(a.fails[ip], now)
		a.allFails = append(prune(a.allFails, now), now)
		if len(a.allFails) >= maxFailAll {
			a.locked = now.Add(lockoutTime)
		}
		return "", 0, false
	}
	delete(a.fails, ip)
	tok := randHex(32)
	a.tokens[hashToken(tok)] = tokenInfo{
		Expires: now.Add(tokenTTL).Unix(), Epoch: cfg.TokenEpoch,
		Created: now.Unix(), Agent: r.UserAgent(),
	}
	a.saveTokensLocked()
	return tok, 0, true
}

func (a *Auth) logout(r *http.Request) {
	ck, err := r.Cookie(cookieName)
	if err != nil {
		return
	}
	a.mu.Lock()
	delete(a.tokens, hashToken(ck.Value))
	a.saveTokensLocked()
	a.mu.Unlock()
}

func isHTTPS(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}
