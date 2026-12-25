// Package instance runs several isolated game servers inside one container.
//
// Every instance owns a directory below the work directory
// (/work/<instance_id>/), its own dynamically allocated ports, its own
// enforced memory and CPU quota, and its own deterministic test world. The
// manager keeps a goroutine per instance that watches the child process, so a
// crash is observed instead of silently ignored.
package instance

import (
	"fmt"
	"sort"
	"strings"
	"sync"
)

// Default port pools. The game pool is the range the container publishes and
// the RCON pool keeps auxiliary ports out of the way of the game ports; both
// draw from one shared bookkeeping map, so the two pools can never collide.
const (
	DefaultGamePortStart = 25565
	DefaultGamePortEnd   = 25585
	DefaultRconPortStart = 25575
	DefaultRconPortEnd   = 25595

	minPort = 1
	maxPort = 65535
)

// PortRange is an inclusive port pool.
type PortRange struct {
	Start int
	End   int
}

func (r PortRange) validate(kind string) error {
	if r.Start < minPort || r.End > maxPort || r.Start > r.End {
		return fmt.Errorf("instance: invalid %s port range %d-%d", kind, r.Start, r.End)
	}
	return nil
}

// PortAllocator hands out unique game and RCON ports to instances. Every
// method is safe for concurrent use.
type PortAllocator struct {
	mu   sync.Mutex
	game PortRange
	rcon PortRange
	used map[int]string
}

// NewPortAllocator returns an allocator over the default pools.
func NewPortAllocator() *PortAllocator {
	return &PortAllocator{
		game: PortRange{Start: DefaultGamePortStart, End: DefaultGamePortEnd},
		rcon: PortRange{Start: DefaultRconPortStart, End: DefaultRconPortEnd},
		used: make(map[int]string),
	}
}

// NewPortAllocatorRanges returns an allocator over custom pools.
func NewPortAllocatorRanges(game, rcon PortRange) (*PortAllocator, error) {
	if err := game.validate("game"); err != nil {
		return nil, err
	}
	if err := rcon.validate("rcon"); err != nil {
		return nil, err
	}
	return &PortAllocator{game: game, rcon: rcon, used: make(map[int]string)}, nil
}

// AllocateGame reserves a game port for owner. A non-zero preferred port is
// honoured when it is free, otherwise the first free port of the pool is used.
func (a *PortAllocator) AllocateGame(owner string, preferred int) (int, error) {
	return a.allocate(a.game, owner, preferred, "game")
}

// AllocateRcon reserves an RCON port for owner.
func (a *PortAllocator) AllocateRcon(owner string, preferred int) (int, error) {
	return a.allocate(a.rcon, owner, preferred, "rcon")
}

func (a *PortAllocator) allocate(pool PortRange, owner string, preferred int, kind string) (int, error) {
	owner = strings.TrimSpace(owner)
	if owner == "" {
		return 0, fmt.Errorf("instance: %s port owner is required", kind)
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	if preferred != 0 {
		if preferred < minPort || preferred > maxPort {
			return 0, fmt.Errorf("instance: invalid %s port %d", kind, preferred)
		}
		if holder, taken := a.used[preferred]; taken {
			if holder == owner {
				return preferred, nil
			}
			return 0, fmt.Errorf("instance: %s port %d is already used by %s", kind, preferred, holder)
		}
		a.used[preferred] = owner
		return preferred, nil
	}

	for port := pool.Start; port <= pool.End; port++ {
		if _, taken := a.used[port]; taken {
			continue
		}
		a.used[port] = owner
		return port, nil
	}
	return 0, fmt.Errorf("instance: no free %s port in %d-%d", kind, pool.Start, pool.End)
}

// Release frees one port.
func (a *PortAllocator) Release(port int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.used, port)
}

// ReleaseOwner frees every port owned by owner.
func (a *PortAllocator) ReleaseOwner(owner string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for port, holder := range a.used {
		if holder == owner {
			delete(a.used, port)
		}
	}
}

// Owner returns the instance that currently holds port.
func (a *PortAllocator) Owner(port int) (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	owner, ok := a.used[port]
	return owner, ok
}

// Used returns every allocated port in ascending order.
func (a *PortAllocator) Used() []int {
	a.mu.Lock()
	defer a.mu.Unlock()
	ports := make([]int, 0, len(a.used))
	for port := range a.used {
		ports = append(ports, port)
	}
	sort.Ints(ports)
	return ports
}
