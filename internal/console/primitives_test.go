package console

import (
	"context"
	"testing"
	"time"
)

func TestPrimitivesBuildCommands(t *testing.T) {
	cases := []struct {
		name string
		got  string
		want string
	}{
		{"tick freeze", TickFreezeCommand(), "tick freeze"},
		{"tick unfreeze", TickUnfreezeCommand(), "tick unfreeze"},
		{"tick step", TickStepCommand(5), "tick step 5"},
		{"op", OpCommand("Steve"), "op Steve"},
		{"tp", TeleportCommand("Steve", 100, 64.5, -3.25), "tp Steve 100 64.5 -3.25"},
	}
	for _, tc := range cases {
		if tc.got != tc.want {
			t.Fatalf("%s = %q, want %q", tc.name, tc.got, tc.want)
		}
	}
}

func TestPrimitivesRunThroughExecutor(t *testing.T) {
	stub := &stubExecutor{transport: string(TransportStdin)}
	prims := NewPrimitives(stub, 2*time.Second, "")
	ctx := context.Background()

	if _, err := prims.TickFreeze(ctx); err != nil {
		t.Fatalf("TickFreeze: %v", err)
	}
	if _, err := prims.TickUnfreeze(ctx); err != nil {
		t.Fatalf("TickUnfreeze: %v", err)
	}
	if _, err := prims.TickStep(ctx, 20); err != nil {
		t.Fatalf("TickStep: %v", err)
	}
	if _, err := prims.Op(ctx, "Alex"); err != nil {
		t.Fatalf("Op: %v", err)
	}
	if _, err := prims.Teleport(ctx, "Alex", 0.5, 70, 12); err != nil {
		t.Fatalf("Teleport: %v", err)
	}

	want := []string{
		"tick freeze",
		"tick unfreeze",
		"tick step 20",
		"op Alex",
		"tp Alex 0.5 70 12",
	}
	if len(stub.calls) != len(want) {
		t.Fatalf("executor received %d commands, want %d", len(stub.calls), len(want))
	}
	for i, command := range want {
		if stub.calls[i].Command != command {
			t.Fatalf("command %d = %q, want %q", i, stub.calls[i].Command, command)
		}
		if stub.calls[i].Timeout != 2*time.Second {
			t.Fatalf("command %d timeout = %v", i, stub.calls[i].Timeout)
		}
	}
}

func TestPrimitivesValidateArguments(t *testing.T) {
	stub := &stubExecutor{transport: string(TransportStdin)}
	prims := NewPrimitives(stub, time.Second, "")
	ctx := context.Background()

	if _, err := prims.TickStep(ctx, 0); err == nil {
		t.Fatal("TickStep accepted a zero tick count")
	}
	if _, err := prims.Op(ctx, "  "); err == nil {
		t.Fatal("Op accepted an empty player name")
	}
	if _, err := prims.Teleport(ctx, "", 0, 0, 0); err == nil {
		t.Fatal("Teleport accepted an empty target")
	}
	if len(stub.calls) != 0 {
		t.Fatalf("invalid primitives still reached the executor: %+v", stub.calls)
	}

	var nilRunner *Primitives
	_ = nilRunner
	empty := NewPrimitives(nil, time.Second, "")
	if _, err := empty.TickFreeze(ctx); err == nil {
		t.Fatal("a runner without an executor must fail")
	}
}
