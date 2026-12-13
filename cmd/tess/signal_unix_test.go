//go:build unix

package main

import (
	"bufio"
	"bytes"
	"errors"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

// TestSignalsEndWaitingCommand runs tess as a child waiting on its password prompt, and
// checks that SIGINT and SIGTERM end it, as they end any program that does not catch them.
func TestSignalsEndWaitingCommand(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "profile", "add", "waits", "--tile", "sqlite", "--password-stdin")
			cmd.Env = append(os.Environ(), "TESS_TEST_MAIN=1")
			stdin, err := cmd.StdinPipe() // left open, so the prompt waits
			if err != nil {
				t.Fatal(err)
			}
			defer stdin.Close()
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			// Give it time to reach the prompt; a signal before then proves nothing.
			select {
			case err := <-done:
				t.Fatalf("ended before the signal: %v: %s", err, stderr.String())
			case <-time.After(time.Second):
			}
			if err := cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != sig {
					t.Fatalf("ended with %v, want death by %v: %s", err, sig, stderr.String())
				}
			case <-time.After(5 * time.Second):
				cmd.Process.Kill()
				t.Fatalf("%v did not end the waiting command", sig)
			}
		})
	}
}

// TestSignalsStopServe sends each signal to a running tess serve, which stops and exits 0.
func TestSignalsStopServe(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "serve", "--addr", "127.0.0.1:0", "--no-browser")
			cmd.Env = append(os.Environ(), "TESS_TEST_MAIN=1")
			out, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			if _, err := bufio.NewReader(out).ReadString('\n'); err != nil {
				cmd.Process.Kill()
				t.Fatalf("no link: %v: %s", err, stderr.String())
			}
			if err := cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("serve ended with %v, want exit 0: %s", err, stderr.String())
				}
			case <-time.After(5 * time.Second):
				cmd.Process.Kill()
				t.Fatalf("%v did not stop serve", sig)
			}
		})
	}
}
