package auth

import (
	"path/filepath"
	"testing"
	"time"
)

func TestAcquireFileLockWaitSerializes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "workbuddy-u1.json")
	unlock1, err := AcquireFileLockWait(path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	go func() {
		unlock2, err := AcquireFileLockWait(path, 2*time.Second)
		if err != nil {
			t.Errorf("second lock: %v", err)
			return
		}
		close(entered)
		unlock2()
	}()
	select {
	case <-entered:
		t.Fatal("second lock entered before first was released")
	case <-time.After(100 * time.Millisecond):
	}
	unlock1()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("second lock did not acquire after release")
	}
}
