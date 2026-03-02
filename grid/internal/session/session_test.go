package session

import (
	"sync"
	"testing"
	"time"
)

func TestNewSession(t *testing.T) {
	s := New(10000, "ws://localhost:10000", nil, "camoufox", nil, nil, "", 0, 99, "")
	if s.ID == "" {
		t.Fatal("expected non-empty ID")
	}
	if s.Connected {
		t.Fatal("new session should not be connected")
	}
	if s.WorkerPort != 10000 {
		t.Fatalf("expected port 10000, got %d", s.WorkerPort)
	}
}

func TestConnectDisconnect(t *testing.T) {
	s := New(10000, "ws://localhost:10000", nil, "camoufox", nil, nil, "", 0, 99, "")

	if s.IsConnected() {
		t.Fatal("should start disconnected")
	}

	s.Connect()
	if !s.IsConnected() {
		t.Fatal("should be connected after Connect()")
	}

	s.Disconnect()
	if s.IsConnected() {
		t.Fatal("should be disconnected after Disconnect()")
	}
}

func TestTouchUpdatesLastActive(t *testing.T) {
	s := New(10000, "ws://localhost:10000", nil, "camoufox", nil, nil, "", 0, 99, "")
	before := s.LastActive
	time.Sleep(5 * time.Millisecond)
	s.Touch()

	s.mu.Lock()
	after := s.LastActive
	s.mu.Unlock()

	if !after.After(before) {
		t.Fatal("Touch() should update LastActive to a later time")
	}
}

func TestConnectUpdatesLastActive(t *testing.T) {
	s := New(10000, "ws://localhost:10000", nil, "camoufox", nil, nil, "", 0, 99, "")
	before := s.LastActive
	time.Sleep(5 * time.Millisecond)
	s.Connect()

	s.mu.Lock()
	after := s.LastActive
	s.mu.Unlock()

	if !after.After(before) {
		t.Fatal("Connect() should update LastActive")
	}
}

func TestDisconnectUpdatesLastActive(t *testing.T) {
	s := New(10000, "ws://localhost:10000", nil, "camoufox", nil, nil, "", 0, 99, "")
	s.Connect()
	before := s.LastActive
	time.Sleep(5 * time.Millisecond)
	s.Disconnect()

	s.mu.Lock()
	after := s.LastActive
	s.mu.Unlock()

	if !after.After(before) {
		t.Fatal("Disconnect() should update LastActive")
	}
}

func TestInfoIncludesConnected(t *testing.T) {
	s := New(10000, "ws://localhost:10000", nil, "camoufox", nil, nil, "", 0, 99, "")

	info := s.Info()
	if info.Connected {
		t.Fatal("Info() should show connected=false for new session")
	}

	s.Connect()
	info = s.Info()
	if !info.Connected {
		t.Fatal("Info() should show connected=true after Connect()")
	}

	s.Disconnect()
	info = s.Info()
	if info.Connected {
		t.Fatal("Info() should show connected=false after Disconnect()")
	}
}

func TestContextKey(t *testing.T) {
	s := New(10000, "ws://localhost:10000", nil, "camoufox", nil, nil, "my-user", 0, 99, "")
	if s.ContextKey != "my-user" {
		t.Fatalf("expected context key 'my-user', got %q", s.ContextKey)
	}
	info := s.Info()
	if info.ContextKey != "my-user" {
		t.Fatalf("Info() should include context key, got %q", info.ContextKey)
	}

	// Empty context key
	s2 := New(10000, "ws://localhost:10000", nil, "camoufox", nil, nil, "", 0, 99, "")
	if s2.ContextKey != "" {
		t.Fatal("expected empty context key")
	}
	info2 := s2.Info()
	if info2.ContextKey != "" {
		t.Fatal("Info() should have empty context key")
	}
}

func TestConcurrentAccess(t *testing.T) {
	s := New(10000, "ws://localhost:10000", nil, "camoufox", nil, nil, "", 0, 99, "")

	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(3)
		go func() {
			defer wg.Done()
			s.Touch()
		}()
		go func() {
			defer wg.Done()
			s.Connect()
			s.Disconnect()
		}()
		go func() {
			defer wg.Done()
			_ = s.IsConnected()
			_ = s.Info()
		}()
	}
	wg.Wait()
}
