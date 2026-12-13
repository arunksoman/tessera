package engine

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/arunksoman/tessera/internal/secrets"
	"github.com/arunksoman/tessera/internal/store"
	"github.com/arunksoman/tessera/tile"
)

// mgrTile is safe for concurrent opens. An Open of a host with a gate waits for it.
type mgrTile struct {
	mu      sync.Mutex
	opens   map[string]int
	closed  int
	gate    map[string]chan struct{}
	entered chan string
}

func (t *mgrTile) Manifest() tile.Manifest { return tile.Manifest{ID: "mgr"} }

func (t *mgrTile) Open(ctx context.Context, cfg tile.ConnConfig, _ tile.Env) (tile.Conn, error) {
	host := cfg.Values["host"]
	t.mu.Lock()
	t.opens[host]++
	gate := t.gate[host]
	t.mu.Unlock()
	if gate != nil {
		t.entered <- host
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return &mgrConn{t: t, done: make(chan struct{})}, nil
}

func (t *mgrTile) count(host string) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.opens[host]
}

func (t *mgrTile) closes() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.closed
}

// mgrConn ends on its own when done is closed, like a connection served by a plugin process.
type mgrConn struct {
	tile.Conn
	t    *mgrTile
	done chan struct{}
}

func (c *mgrConn) Tree() tile.ObjectTree           { return nil }
func (c *mgrConn) Done() <-chan struct{}           { return c.done }
func (c *mgrConn) Ping(context.Context) error      { return nil }
func (c *mgrConn) Close() error                    { c.t.mu.Lock(); c.t.closed++; c.t.mu.Unlock(); return nil }
func (c *mgrConn) Capabilities() tile.Capabilities { return nil }

func mgrSetup(t *testing.T, hosts map[string]string) (*Manager, *mgrTile, *store.Store) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	vault, err := secrets.OpenVault(dir, make([]byte, secrets.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	for name, host := range hosts {
		if err := st.SaveProfile(store.Profile{Name: name, Tile: "mgr", Values: map[string]string{"host": host}}, store.SaveOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	mt := &mgrTile{opens: map[string]int{}, gate: map[string]chan struct{}{}, entered: make(chan string, 4)}
	m := NewManager(New(st, vault, "tester", mt), 4, time.Minute)
	t.Cleanup(m.Close)
	return m, mt, st
}

func TestManagerSlowOpenBlocksOnlyItsProfile(t *testing.T) {
	m, mt, _ := mgrSetup(t, map[string]string{"slow": "slow", "fast": "fast"})
	gate := make(chan struct{})
	mt.gate["slow"] = gate
	type got struct {
		c   *Conn
		rel func()
		err error
	}
	slow := make(chan got, 2)
	acquire := func() {
		c, rel, err := m.Acquire(context.Background(), "slow")
		slow <- got{c, rel, err}
	}
	go acquire()
	<-mt.entered

	// Another profile opens and is released while the slow one hangs.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, rel, err := m.Acquire(ctx, "fast")
	if err != nil {
		t.Fatalf("a hanging open delayed another profile: %v", err)
	}
	rel()

	// A second request for the opening profile waits for that open instead of starting another.
	go acquire()
	time.Sleep(50 * time.Millisecond)
	close(gate)
	a, b := <-slow, <-slow
	if a.err != nil || b.err != nil {
		t.Fatal(a.err, b.err)
	}
	if a.c != b.c || mt.count("slow") != 1 {
		t.Fatalf("opened %d times", mt.count("slow"))
	}
	a.rel()
	b.rel()
}

func TestManagerOpenCancelledWhileWaiting(t *testing.T) {
	m, mt, _ := mgrSetup(t, map[string]string{"slow": "slow"})
	gate := make(chan struct{})
	mt.gate["slow"] = gate
	opened := make(chan error, 1)
	go func() {
		_, rel, err := m.Acquire(context.Background(), "slow")
		if err == nil {
			rel()
		}
		opened <- err
	}()
	<-mt.entered
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, _, err := m.Acquire(ctx, "slow"); err == nil {
		t.Fatal("a waiter whose context ends must give up")
	}
	close(gate)
	if err := <-opened; err != nil {
		t.Fatal(err)
	}
	m.Close()
	if mt.closes() != 1 {
		t.Fatalf("closed %d", mt.closes())
	}
}

// A waiter does not fail because the request that started the open gave up.
func TestManagerOpenerCancelledWaiterOpens(t *testing.T) {
	m, mt, _ := mgrSetup(t, map[string]string{"slow": "slow"})
	gate := make(chan struct{})
	mt.gate["slow"] = gate
	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan error, 1)
	go func() {
		_, _, err := m.Acquire(ctx, "slow")
		first <- err
	}()
	<-mt.entered
	waiter := make(chan error, 1)
	go func() {
		_, rel, err := m.Acquire(context.Background(), "slow")
		if err == nil {
			rel()
		}
		waiter <- err
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	if err := <-first; err == nil {
		t.Fatal("the cancelled open succeeded")
	}
	<-mt.entered // the waiter opens again
	close(gate)
	if err := <-waiter; err != nil {
		t.Fatalf("the waiter failed with the opener's cancel: %v", err)
	}
}

func TestManagerForgetInUse(t *testing.T) {
	m, mt, st := mgrSetup(t, map[string]string{"db": "one"})
	ctx := context.Background()
	old, releaseOld, err := m.Acquire(ctx, "db")
	if err != nil {
		t.Fatal(err)
	}

	// The profile changes while its connection is in use.
	if err := st.SaveProfile(store.Profile{Name: "db", Tile: "mgr", Values: map[string]string{"host": "two"}}, store.SaveOptions{From: "db"}); err != nil {
		t.Fatal(err)
	}
	m.Forget("db")
	if mt.closes() != 0 {
		t.Fatal("a connection in use was closed")
	}
	if m.Current(old) {
		t.Fatal("a forgotten connection is still current")
	}
	fresh, releaseFresh, err := m.Acquire(ctx, "db")
	if err != nil {
		t.Fatal(err)
	}
	if fresh == old || fresh.Profile().Values["host"] != "two" || !m.Current(fresh) {
		t.Fatalf("the next request got the old settings: %v", fresh.Profile().Values)
	}
	releaseOld()
	if mt.closes() != 1 {
		t.Fatalf("the old connection closes on its last release: closed %d", mt.closes())
	}
	releaseFresh()

	// Deleted and created again, the profile gets a new connection.
	m.Forget("db")
	if mt.closes() != 2 {
		t.Fatalf("an unused connection closes when forgotten: closed %d", mt.closes())
	}
	if err := st.DeleteProfile("db"); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveProfile(store.Profile{Name: "db", Tile: "mgr", Values: map[string]string{"host": "three"}}, store.SaveOptions{}); err != nil {
		t.Fatal(err)
	}
	again, releaseAgain, err := m.Acquire(ctx, "db")
	if err != nil {
		t.Fatal(err)
	}
	defer releaseAgain()
	if again.Profile().Values["host"] != "three" {
		t.Fatalf("recreated profile got %v", again.Profile().Values)
	}
}

func TestManagerForgetWhileOpening(t *testing.T) {
	m, mt, _ := mgrSetup(t, map[string]string{"slow": "slow"})
	gate := make(chan struct{})
	mt.gate["slow"] = gate
	done := make(chan *Conn)
	go func() {
		c, rel, err := m.Acquire(context.Background(), "slow")
		if err != nil {
			t.Error(err)
		}
		defer rel()
		done <- c
	}()
	<-mt.entered
	m.Forget("slow")
	close(gate)
	if c := <-done; m.Current(c) {
		t.Fatal("a connection opened before Forget must not stay current")
	}
}

func TestManagerDropsLostConnection(t *testing.T) {
	m, mt, _ := mgrSetup(t, map[string]string{"db": "one"})
	now := time.Unix(1000, 0)
	m.now = func() time.Time { return now }
	ctx := context.Background()
	c, release, err := m.Acquire(ctx, "db")
	if err != nil {
		t.Fatal(err)
	}
	release()
	close(c.conn.(*mgrConn).done) // the plugin process exits
	if !c.Lost() {
		t.Fatal("Lost must report a connection that ended")
	}
	now = now.Add(30 * time.Second)
	fresh, release, err := m.Acquire(ctx, "db")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if fresh == c || mt.count("one") != 2 || mt.closes() != 1 {
		t.Fatalf("a lost connection was handed out again: opens %d, closed %d", mt.count("one"), mt.closes())
	}
}

func TestManagerLostInUseClosesOnRelease(t *testing.T) {
	m, mt, _ := mgrSetup(t, map[string]string{"db": "one"})
	ctx := context.Background()
	c, release, err := m.Acquire(ctx, "db")
	if err != nil {
		t.Fatal(err)
	}
	close(c.conn.(*mgrConn).done)
	fresh, releaseFresh, err := m.Acquire(ctx, "db")
	if err != nil {
		t.Fatal(err)
	}
	defer releaseFresh()
	if fresh == c || m.Current(c) {
		t.Fatal("a lost connection in use must be replaced")
	}
	if mt.closes() != 0 {
		t.Fatal("closed while in use")
	}
	release()
	if mt.closes() != 1 {
		t.Fatalf("closed %d", mt.closes())
	}
}
