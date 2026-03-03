package discovery

import (
	"testing"
)

func TestStaticDiscovery(t *testing.T) {
	urls := []string{"http://w1:9091", "http://w2:9091"}
	sd := NewStaticDiscovery(urls)

	result, err := sd.Discover()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result) != 2 {
		t.Errorf("expected 2 urls, got %d", len(result))
	}
	if result[0] != "http://w1:9091" {
		t.Errorf("expected http://w1:9091, got %s", result[0])
	}
}

func TestStaticDiscovery_Empty(t *testing.T) {
	sd := NewStaticDiscovery(nil)

	result, err := sd.Discover()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result != nil {
		t.Errorf("expected nil, got %v", result)
	}
}

func TestDNSDiscovery_InvalidName(t *testing.T) {
	dd := NewDNSDiscovery("this.dns.name.should.not.resolve.invalid", 9091)

	_, err := dd.Discover()
	if err == nil {
		t.Error("expected error for invalid DNS name")
	}
}

func TestECSDiscovery_NoMetadata(t *testing.T) {
	ed := NewECSDiscovery("cluster", "service", 9091)

	_, err := ed.Discover()
	if err == nil {
		t.Error("expected error when ECS metadata not available")
	}
}
