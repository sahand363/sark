package tg

import (
	"crypto/subtle"
	"sync"
	"time"
)

// Pairing protection: the 6-digit code expires, wrong guesses are limited per
// Telegram user and globally, and codes are compared in constant time.
const (
	pairCodeTTL     = 10 * time.Minute
	pairMaxFails    = 5                // wrong codes per Telegram user before a lockout
	pairLockout     = 15 * time.Minute // lockout after pairMaxFails, per user
	pairGlobalFails = 10               // wrong codes from everyone per window before all pairing pauses
	pairGlobalWin   = 15 * time.Minute
	pairGlobalLock  = time.Hour // how long all pairing pauses after pairGlobalFails
)

type pairAttempts struct {
	fails       int
	lockedUntil time.Time
}

// pairGuard counts failed pairing attempts in memory.
type pairGuard struct {
	mu           sync.Mutex
	users        map[int64]*pairAttempts
	globalFails  []time.Time
	globalLocked time.Time
}

func newPairGuard() *pairGuard { return &pairGuard{users: map[int64]*pairAttempts{}} }

// allowed reports whether user may try a code now; when not, it returns how long to wait.
func (g *pairGuard) allowed(user int64, now time.Time) (bool, time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if now.Before(g.globalLocked) {
		return false, g.globalLocked.Sub(now)
	}
	if a := g.users[user]; a != nil && now.Before(a.lockedUntil) {
		return false, a.lockedUntil.Sub(now)
	}
	return true, 0
}

// fail records a wrong code. It reports rotate=true when the global cap was
// reached, so the caller replaces the code (guesses so far become useless).
func (g *pairGuard) fail(user int64, now time.Time) (rotate bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	a := g.users[user]
	if a == nil {
		a = &pairAttempts{}
		g.users[user] = a
	}
	if !a.lockedUntil.IsZero() && !now.Before(a.lockedUntil) {
		a.fails, a.lockedUntil = 0, time.Time{} // lockout over: fresh budget
	}
	a.fails++
	if a.fails >= pairMaxFails {
		a.lockedUntil = now.Add(pairLockout)
	}
	keep := g.globalFails[:0]
	for _, t := range g.globalFails {
		if now.Sub(t) < pairGlobalWin {
			keep = append(keep, t)
		}
	}
	g.globalFails = append(keep, now)
	if len(g.globalFails) >= pairGlobalFails {
		g.globalLocked = now.Add(pairGlobalLock)
		g.globalFails = nil
		return true
	}
	return false
}

// reset forgets every counter (after a successful pairing).
func (g *pairGuard) reset() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.users = map[int64]*pairAttempts{}
	g.globalFails = nil
	g.globalLocked = time.Time{}
}

// codeMatches compares the pairing code in constant time.
func codeMatches(given, code string) bool {
	if code == "" || len(given) != len(code) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(given), []byte(code)) == 1
}

// codeExpired reports whether a code made at createdUnix is too old. A
// missing timestamp (codes from older versions) counts as expired.
func codeExpired(createdUnix int64, now time.Time) bool {
	if createdUnix <= 0 {
		return true
	}
	return now.Sub(time.Unix(createdUnix, 0)) > pairCodeTTL
}
