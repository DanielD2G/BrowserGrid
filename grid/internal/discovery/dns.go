package discovery

import (
	"fmt"
	"net"
)

// DNSDiscovery resolves A records from a DNS name (e.g., a K8s headless service).
// Each A record IP is turned into a worker URL: http://{ip}:{port}
type DNSDiscovery struct {
	dnsName string
	port    int
}

func NewDNSDiscovery(dnsName string, port int) *DNSDiscovery {
	return &DNSDiscovery{dnsName: dnsName, port: port}
}

func (d *DNSDiscovery) Discover() ([]string, error) {
	ips, err := net.LookupHost(d.dnsName)
	if err != nil {
		return nil, fmt.Errorf("dns lookup %s: %w", d.dnsName, err)
	}
	urls := make([]string, len(ips))
	for i, ip := range ips {
		urls[i] = fmt.Sprintf("http://%s:%d", ip, d.port)
	}
	return urls, nil
}
