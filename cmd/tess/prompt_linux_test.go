package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// TestSignalAtPasswordPromptRestoresEcho runs tess at its password prompt on a pseudo-terminal.
// Each signal must turn echo back on before tess ends with the shell's code for it.
func TestSignalAtPasswordPromptRestoresEcho(t *testing.T) {
	for _, c := range []struct {
		sig  syscall.Signal
		code int
	}{{syscall.SIGINT, 130}, {syscall.SIGTERM, 143}} {
		t.Run(c.sig.String(), func(t *testing.T) {
			ptm, pts := openPTY(t)
			cmd := exec.Command(os.Args[0], "profile", "add", "waits", "--tile", "sqlite", "--password-stdin")
			cmd.Env = append(os.Environ(), "TESS_TEST_MAIN=1")
			cmd.Stdin = pts
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer cmd.Process.Kill()
			go func() { // drain the terminal, so writes to it never block
				b := make([]byte, 256)
				for {
					if _, err := ptm.Read(b); err != nil {
						return
					}
				}
			}()
			echo := func() bool {
				var tio syscall.Termios
				if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, pts.Fd(), syscall.TCGETS, uintptr(unsafe.Pointer(&tio))); e != 0 {
					t.Fatal(e)
				}
				return tio.Lflag&syscall.ECHO != 0
			}
			if !echo() {
				t.Fatal("echo off before the prompt")
			}
			for deadline := time.Now().Add(10 * time.Second); echo(); time.Sleep(10 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatalf("the prompt never turned echo off: %s", stderr.String())
				}
			}
			if err := cmd.Process.Signal(c.sig); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			select {
			case err := <-done:
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != c.code {
					t.Fatalf("ended with %v, want exit %d: %s", err, c.code, stderr.String())
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("%v did not end the prompt", c.sig)
			}
			if !echo() {
				t.Fatal("echo left off")
			}
		})
	}
}

// openPTY opens a pseudo-terminal pair with the standard library alone.
func openPTY(t *testing.T) (ptm, pts *os.File) {
	t.Helper()
	ptm, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skipf("no pseudo-terminals: %v", err)
	}
	t.Cleanup(func() { ptm.Close() })
	var unlock, n int32
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, ptm.Fd(), syscall.TIOCSPTLCK, uintptr(unsafe.Pointer(&unlock))); e != 0 {
		t.Fatal(e)
	}
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, ptm.Fd(), syscall.TIOCGPTN, uintptr(unsafe.Pointer(&n))); e != 0 {
		t.Fatal(e)
	}
	pts, err = os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pts.Close() })
	return ptm, pts
}

// Bare tess with its output redirected prints the usage and exits 2, as before the guide,
// instead of drawing the guide into the file and waiting for keys nobody sees.
func TestBareTessWithRedirectedOutputPrintsUsage(t *testing.T) {
	_, pts := openPTY(t)
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "TESS_TEST_MAIN=1")
	cmd.Stdin = pts
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 2 || !bytes.Contains(stderr.Bytes(), []byte("Usage")) {
			t.Fatalf("ended with %v, want exit 2 and the usage: %q", err, stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("waited for input: stdout %q", stdout.String())
	}
}
