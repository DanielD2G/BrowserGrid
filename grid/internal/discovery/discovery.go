package discovery

// ServiceDiscovery discovers worker node addresses.
type ServiceDiscovery interface {
	// Discover returns a list of worker base URLs (e.g., "http://worker-1:9091").
	Discover() ([]string, error)
}
