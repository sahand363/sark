package browser

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/sahand363/sark/internal/store"
)

func TestReleaseIdle(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	m := &Manager{St: st, sess: map[int64]*Session{}, allowed: map[[2]int64]bool{}, stop: make(chan struct{})}
	var mu sync.Mutex
	var released []int64
	m.release = func(ctx context.Context, dev int64) error {
		mu.Lock()
		defer mu.Unlock()
		released = append(released, dev)
		return nil
	}
	busy := map[int64]bool{}
	m.Busy = func(chat int64) bool { return busy[chat] }
	got := func() []int64 { mu.Lock(); defer mu.Unlock(); r := released; released = nil; return r }

	now := time.Now()
	a, b := m.Session(1), m.Session(2)
	a.pcDev.Store(7)
	a.lastUse = now.Add(-3 * time.Minute)
	a.prepared["5"] = true
	b.pcDev.Store(7)
	b.lastUse = now.Add(-30 * time.Second) // another chat used the PC recently

	m.releaseIdle(now)
	if r := got(); len(r) != 0 {
		t.Fatalf("released while another chat used the PC recently: %v", r)
	}
	b.lastUse = now.Add(-5 * time.Minute)
	busy[2] = true // its task is still running (thinking)
	m.releaseIdle(now)
	if r := got(); len(r) != 0 {
		t.Fatalf("released mid-run: %v", r)
	}
	busy[2] = false
	b.mu.Lock() // a browser call in progress
	m.releaseIdle(now)
	b.mu.Unlock()
	if r := got(); len(r) != 0 {
		t.Fatalf("released during a browser call: %v", r)
	}
	m.releaseIdle(now)
	if r := got(); len(r) != 1 || r[0] != 7 {
		t.Fatalf("want release of device 7, got %v", r)
	}
	if a.pcDev.Load() != 0 || b.pcDev.Load() != 0 || a.prepared["5"] {
		t.Fatal("sessions not marked released / prepared not cleared")
	}
	m.releaseIdle(now)
	if r := got(); len(r) != 0 {
		t.Fatalf("released twice: %v", r)
	}

	// 0 = never
	zero := 0
	set, _ := st.GetSettings()
	set.Browser.Set = true
	set.Browser.ReleaseAfterMin = &zero
	if err := st.SaveSettings(set); err != nil {
		t.Fatal(err)
	}
	a.pcDev.Store(7)
	m.releaseIdle(now.Add(time.Hour))
	if r := got(); len(r) != 0 {
		t.Fatalf("released with release_after_min=0: %v", r)
	}
	// custom minutes
	five := 5
	set.Browser.ReleaseAfterMin = &five
	_ = st.SaveSettings(set)
	m.releaseIdle(now) // a idle 3 min < 5
	if r := got(); len(r) != 0 {
		t.Fatalf("released before 5 min: %v", r)
	}
	m.releaseIdle(now.Add(3 * time.Minute))
	if r := got(); len(r) != 1 {
		t.Fatalf("want release after 5 min, got %v", r)
	}
}
