package panelauth

import (
	"sync"
	"testing"
	"time"
)

func fixedNow() time.Time {
	return time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
}

func TestSessionCreateGetDelete(t *testing.T) {
	store := NewSessionStore(4)
	now := fixedNow()
	token, expires, err := store.Create("cred-1", now, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if token == "" {
		t.Fatal("empty token")
	}
	if !expires.Equal(now.Add(time.Hour)) {
		t.Errorf("expires=%v", expires)
	}
	got, ok := store.Get(token, now.Add(time.Minute), 30*time.Minute)
	if !ok {
		t.Fatal("session should be valid")
	}
	if got.CredentialID != "cred-1" {
		t.Errorf("credential=%q", got.CredentialID)
	}
	store.Delete(token)
	if _, ok := store.Get(token, now.Add(2*time.Minute), 30*time.Minute); ok {
		t.Error("deleted session must not be valid")
	}
}

func TestSessionExpiryAndIdle(t *testing.T) {
	store := NewSessionStore(4)
	now := fixedNow()
	token, _, err := store.Create("cred", now, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := store.Get(token, now.Add(2*time.Hour), 0); ok {
		t.Error("absolute expired session must not be valid")
	}

	token2, _, err := store.Create("cred", now, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := store.Get(token2, now.Add(31*time.Minute), 30*time.Minute); ok {
		t.Error("idle expired session must not be valid")
	}
}

func TestSessionDeleteAllAndEviction(t *testing.T) {
	store := NewSessionStore(2)
	now := fixedNow()
	t1, _, _ := store.Create("c", now, time.Hour)
	t2, _, _ := store.Create("c", now.Add(time.Second), time.Hour)
	if store.Len() != 2 {
		t.Fatalf("len=%d", store.Len())
	}
	t3, _, _ := store.Create("c", now.Add(2*time.Second), time.Hour)
	if store.Len() != 2 {
		t.Fatalf("eviction failed, len=%d", store.Len())
	}
	if _, ok := store.Get(t1, now.Add(3*time.Second), 0); ok {
		t.Error("oldest session should have been evicted")
	}
	if _, ok := store.Get(t2, now.Add(3*time.Second), 0); !ok {
		t.Error("second session should survive")
	}
	if _, ok := store.Get(t3, now.Add(3*time.Second), 0); !ok {
		t.Error("newest session should survive")
	}
	store.DeleteAll()
	if store.Len() != 0 {
		t.Errorf("DeleteAll left %d sessions", store.Len())
	}
}

func TestSessionConcurrentAccess(t *testing.T) {
	store := NewSessionStore(32)
	now := fixedNow()
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			token, _, err := store.Create("cred", now, time.Hour)
			if err != nil {
				t.Errorf("create: %v", err)
				return
			}
			for j := 0; j < 20; j++ {
				store.Get(token, now.Add(time.Duration(j)*time.Second), time.Hour)
			}
			store.Delete(token)
		}()
	}
	wg.Wait()
}

func TestLimiterLocksAfterMaxFails(t *testing.T) {
	l := NewLimiter(3, 10*time.Minute)
	now := fixedNow()
	key := "192.0.2.44"
	for i := 0; i < 3; i++ {
		if ok, _ := l.Allow(key, now); !ok {
			t.Fatalf("attempt %d should be allowed", i)
		}
		l.Fail(key, now)
	}
	ok, retry := l.Allow(key, now)
	if ok {
		t.Fatal("should be locked")
	}
	if retry <= 0 || retry > 10*time.Minute {
		t.Errorf("retry=%v", retry)
	}
	// 锁定期间即使密码正确也不放行。
	if ok, _ := l.Allow(key, now.Add(9*time.Minute)); ok {
		t.Error("still locked")
	}
	if ok, _ := l.Allow(key, now.Add(11*time.Minute)); !ok {
		t.Error("lock should expire")
	}
}

func TestLimiterResetAndWindow(t *testing.T) {
	l := NewLimiter(2, 5*time.Minute)
	now := fixedNow()
	key := "ip"
	l.Fail(key, now)
	l.Fail(key, now)
	if ok, _ := l.Allow(key, now); ok {
		t.Fatal("should lock after 2 failures")
	}
	l.Reset(key)
	if ok, _ := l.Allow(key, now); !ok {
		t.Fatal("reset should unlock")
	}

	// 窗口外的失败不累计。
	l.Fail(key, now)
	l.Fail(key, now.Add(6*time.Minute))
	if ok, _ := l.Allow(key, now.Add(6*time.Minute)); !ok {
		t.Error("old failure should have been pruned")
	}
	if n := l.Failures(key, now.Add(6*time.Minute)); n != 1 {
		t.Errorf("failures=%d want 1", n)
	}
}

func TestLimiterGlobalCap(t *testing.T) {
	l := NewLimiter(1, time.Minute)
	now := fixedNow()
	for i := 0; i < l.globalMax; i++ {
		l.Fail(string(rune('a'+i%26))+string(rune('0'+i%10)), now)
	}
	if ok, _ := l.Allow("fresh", now); ok {
		t.Error("global cap should lock new keys")
	}
	if ok, _ := l.Allow("fresh", now.Add(2*time.Minute)); !ok {
		t.Error("global lock should expire")
	}
}
