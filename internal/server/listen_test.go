package server

import (
	"errors"
	"net"
	"testing"
)

type candidateListener struct {
	net.Listener
	port   int
	closed bool
}

func (l *candidateListener) Addr() net.Addr { return &net.TCPAddr{Port: l.port} }
func (l *candidateListener) Close() error   { l.closed = true; return nil }

func TestListenSkipsBlockedAutoPort(t *testing.T) {
	blocked := &candidateListener{port: 6669}
	allowed := &candidateListener{port: 43210}
	calls := 0
	got, err := listenHTTP("127.0.0.1:0", func(network, addr string) (net.Listener, error) {
		if network != "tcp" || addr != "127.0.0.1:0" {
			t.Fatalf("listen(%q, %q)", network, addr)
		}
		calls++
		if calls == 1 {
			return blocked, nil
		}
		return allowed, nil
	})
	if err != nil || got != allowed || calls != 2 || !blocked.closed || allowed.closed {
		t.Fatalf("got %v, error %v, calls %d, closed: blocked=%v allowed=%v", got, err, calls, blocked.closed, allowed.closed)
	}
}

func TestListenKeepsExplicitPort(t *testing.T) {
	pinned := &candidateListener{port: 6669}
	calls := 0
	got, err := listenHTTP("[::1]:6669", func(network, addr string) (net.Listener, error) {
		calls++
		if addr != "[::1]:6669" || network != "tcp" {
			t.Fatalf("listen(%q, %q)", network, addr)
		}
		return pinned, nil
	})
	if err != nil || got != pinned || calls != 1 || pinned.closed {
		t.Fatalf("got %v, error %v, calls %d, closed=%v", got, err, calls, pinned.closed)
	}
}

func TestListenPropagatesRetryError(t *testing.T) {
	blocked := &candidateListener{port: 6669}
	want := errors.New("listen failed")
	calls := 0
	got, err := listenHTTP("127.0.0.1:0", func(_, _ string) (net.Listener, error) {
		calls++
		if calls == 1 {
			return blocked, nil
		}
		return nil, want
	})
	if got != nil || !errors.Is(err, want) || calls != 2 || !blocked.closed {
		t.Fatalf("got %v, error %v, calls %d, closed=%v", got, err, calls, blocked.closed)
	}
}

func TestListenStopsAfterRepeatedBlockedPorts(t *testing.T) {
	var tried []*candidateListener
	got, err := listenHTTP("127.0.0.1:0", func(_, _ string) (net.Listener, error) {
		if len(tried) == 16 {
			t.Fatal("listener kept retrying")
		}
		ln := &candidateListener{port: 10080}
		tried = append(tried, ln)
		return ln, nil
	})
	if got != nil || err == nil || len(tried) != 16 {
		t.Fatalf("got %v, error %v, attempts %d", got, err, len(tried))
	}
	for i, ln := range tried {
		if !ln.closed {
			t.Errorf("attempt %d left its listener open", i+1)
		}
	}
}
