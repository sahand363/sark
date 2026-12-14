package tg

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sahand363/sark/internal/store"
)

func testBot(t *testing.T) *Bot {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return &Bot{st: st, pg: newPairGuard(), approvs: map[string][2]string{}, watching: map[int64]bool{}}
}

func TestCodeMatches(t *testing.T) {
	if !codeMatches("123456", "123456") {
		t.Error("same code should match")
	}
	for _, g := range []string{"", "12345", "1234567", "123457", " 123456"} {
		if codeMatches(g, "123456") {
			t.Errorf("%q should not match", g)
		}
	}
	if codeMatches("", "") {
		t.Error("empty code must never match")
	}
}

func TestCodeExpired(t *testing.T) {
	now := time.Now()
	if codeExpired(now.Add(-time.Minute).Unix(), now) {
		t.Error("fresh code reported expired")
	}
	if !codeExpired(now.Add(-11*time.Minute).Unix(), now) {
		t.Error("old code not expired")
	}
	if !codeExpired(0, now) {
		t.Error("code without timestamp must count as expired")
	}
}

func TestPairGuardPerUserLockout(t *testing.T) {
	g := newPairGuard()
	now := time.Now()
	for i := 0; i < pairMaxFails; i++ {
		if ok, _ := g.allowed(1, now); !ok {
			t.Fatalf("locked too early after %d fails", i)
		}
		g.fail(1, now)
	}
	if ok, _ := g.allowed(1, now); ok {
		t.Fatal("user should be locked out")
	}
	if ok, _ := g.allowed(2, now); !ok {
		t.Fatal("other users must not be locked by one user's failures")
	}
	if ok, _ := g.allowed(1, now.Add(pairLockout+time.Second)); !ok {
		t.Fatal("lockout should end")
	}
}

func TestPairGuardGlobalCap(t *testing.T) {
	g := newPairGuard()
	now := time.Now()
	rotated := false
	for i := 0; i < pairGlobalFails; i++ {
		rotated = g.fail(int64(100+i), now) // a different account each time
	}
	if !rotated {
		t.Fatal("global cap should ask for a new code")
	}
	if ok, _ := g.allowed(999, now); ok {
		t.Fatal("all pairing should pause after the global cap")
	}
	if ok, _ := g.allowed(999, now.Add(pairGlobalLock+time.Second)); !ok {
		t.Fatal("global pause should end")
	}
}

func TestTryPair(t *testing.T) {
	b := testBot(t)
	now := time.Now()
	if err := b.newPairCode(); err != nil {
		t.Fatal(err)
	}
	code, _ := b.pairCode()
	wrong := "000000"
	if code == wrong {
		wrong = "111111"
	}
	// wrong guesses until locked out; then even the right code is refused
	for i := 0; i < pairMaxFails; i++ {
		if _, ok := b.tryPair(42, wrong, now); ok {
			t.Fatal("wrong code paired")
		}
	}
	if msg, ok := b.tryPair(42, code, now); ok || !strings.Contains(msg, "Too many") {
		t.Fatalf("locked user paired or wrong message: %q", msg)
	}
	if b.owner() != 0 {
		t.Fatal("owner set while locked out")
	}
	// another account with the right code pairs
	if _, ok := b.tryPair(7, "/start "+code, now); !ok {
		t.Fatal("right code did not pair")
	}
	if b.owner() != 7 {
		t.Fatalf("owner = %d, want 7", b.owner())
	}
	if c, _ := b.pairCode(); c != "" {
		t.Fatal("code should be cleared after pairing")
	}
}

func TestTryPairExpired(t *testing.T) {
	b := testBot(t)
	_ = b.newPairCode()
	code, _ := b.pairCode()
	_ = b.st.SetKV(kPairAt, strconv.FormatInt(time.Now().Add(-11*time.Minute).Unix(), 10))
	if _, ok := b.tryPair(7, code, time.Now()); ok {
		t.Fatal("expired code paired")
	}
}

func TestAutoNeedsConfirmation(t *testing.T) {
	b := testBot(t)
	set, _ := b.st.GetSettings()
	set.ApprovalMode, set.RemoteApprovalMode = "safe", "all"
	if err := b.st.SaveSettings(set); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	mode := func() string { s, _ := b.st.GetSettings(); return s.ApprovalMode + "," + s.RemoteApprovalMode }

	if b.autoCommand("confirm", now); mode() != "safe,all" {
		t.Fatal("/auto confirm without a prior /auto must not disable approvals")
	}
	if msg := b.autoCommand("", now); mode() != "safe,all" || !strings.Contains(msg, "/auto confirm") {
		t.Fatalf("/auto alone changed modes or did not ask: %q", msg)
	}
	if b.autoCommand("confirm", now.Add(autoConfirmWindow+time.Second)); mode() != "safe,all" {
		t.Fatal("late confirmation accepted")
	}
	b.autoCommand("", now)
	if b.autoCommand("confirm", now.Add(time.Minute)); mode() != "autonomous,autonomous" {
		t.Fatalf("confirmed /auto did not disable approvals: %s", mode())
	}
	if b.autoCommand("", now.Add(2*time.Minute)); mode() != "safe,all" {
		t.Fatalf("/auto should turn approvals back on at once: %s", mode())
	}
}
