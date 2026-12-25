package instance

import (
	"fmt"
	"sync"
	"testing"
)

func TestPortAllocatorAllocatesUniquePorts(t *testing.T) {
	a := NewPortAllocator()
	first, err := a.AllocateGame("paper", 0)
	if err != nil {
		t.Fatalf("allocate game: %v", err)
	}
	if first != DefaultGamePortStart {
		t.Fatalf("first game port = %d, want %d", first, DefaultGamePortStart)
	}
	second, err := a.AllocateGame("folia", 0)
	if err != nil {
		t.Fatalf("allocate second game port: %v", err)
	}
	if second == first {
		t.Fatalf("game ports collided: %d", first)
	}

	rcon, err := a.AllocateRcon("paper", 0)
	if err != nil {
		t.Fatalf("allocate rcon: %v", err)
	}
	if rcon == first || rcon == second {
		t.Fatalf("rcon port %d collided with a game port", rcon)
	}
	if rcon != DefaultRconPortStart {
		t.Fatalf("first rcon port = %d, want %d", rcon, DefaultRconPortStart)
	}
}

func TestPortAllocatorHonoursPreferredPort(t *testing.T) {
	a := NewPortAllocator()
	port, err := a.AllocateGame("paper", 25570)
	if err != nil {
		t.Fatalf("allocate preferred: %v", err)
	}
	if port != 25570 {
		t.Fatalf("preferred port = %d, want 25570", port)
	}
	if _, err := a.AllocateGame("folia", 25570); err == nil {
		t.Fatal("expected a conflict when another owner asks for a taken port")
	}
	again, err := a.AllocateGame("paper", 25570)
	if err != nil || again != 25570 {
		t.Fatalf("same owner must be able to re-request its port: %d, %v", again, err)
	}
	if _, err := a.AllocateGame("folia", 70000); err == nil {
		t.Fatal("expected an error for an out of range port")
	}
}

func TestPortAllocatorExhaustion(t *testing.T) {
	a, err := NewPortAllocatorRanges(PortRange{Start: 25565, End: 25566}, PortRange{Start: 25575, End: 25575})
	if err != nil {
		t.Fatalf("ranges: %v", err)
	}
	for i := 0; i < 2; i++ {
		if _, err := a.AllocateGame(fmt.Sprintf("inst-%d", i), 0); err != nil {
			t.Fatalf("allocate %d: %v", i, err)
		}
	}
	if _, err := a.AllocateGame("inst-3", 0); err == nil {
		t.Fatal("expected the pool to be exhausted")
	}
	a.ReleaseOwner("inst-0")
	if _, err := a.AllocateGame("inst-3", 0); err != nil {
		t.Fatalf("allocate after release: %v", err)
	}
}

func TestPortAllocatorReleaseAndOwner(t *testing.T) {
	a := NewPortAllocator()
	game, _ := a.AllocateGame("paper", 0)
	rcon, _ := a.AllocateRcon("paper", 0)
	if owner, ok := a.Owner(game); !ok || owner != "paper" {
		t.Fatalf("owner = %q, %v", owner, ok)
	}
	if got := a.Used(); len(got) != 2 {
		t.Fatalf("used = %v", got)
	}
	a.Release(game)
	if _, ok := a.Owner(game); ok {
		t.Fatal("released port is still owned")
	}
	a.ReleaseOwner("paper")
	if _, ok := a.Owner(rcon); ok {
		t.Fatal("rcon port still owned after ReleaseOwner")
	}
	if got := a.Used(); len(got) != 0 {
		t.Fatalf("used after release = %v", got)
	}
}

func TestPortAllocatorConcurrentAllocation(t *testing.T) {
	a := NewPortAllocator()
	const owners = 12
	ports := make(chan int, owners)
	var wg sync.WaitGroup
	for i := 0; i < owners; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			port, err := a.AllocateGame(fmt.Sprintf("inst-%d", i), 0)
			if err != nil {
				t.Errorf("allocate: %v", err)
				return
			}
			ports <- port
		}(i)
	}
	wg.Wait()
	close(ports)

	seen := make(map[int]bool, owners)
	for port := range ports {
		if seen[port] {
			t.Fatalf("port %d handed out twice", port)
		}
		seen[port] = true
	}
	if len(seen) != owners {
		t.Fatalf("expected %d unique ports, got %d", owners, len(seen))
	}
}

func TestNewPortAllocatorRejectsBadRanges(t *testing.T) {
	if _, err := NewPortAllocatorRanges(PortRange{Start: 30000, End: 29999}, PortRange{Start: 25575, End: 25580}); err == nil {
		t.Fatal("expected an error for an inverted range")
	}
	if _, err := NewPortAllocatorRanges(PortRange{Start: 25565, End: 25570}, PortRange{Start: 0, End: 25580}); err == nil {
		t.Fatal("expected an error for a zero port")
	}
}
