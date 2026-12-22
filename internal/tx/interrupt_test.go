package tx

import (
	"os"
	"syscall"
	"testing"
	"time"
)

func TestBlockInterruptsSuppressesTerminationSignals(t *testing.T) {
	outer := blockInterrupts()
	inner := BlockInterrupts()
	inner()
	// The outer guard must still be active after the inner one is released.
	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		t.Fatalf("send SIGINT: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	outer()
}
