package tx

import (
	"os"
	"os/signal"
	"sync"
	"syscall"
)

// interruptSignals are the terminal/termination signals that must not abort a
// transaction halfway through. SIGKILL cannot be caught and is not listed.
var interruptSignals = []os.Signal{
	syscall.SIGINT,
	syscall.SIGTERM,
	syscall.SIGHUP,
	syscall.SIGQUIT,
}

var (
	interruptMu  sync.Mutex
	interruptRef int
	interruptCh  chan os.Signal
)

// blockInterrupts temporarily routes termination signals to a buffered
// channel instead of the default process-termination action. The returned
// function restores the previous behaviour; nested calls are reference
// counted so an inner transaction cannot re-enable signals while an outer
// multi-package operation is still running.
func blockInterrupts() func() {
	interruptMu.Lock()
	if interruptRef == 0 {
		interruptCh = make(chan os.Signal, 1)
		signal.Notify(interruptCh, interruptSignals...)
	}
	interruptRef++
	interruptMu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			interruptMu.Lock()
			interruptRef--
			if interruptRef == 0 && interruptCh != nil {
				signal.Stop(interruptCh)
				interruptCh = nil
			}
			interruptMu.Unlock()
		})
	}
}

// BlockInterrupts is the exported form used by CLI command layers that run
// several transactions back-to-back. It is reference counted with the
// transaction-level guards.
func BlockInterrupts() func() {
	return blockInterrupts()
}
