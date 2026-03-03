package discovery

// StaticDiscovery returns a fixed list of worker URLs.
// Used with WORKER_NODES=http://worker-1:9091,http://worker-2:9091
type StaticDiscovery struct {
	urls []string
}

func NewStaticDiscovery(urls []string) *StaticDiscovery {
	return &StaticDiscovery{urls: urls}
}

func (s *StaticDiscovery) Discover() ([]string, error) {
	return s.urls, nil
}
