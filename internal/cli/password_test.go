package cli

import (
	"os"
	"syscall"
	"testing"
	"time"
)

// TestRestoreOnSignal checks the helper behind the password prompt: a signal while the read
// waits restores the terminal, then exits with 128 plus the signal's number.
func TestRestoreOnSignal(t *testing.T) {
	for _, c := range []struct {
		sig  os.Signal
		code int
	}{{os.Interrupt, 130}, {syscall.SIGTERM, 143}} {
		sig, stop := make(chan os.Signal, 1), make(chan struct{})
		var order []string
		exited := make(chan int, 1)
		sig <- c.sig
		restoreOnSignal(sig, stop, func() { order = append(order, "restore") }, func(code int) {
			order = append(order, "exit")
			exited <- code
		})
		if got := <-exited; got != c.code || len(order) != 2 || order[0] != "restore" {
			t.Errorf("%v: exit %d, order %v", c.sig, got, order)
		}
	}

	// A read that ends first does neither.
	sig, stop := make(chan os.Signal, 1), make(chan struct{})
	done := make(chan struct{})
	go func() {
		restoreOnSignal(sig, stop, func() { t.Error("restored") }, func(int) { t.Error("exited") })
		close(done)
	}()
	close(stop)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("did not return after stop")
	}
}
