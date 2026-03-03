package orchestrator

import (
	"errors"

	"github.com/DanielD2G/browsergrid/internal/cluster"
)

// ErrNoNodes is returned when no worker nodes have available capacity.
var ErrNoNodes = errors.New("no available worker nodes")

// Scheduler selects a worker node to handle a new session.
type Scheduler interface {
	SelectNode(nodes []*cluster.NodeInfo) (*cluster.NodeInfo, error)
}

// LeastLoadedScheduler picks the node with the most available capacity.
type LeastLoadedScheduler struct{}

// SelectNode returns the healthy node with the highest AvailableSlots.
// It returns ErrNoNodes if no node has capacity.
func (s *LeastLoadedScheduler) SelectNode(nodes []*cluster.NodeInfo) (*cluster.NodeInfo, error) {
	var best *cluster.NodeInfo
	bestSlots := 0

	for _, n := range nodes {
		avail := n.AvailableSlots()
		if avail <= 0 {
			continue
		}
		if best == nil || avail > bestSlots {
			best = n
			bestSlots = avail
		}
	}

	if best == nil {
		return nil, ErrNoNodes
	}
	return best, nil
}
