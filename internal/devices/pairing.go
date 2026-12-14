package devices

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"math/big"
	"strings"
	"sync"
	"time"
)

// Pairing: the panel shows a one-time code; the device sends it once over the
// socket and gets its own long random token. Same limits as Telegram pairing.
const (
	CodeLen       = 8
	CodeTTL       = 10 * time.Minute
	maxFails      = 5                // wrong codes per IP before a lockout
	failLockout   = 15 * time.Minute // per IP
	globalFails   = 10               // wrong codes from everyone per window...
	globalWindow  = 15 * time.Minute
	globalLockout = time.Hour // ...pause all pairing this long and rotate the code
)

// codeAlphabet has no 0/O, 1/I/L: easy to read aloud and to type.
const codeAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"

// HashToken is what is stored for a device token.
func HashToken(tok string) string {
	h := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(h[:])
}

// NewToken returns a fresh 256-bit device token (hex).
func NewToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func newCode() string {
	b := make([]byte, CodeLen)
	for i := range b {
		v, _ := rand.Int(rand.Reader, big.NewInt(int64(len(codeAlphabet))))
		b[i] = codeAlphabet[v.Int64()]
	}
	return string(b)
}

// NormalizeCode upper-cases and drops spaces and dashes ("abcd-2345" works).
func NormalizeCode(s string) string {
	s = strings.ToUpper(s)
	return strings.Map(func(r rune) rune {
		if r == ' ' || r == '-' || r == '\t' {
			return -1
		}
		return r
	}, s)
}

type attempts struct {
	fails int
	until time.Time
}

// Pairing holds the single active code and the failure counters (memory only:
// a restart forgets the code, which is the safe direction).
type Pairing struct {
	mu        sync.Mutex
	code      string
	created   time.Time
	ips       map[string]*attempts
	global    []time.Time
	pausedTil time.Time
	now       func() time.Time
}

// NewPairing returns an empty pairing state.
func NewPairing() *Pairing {
	return &Pairing{ips: map[string]*attempts{}, now: time.Now}
}

// NewCode replaces the active code with a fresh one and returns it.
func (p *Pairing) NewCode() (string, time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.code, p.created = newCode(), p.now()
	return p.code, p.created.Add(CodeTTL)
}

// Active returns the current code and its expiry ("" when none or expired).
func (p *Pairing) Active() (string, time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.code == "" || p.now().Sub(p.created) > CodeTTL {
		return "", time.Time{}
	}
	return p.code, p.created.Add(CodeTTL)
}

// Cancel forgets the active code.
func (p *Pairing) Cancel() {
	p.mu.Lock()
	p.code = ""
	p.mu.Unlock()
}

// Try checks a code from ip. On success the code is used up. wait > 0 means
// the caller is locked out (or all pairing is paused) for that long.
func (p *Pairing) Try(ip, given string) (ok bool, wait time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	if now.Before(p.pausedTil) {
		return false, p.pausedTil.Sub(now)
	}
	a := p.ips[ip]
	if a != nil && now.Before(a.until) {
		return false, a.until.Sub(now)
	}
	given = NormalizeCode(given)
	valid := p.code != "" && now.Sub(p.created) <= CodeTTL && len(given) == len(p.code) &&
		subtle.ConstantTimeCompare([]byte(given), []byte(p.code)) == 1
	if valid {
		p.code = ""
		p.ips = map[string]*attempts{}
		p.global = nil
		return true, 0
	}
	if a == nil {
		a = &attempts{}
		p.ips[ip] = a
	}
	if !a.until.IsZero() && !now.Before(a.until) {
		a.fails, a.until = 0, time.Time{}
	}
	a.fails++
	if a.fails >= maxFails {
		a.until = now.Add(failLockout)
	}
	keep := p.global[:0]
	for _, t := range p.global {
		if now.Sub(t) < globalWindow {
			keep = append(keep, t)
		}
	}
	p.global = append(keep, now)
	if len(p.global) >= globalFails {
		p.pausedTil = now.Add(globalLockout)
		p.global = nil
		if p.code != "" { // guesses so far become useless
			p.code, p.created = newCode(), now
		}
	}
	return false, 0
}

// Paused reports how long all pairing is paused (0 when not).
func (p *Pairing) Paused() time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	if d := p.pausedTil.Sub(p.now()); d > 0 {
		return d
	}
	return 0
}
