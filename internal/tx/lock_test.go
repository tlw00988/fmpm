package tx

import (
	"path/filepath"
	"testing"
	"time"
)

func TestAcquireLockBlocksUntilReleased(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fmpm.lock")
	first, err := AcquireLock(path)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		second, err := AcquireLock(path)
		if err == nil {
			second.Release()
		}
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("second lock acquired while first was held: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	first.Release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("second lock did not acquire after release")
	}
}
