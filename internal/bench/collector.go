package bench

import "context"

// Sampler reads the live performance signal of one instance while the bot
// fleet drives it. A stub sampler lets a test replay a memory and MSPT series
// without a game server.
type Sampler interface {
	// Memory returns the resident memory of the instance in megabytes.
	Memory(ctx context.Context, instance string) (float64, error)
	// MSPT returns one tick duration sample of the instance in milliseconds.
	MSPT(ctx context.Context, instance string) (float64, error)
}

// ProfilerCollector reads the samples, the profiler output and the log of one
// instance. The CLI implements it on top of the daemon, so the engine never
// talks to the server socket itself.
type ProfilerCollector interface {
	Sampler
	// Command runs one console command and returns its output.
	Command(ctx context.Context, instance, command string) (string, error)
	// Logs returns the last tail lines of the instance log.
	Logs(ctx context.Context, instance string, tail int) (string, error)
}
