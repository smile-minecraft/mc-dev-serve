package instance

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/smile-minecraft/mc-dev-serve/internal/api"
	"github.com/smile-minecraft/mc-dev-serve/internal/packhost"
	"github.com/smile-minecraft/mc-dev-serve/internal/world"
)

// Instance directory layout and manager defaults.
const (
	// LogDirName holds the console log of every instance.
	LogDirName = "logs"
	// ConsoleLogName is the file the child process writes its console to.
	ConsoleLogName = "console.log"
	// PluginsDirName receives deployed plugins.
	PluginsDirName = "plugins"
	// CoreDirName holds the core artifact an instance runs.
	CoreDirName = "core"
	// DefaultStopTimeout bounds the graceful stop before the process is killed.
	DefaultStopTimeout = 10 * time.Second
	// DefaultReloadCommand is the console command sent for a plugin deploy.
	DefaultReloadCommand = "reload confirm"

	// killWait bounds how long Stop waits for a process after SIGKILL.
	killWait = 2 * time.Second
	// dirPerm and filePerm are the modes used for instance files.
	dirPerm  = 0o755
	filePerm = 0o644
	// execPerm is the mode of an executable core artifact.
	execPerm = 0o755
)

// Errors reported by the manager. The daemon maps them to HTTP status codes.
var (
	// ErrNotFound reports an unknown instance id.
	ErrNotFound = errors.New("instance: not found")
	// ErrAlreadyRunning reports a start request for a running instance.
	ErrAlreadyRunning = errors.New("instance: already running")
	// ErrClosed reports a request after ShutdownAll.
	ErrClosed = errors.New("instance: manager is shut down")
	// ErrInvalidRequest reports a malformed start, deploy or reset request.
	ErrInvalidRequest = errors.New("instance: invalid request")
)

var instanceIDPattern = regexp.MustCompile("^[a-z0-9][a-z0-9._-]{0,63}$")

// Options configures a Manager.
type Options struct {
	// WorkDir is the root that holds one directory per instance (/work).
	WorkDir string
	// CacheDir is the shared cache root; it is only used to validate deploy
	// paths and may stay empty in tests.
	CacheDir string
	// Artifacts resolves the core artifact of an instance; required.
	Artifacts ArtifactProvider
	// Runtimes resolves the JVM of a JVM core; required to run JVM cores.
	Runtimes RuntimeProvider
	// Launcher builds the process command; nil selects DefaultLauncher.
	Launcher Launcher
	// Ports is the shared port pool; nil allocates the default pools.
	Ports *PortAllocator
	// Snapshots manages the clean world snapshot; nil selects the default.
	Snapshots *world.SnapshotManager
	// StopTimeout bounds the graceful stop before the process is killed.
	StopTimeout time.Duration
	// World overrides the deterministic test-world defaults of every instance.
	World world.DeterministicOptions
	// Packs hosts the resource pack of every instance; nil disables pack
	// hosting, so a request that carries a pack fails with ErrInvalidRequest.
	Packs PackHost
}

// PackHost registers the resource pack the daemon serves for one instance.
// *packhost.Host satisfies it.
type PackHost interface {
	Register(instanceID, filename string, data []byte, expectedSHA1 string) (packhost.HostedPack, error)
	Unregister(instanceID string)
}

// Manager owns every instance of one daemon. All methods are safe for
// concurrent use.
type Manager struct {
	opts      Options
	ports     *PortAllocator
	snapshots *world.SnapshotManager
	launcher  Launcher
	cpu       *cpuTracker
	packs     PackHost

	ctx    context.Context
	cancel context.CancelFunc

	mu        sync.Mutex
	instances map[string]*instance
	closed    bool
}

// New builds a Manager. The work directory is created lazily when the first
// instance starts.
func New(opts Options) (*Manager, error) {
	if strings.TrimSpace(opts.WorkDir) == "" {
		return nil, errors.New("instance: work dir is required")
	}
	if opts.Artifacts == nil {
		return nil, errors.New("instance: artifact provider is required")
	}
	abs, err := filepath.Abs(opts.WorkDir)
	if err != nil {
		return nil, fmt.Errorf("instance: resolve work dir %q: %w", opts.WorkDir, err)
	}
	opts.WorkDir = abs
	if opts.Ports == nil {
		opts.Ports = NewPortAllocator()
	}
	if opts.Snapshots == nil {
		opts.Snapshots = world.NewSnapshotManager(world.SnapshotOptions{
			Preserve: []string{LogDirName, PluginsDirName, CoreDirName},
		})
	}
	if opts.Launcher == nil {
		opts.Launcher = DefaultLauncher{}
	}
	if opts.StopTimeout <= 0 {
		opts.StopTimeout = DefaultStopTimeout
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Manager{
		opts:      opts,
		ports:     opts.Ports,
		snapshots: opts.Snapshots,
		launcher:  opts.Launcher,
		cpu:       newCPUTracker(),
		packs:     opts.Packs,
		ctx:       ctx,
		cancel:    cancel,
		instances: make(map[string]*instance),
	}, nil
}

// instance is one managed game server.
type instance struct {
	id      string
	dir     string
	core    string
	version string
	build   string
	logPath string

	// opMu serialises lifecycle operations of this instance.
	opMu sync.Mutex

	mu        sync.Mutex
	state     string
	quota     Quota
	worldOpts world.DeterministicOptions
	artifact  CoreArtifact
	javaPath  string
	port      int
	rconPort  int
	cmd       *exec.Cmd
	stdin     io.WriteCloser
	pid       int
	runCancel context.CancelFunc
	done      chan struct{}
	startedAt time.Time
	stoppedAt time.Time
	lastError string
	restoreMs float64
	// pack is the resource pack the built-in host currently serves for this
	// instance.
	pack *api.HostedPackView
}

// Start launches an instance. An empty request id derives one from the core
// name; a request for an existing stopped instance relaunches it in place.
func (m *Manager) Start(ctx context.Context, req api.StartInstanceRequest) (api.InstanceView, error) {
	core := strings.ToLower(strings.TrimSpace(req.Core))
	if core == "" {
		return api.InstanceView{}, fmt.Errorf("%w: core is required", ErrInvalidRequest)
	}
	quota, err := NewQuota(req.MemoryMB, req.CPUs)
	if err != nil {
		return api.InstanceView{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}

	inst, created, err := m.record(req.ID, core, req.Version, req.Build, quota, m.worldOptions(core, req.World))
	if err != nil {
		return api.InstanceView{}, err
	}

	inst.opMu.Lock()
	defer inst.opMu.Unlock()

	if req.Pack != nil {
		if _, err := m.hostPack(inst, *req.Pack); err != nil {
			if created {
				m.drop(inst.id)
			}
			return api.InstanceView{}, err
		}
	}

	if err := m.startLocked(ctx, inst, req.Port, req.RconPort); err != nil {
		if created {
			m.drop(inst.id)
		}
		return api.InstanceView{}, err
	}
	return m.view(inst), nil
}

// List returns every known instance ordered by id.
func (m *Manager) List() []api.InstanceView {
	m.mu.Lock()
	instances := make([]*instance, 0, len(m.instances))
	for _, inst := range m.instances {
		instances = append(instances, inst)
	}
	m.mu.Unlock()

	views := make([]api.InstanceView, 0, len(instances))
	for _, inst := range instances {
		views = append(views, m.view(inst))
	}
	sort.Slice(views, func(i, j int) bool { return views[i].ID < views[j].ID })
	return views
}

// Get returns the current state of one instance.
func (m *Manager) Get(id string) (api.InstanceView, error) {
	inst, err := m.lookup(id)
	if err != nil {
		return api.InstanceView{}, err
	}
	return m.view(inst), nil
}

// Stop terminates an instance gracefully and releases its ports. A process
// that ignores the stop command is killed after the stop timeout.
func (m *Manager) Stop(ctx context.Context, id string) (api.InstanceView, error) {
	inst, err := m.lookup(id)
	if err != nil {
		return api.InstanceView{}, err
	}
	inst.opMu.Lock()
	defer inst.opMu.Unlock()
	if err := m.stopLocked(ctx, inst, true); err != nil {
		return api.InstanceView{}, err
	}
	return m.view(inst), nil
}

// Delete stops an instance, releases its ports and removes its directory.
func (m *Manager) Delete(ctx context.Context, id string) (api.InstanceView, error) {
	inst, err := m.lookup(id)
	if err != nil {
		return api.InstanceView{}, err
	}
	inst.opMu.Lock()
	defer inst.opMu.Unlock()
	if err := m.stopLocked(ctx, inst, true); err != nil {
		return api.InstanceView{}, err
	}
	view := m.view(inst)
	m.drop(inst.id)
	m.unregisterPack(inst.id)
	if err := os.RemoveAll(inst.dir); err != nil {
		return view, fmt.Errorf("instance: remove %s: %w", inst.dir, err)
	}
	return view, nil
}

// Reset stops an instance, restores the clean test-world snapshot and starts
// it again. It reports how long the snapshot restore itself took.
func (m *Manager) Reset(ctx context.Context, id string) (api.ResetResponse, error) {
	inst, err := m.lookup(id)
	if err != nil {
		return api.ResetResponse{}, err
	}
	inst.opMu.Lock()
	defer inst.opMu.Unlock()

	if err := m.stopLocked(ctx, inst, false); err != nil {
		return api.ResetResponse{}, err
	}
	if !m.snapshots.HasSnapshot(inst.dir) {
		if _, err := m.snapshots.Capture(inst.dir); err != nil {
			return api.ResetResponse{}, fmt.Errorf("instance: capture clean snapshot: %w", err)
		}
	}
	restoreDuration, err := m.snapshots.Restore(inst.dir)
	if err != nil {
		return api.ResetResponse{}, fmt.Errorf("instance: restore clean snapshot: %w", err)
	}

	// The snapshot already holds the deterministic configuration; applying it
	// again keeps the ports and the seed in step with the current allocation.
	_, _, worldOpts := inst.provisioned()
	if _, err := worldOpts.Apply(inst.dir); err != nil {
		return api.ResetResponse{}, err
	}

	port, rconPort := inst.ports()
	if err := m.startLocked(ctx, inst, port, rconPort); err != nil {
		return api.ResetResponse{}, err
	}

	restoreMs := float64(restoreDuration.Microseconds()) / 1000
	inst.mu.Lock()
	inst.restoreMs = restoreMs
	inst.mu.Unlock()

	return api.ResetResponse{
		Instance:          m.view(inst),
		RestoreDurationMs: restoreMs,
		RestoredAt:        time.Now().UTC().Format(time.RFC3339Nano),
	}, nil
}

// Deploy installs an artifact into an instance and either asks the running
// server to reload it or restarts the instance incrementally.
func (m *Manager) Deploy(ctx context.Context, id string, req api.DeployRequest) (api.DeployResponse, error) {
	inst, err := m.lookup(id)
	if err != nil {
		return api.DeployResponse{}, err
	}

	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	if kind == "" {
		kind = api.DeployKindPlugin
	}
	if kind != api.DeployKindPlugin && kind != api.DeployKindCore && kind != api.DeployKindPack {
		return api.DeployResponse{}, fmt.Errorf("%w: unsupported deploy kind %q", ErrInvalidRequest, req.Kind)
	}
	strategy := strings.ToLower(strings.TrimSpace(req.Strategy))
	if strategy == "" {
		strategy = api.DeployStrategyReload
	}
	if strategy != api.DeployStrategyReload && strategy != api.DeployStrategyRestart {
		return api.DeployResponse{}, fmt.Errorf("%w: unsupported deploy strategy %q", ErrInvalidRequest, req.Strategy)
	}
	if kind == api.DeployKindPack {
		return m.deployPack(ctx, inst, req, strategy)
	}

	filename, err := safeFilename(req.Filename)
	if err != nil {
		return api.DeployResponse{}, err
	}
	payload, err := m.deployPayload(req)
	if err != nil {
		return api.DeployResponse{}, err
	}

	inst.opMu.Lock()
	defer inst.opMu.Unlock()

	subdir := PluginsDirName
	if kind == api.DeployKindCore {
		subdir = CoreDirName
	}
	dir := filepath.Join(inst.dir, subdir)
	if err := os.MkdirAll(dir, dirPerm); err != nil {
		return api.DeployResponse{}, fmt.Errorf("instance: prepare %s: %w", dir, err)
	}
	target := filepath.Join(dir, filename)
	if err := writeFileAtomic(target, payload, filePerm); err != nil {
		return api.DeployResponse{}, err
	}

	sum := sha256.Sum256(payload)
	result := api.DeployResult{
		Kind:     kind,
		Strategy: strategy,
		Filename: filename,
		Path:     target,
		Bytes:    len(payload),
		SHA256:   hex.EncodeToString(sum[:]),
	}

	if kind == api.DeployKindCore {
		inst.mu.Lock()
		executable := inst.artifact.Executable
		inst.artifact.Filename = filename
		inst.artifact.Path = target
		inst.mu.Unlock()
		if executable {
			if err := os.Chmod(target, execPerm); err != nil {
				return api.DeployResponse{}, fmt.Errorf("instance: mark %s executable: %w", target, err)
			}
		}
	}

	switch strategy {
	case api.DeployStrategyReload:
		command := strings.TrimSpace(req.Command)
		if command == "" {
			command = DefaultReloadCommand
		}
		if m.sendCommand(inst, command) {
			result.Command = command
			result.Reloaded = true
		}
	case api.DeployStrategyRestart:
		port, rconPort := inst.ports()
		if err := m.stopLocked(ctx, inst, false); err != nil {
			return api.DeployResponse{}, err
		}
		if err := m.startLocked(ctx, inst, port, rconPort); err != nil {
			return api.DeployResponse{}, err
		}
		result.Restarted = true
	}

	return api.DeployResponse{Instance: m.view(inst), Deployed: result}, nil
}

// SetPackHost wires the resource pack host the manager registers packs in. The
// daemon calls it once the host exists, so a manager built elsewhere still
// hosts packs.
func (m *Manager) SetPackHost(host PackHost) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.packs = host
}

// packHost returns the configured pack host, or nil when hosting is disabled.
func (m *Manager) packHost() PackHost {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.packs
}

// unregisterPack drops the pack of one instance from the host.
func (m *Manager) unregisterPack(id string) {
	if host := m.packHost(); host != nil {
		host.Unregister(id)
	}
}

// hostPack decodes one pack upload, registers it in the pack host under the
// instance id and records the URL the instance configuration points at. A
// wrong SHA-1 is rejected before anything is hosted.
func (m *Manager) hostPack(inst *instance, upload api.PackUpload) (api.HostedPackView, error) {
	content := strings.TrimSpace(upload.ContentBase64)
	if content == "" {
		return api.HostedPackView{}, fmt.Errorf("%w: pack contentBase64 is required", ErrInvalidRequest)
	}
	data, err := base64.StdEncoding.DecodeString(content)
	if err != nil {
		return api.HostedPackView{}, fmt.Errorf("%w: pack content is not valid base64: %v", ErrInvalidRequest, err)
	}
	if len(data) == 0 {
		return api.HostedPackView{}, fmt.Errorf("%w: pack content is empty", ErrInvalidRequest)
	}
	host := m.packHost()
	if host == nil {
		return api.HostedPackView{}, fmt.Errorf("%w: resource pack hosting is not configured", ErrInvalidRequest)
	}
	hosted, err := host.Register(inst.id, upload.Filename, data, upload.SHA1)
	if err != nil {
		return api.HostedPackView{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	view := api.HostedPackView{
		URL:      hosted.URL,
		SHA1:     hosted.SHA1,
		Size:     hosted.Size,
		Filename: hosted.Filename,
		Version:  strings.TrimSpace(upload.Version),
	}

	inst.mu.Lock()
	require := inst.worldOpts.RequireResourcePack
	if upload.Require != nil {
		require = *upload.Require
	}
	inst.worldOpts = inst.worldOpts.WithResourcePack(view.URL, view.SHA1, require)
	recorded := view
	inst.pack = &recorded
	inst.mu.Unlock()
	return view, nil
}

// deployPack hosts the resource pack of an instance, rewrites the resource-pack
// keys of its server.properties and applies the deploy strategy.
func (m *Manager) deployPack(ctx context.Context, inst *instance, req api.DeployRequest, strategy string) (api.DeployResponse, error) {
	if strings.TrimSpace(req.Content) == "" {
		return api.DeployResponse{}, fmt.Errorf("%w: content is required for a pack deploy", ErrInvalidRequest)
	}

	inst.opMu.Lock()
	defer inst.opMu.Unlock()

	view, err := m.hostPack(inst, api.PackUpload{
		Filename:      req.Filename,
		ContentBase64: req.Content,
		SHA1:          req.SHA1,
		Version:       req.Version,
	})
	if err != nil {
		return api.DeployResponse{}, err
	}

	_, _, worldOpts := inst.provisioned()
	result := api.DeployResult{
		Kind:     api.DeployKindPack,
		Strategy: strategy,
		Filename: view.Filename,
		Path:     view.URL,
		Bytes:    view.Size,
		SHA1:     view.SHA1,
	}
	if worldOpts.IsJVM() {
		updates := map[string]string{
			world.ResourcePackKey:     view.URL,
			world.ResourcePackSHA1Key: view.SHA1,
		}
		if worldOpts.RequireResourcePack {
			updates[world.ResourcePackRequiredKey] = "true"
		}
		if err := world.UpdateServerProperties(inst.dir, updates); err != nil {
			return api.DeployResponse{}, err
		}
		result.Path = filepath.Join(inst.dir, world.ServerPropertiesName)
	}

	switch strategy {
	case api.DeployStrategyReload:
		command := strings.TrimSpace(req.Command)
		if command == "" {
			command = DefaultReloadCommand
		}
		if m.sendCommand(inst, command) {
			result.Command = command
			result.Reloaded = true
		}
	case api.DeployStrategyRestart:
		port, rconPort := inst.ports()
		if err := m.stopLocked(ctx, inst, false); err != nil {
			return api.DeployResponse{}, err
		}
		if err := m.startLocked(ctx, inst, port, rconPort); err != nil {
			return api.DeployResponse{}, err
		}
		result.Restarted = true
	}

	hosted := view
	return api.DeployResponse{Instance: m.view(inst), Deployed: result, ResourcePack: &hosted}, nil
}

// SendCommand writes one console command to the stdin of a running instance.
// It is the seam the control plane uses to talk to a live server.
func (m *Manager) SendCommand(id, line string) error {
	inst, err := m.lookup(id)
	if err != nil {
		return err
	}
	inst.mu.Lock()
	defer inst.mu.Unlock()
	if inst.stdin == nil || inst.state != api.InstanceStateRunning {
		return fmt.Errorf("instance: %s is not running", id)
	}
	_, err = io.WriteString(inst.stdin, strings.TrimRight(line, "\r\n")+"\n")
	return err
}

// LogPath returns the console log file of an instance.
func (m *Manager) LogPath(id string) (string, error) {
	inst, err := m.lookup(id)
	if err != nil {
		return "", err
	}
	return inst.logPath, nil
}

// ShutdownAll stops every running instance. It is called when the daemon
// shuts down so no child process outlives the container control plane.
func (m *Manager) ShutdownAll(ctx context.Context) error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	instances := make([]*instance, 0, len(m.instances))
	for _, inst := range m.instances {
		instances = append(instances, inst)
	}
	m.mu.Unlock()

	var wg sync.WaitGroup
	errs := make(chan error, len(instances))
	for _, inst := range instances {
		wg.Add(1)
		go func(inst *instance) {
			defer wg.Done()
			inst.opMu.Lock()
			defer inst.opMu.Unlock()
			if err := m.stopLocked(ctx, inst, true); err != nil {
				errs <- err
			}
		}(inst)
	}
	wg.Wait()
	close(errs)

	m.cancel()
	for err := range errs {
		return err
	}
	return nil
}

// record registers a new instance or returns the existing one.
func (m *Manager) record(requestedID, core, version, build string, quota Quota, worldOpts world.DeterministicOptions) (*instance, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, false, ErrClosed
	}

	id := strings.ToLower(strings.TrimSpace(requestedID))
	if id == "" {
		generated, err := m.newIDLocked(core)
		if err != nil {
			return nil, false, err
		}
		id = generated
	} else {
		if err := validateInstanceID(id); err != nil {
			return nil, false, err
		}
		if existing, ok := m.instances[id]; ok {
			return existing, false, nil
		}
	}

	inst := &instance{
		id:        id,
		dir:       filepath.Join(m.opts.WorkDir, id),
		core:      core,
		version:   strings.TrimSpace(version),
		build:     strings.TrimSpace(build),
		logPath:   filepath.Join(m.opts.WorkDir, id, LogDirName, ConsoleLogName),
		state:     api.InstanceStateStopped,
		quota:     quota,
		worldOpts: worldOpts,
	}
	m.instances[id] = inst
	return inst, true, nil
}

// newIDLocked derives a unique instance id from a core name.
func (m *Manager) newIDLocked(core string) (string, error) {
	base := sanitizeIDPart(core)
	for attempt := 0; attempt < 8; attempt++ {
		buf := make([]byte, 3)
		if _, err := rand.Read(buf); err != nil {
			return "", fmt.Errorf("instance: generate id: %w", err)
		}
		id := base + "-" + hex.EncodeToString(buf)
		if _, taken := m.instances[id]; !taken {
			return id, nil
		}
	}
	return "", errors.New("instance: could not generate a unique instance id")
}

// startLocked allocates ports, prepares the instance directory and starts the
// process. The caller holds inst.opMu.
func (m *Manager) startLocked(ctx context.Context, inst *instance, preferredPort, preferredRcon int) error {
	if inst.isRunning() {
		return ErrAlreadyRunning
	}

	port, rconPort := inst.ports()
	// A relaunch reuses the ports the instance used before unless the caller
	// asks for a specific one.
	gamePreference := preferredPort
	explicitGame := gamePreference != 0
	if gamePreference == 0 {
		gamePreference = port
	}
	rconPreference := preferredRcon
	explicitRcon := rconPreference != 0
	if rconPreference == 0 {
		rconPreference = rconPort
	}

	m.ports.ReleaseOwner(inst.id)
	allocatedPort, err := m.ports.AllocateGame(inst.id, gamePreference)
	if err != nil && !explicitGame && gamePreference != 0 {
		allocatedPort, err = m.ports.AllocateGame(inst.id, 0)
	}
	if err != nil {
		return err
	}
	allocatedRcon, err := m.ports.AllocateRcon(inst.id, rconPreference)
	if err != nil && !explicitRcon && rconPreference != 0 {
		allocatedRcon, err = m.ports.AllocateRcon(inst.id, 0)
	}
	if err != nil {
		m.ports.ReleaseOwner(inst.id)
		return err
	}

	inst.mu.Lock()
	inst.port = allocatedPort
	inst.rconPort = allocatedRcon
	inst.mu.Unlock()

	if err := m.prepare(ctx, inst); err != nil {
		m.ports.ReleaseOwner(inst.id)
		return err
	}
	if err := m.spawn(inst); err != nil {
		m.ports.ReleaseOwner(inst.id)
		return err
	}
	return nil
}

// prepare writes the deterministic world configuration, provisions the core
// artifact and captures the clean snapshot the first time.
func (m *Manager) prepare(ctx context.Context, inst *instance) error {
	port, rconPort := inst.ports()
	artifact, javaPath, worldOpts := inst.provisioned()

	for _, dir := range []string{
		inst.dir,
		filepath.Join(inst.dir, LogDirName),
		filepath.Join(inst.dir, PluginsDirName),
		filepath.Join(inst.dir, CoreDirName),
	} {
		if err := os.MkdirAll(dir, dirPerm); err != nil {
			return fmt.Errorf("instance: prepare %s: %w", dir, err)
		}
	}

	worldOpts = worldOpts.WithPorts(port, rconPort)
	if _, err := worldOpts.Apply(inst.dir); err != nil {
		return err
	}

	if artifact.Path == "" || !fileExists(artifact.Path) {
		fetched, err := m.opts.Artifacts.FetchCore(ctx, CoreSpec{
			Core:    inst.core,
			Version: inst.version,
			Build:   inst.build,
		})
		if err != nil {
			return fmt.Errorf("instance: fetch %s core: %w", inst.core, err)
		}
		filename, err := safeFilename(fetched.Filename)
		if err != nil {
			return err
		}
		target := filepath.Join(inst.dir, CoreDirName, filename)
		if err := linkOrCopy(fetched.Path, target); err != nil {
			return err
		}
		fetched.Filename = filename
		fetched.Path = target
		artifact = fetched
	}
	if artifact.Executable {
		if err := os.Chmod(artifact.Path, execPerm); err != nil {
			return fmt.Errorf("instance: mark %s executable: %w", artifact.Path, err)
		}
	}

	if worldOpts.IsJVM() && javaPath == "" {
		if m.opts.Runtimes == nil {
			return fmt.Errorf("instance: no java runtime provider configured for the %s core", inst.core)
		}
		rt, err := m.opts.Runtimes.EnsureJava(ctx, artifact.Version, 0)
		if err != nil {
			return fmt.Errorf("instance: resolve java runtime: %w", err)
		}
		javaPath = rt.JavaPath
	}

	inst.setProvisioned(worldOpts, artifact, javaPath)

	if !m.snapshots.HasSnapshot(inst.dir) {
		if _, err := m.snapshots.Capture(inst.dir); err != nil {
			return fmt.Errorf("instance: capture clean snapshot: %w", err)
		}
	}
	return nil
}

// spawn starts the child process and the goroutine that watches it.
func (m *Manager) spawn(inst *instance) error {
	inst.mu.Lock()
	if inst.cmd != nil {
		inst.mu.Unlock()
		return ErrAlreadyRunning
	}
	artifact := inst.artifact
	javaPath := inst.javaPath
	worldOpts := inst.worldOpts
	quota := inst.quota
	port, rconPort := inst.port, inst.rconPort
	inst.state = api.InstanceStateStarting
	inst.lastError = ""
	runCtx, cancel := context.WithCancel(m.ctx)
	inst.runCancel = cancel
	inst.mu.Unlock()

	spec := LaunchSpec{
		InstanceID: inst.id,
		Core:       inst.core,
		Directory:  inst.dir,
		Artifact:   artifact,
		JavaPath:   javaPath,
		Quota:      quota,
		Port:       port,
		RconPort:   rconPort,
		World:      worldOpts,
		JVM:        worldOpts.IsJVM(),
	}
	cmd, err := m.launcher.Command(runCtx, spec)
	if err != nil {
		cancel()
		m.markFailed(inst, err)
		return fmt.Errorf("instance: build command: %w", err)
	}
	if cmd.Dir == "" {
		cmd.Dir = inst.dir
	}
	if len(cmd.Env) == 0 {
		cmd.Env = append(os.Environ(), quota.Env()...)
	}

	logFile, err := os.OpenFile(inst.logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, filePerm)
	if err != nil {
		cancel()
		m.markFailed(inst, err)
		return fmt.Errorf("instance: open console log: %w", err)
	}
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	stdin, err := cmd.StdinPipe()
	if err != nil {
		_ = logFile.Close()
		cancel()
		m.markFailed(inst, err)
		return fmt.Errorf("instance: open console stdin: %w", err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = logFile.Close()
		cancel()
		m.markFailed(inst, err)
		return fmt.Errorf("instance: start process: %w", err)
	}

	done := make(chan struct{})
	inst.mu.Lock()
	inst.cmd = cmd
	inst.stdin = stdin
	inst.pid = cmd.Process.Pid
	inst.state = api.InstanceStateRunning
	inst.startedAt = time.Now().UTC()
	inst.done = done
	inst.mu.Unlock()

	go m.monitor(inst, cmd, logFile, done)
	return nil
}

// monitor waits for the child process and records how it exited.
func (m *Manager) monitor(inst *instance, cmd *exec.Cmd, logFile *os.File, done chan struct{}) {
	err := cmd.Wait()
	_ = logFile.Close()

	inst.mu.Lock()
	pid := inst.pid
	cancel := inst.runCancel
	inst.cmd = nil
	inst.stdin = nil
	inst.pid = 0
	inst.runCancel = nil
	inst.stoppedAt = time.Now().UTC()
	switch {
	case inst.state == api.InstanceStateStopping:
		inst.state = api.InstanceStateStopped
	case err != nil:
		inst.state = api.InstanceStateFailed
		inst.lastError = fmt.Sprintf("process exited: %v", err)
	default:
		inst.state = api.InstanceStateStopped
	}
	inst.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if pid > 0 {
		m.cpu.forget(pid)
	}
	close(done)
}

// stopLocked terminates the process of an instance. When release is set the
// ports are returned to the pool.
func (m *Manager) stopLocked(ctx context.Context, inst *instance, release bool) error {
	inst.mu.Lock()
	cmd, stdin, done := inst.cmd, inst.stdin, inst.done
	running := cmd != nil && cmd.Process != nil
	if running {
		inst.state = api.InstanceStateStopping
	}
	inst.mu.Unlock()

	if running {
		if stdin != nil {
			// A server shuts down cleanly when it reads the stop command.
			_, _ = io.WriteString(stdin, "stop\n")
			_ = stdin.Close()
		}
		select {
		case <-done:
		case <-time.After(m.opts.StopTimeout):
			m.kill(inst)
			waitDone(done, killWait)
		case <-ctx.Done():
			m.kill(inst)
			waitDone(done, killWait)
		}
	}
	if release {
		m.ports.ReleaseOwner(inst.id)
	}
	return nil
}

func waitDone(done <-chan struct{}, timeout time.Duration) {
	select {
	case <-done:
	case <-time.After(timeout):
	}
}

// kill force-terminates the process of an instance.
func (m *Manager) kill(inst *instance) {
	inst.mu.Lock()
	cmd := inst.cmd
	inst.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

// markFailed records an error that happened before the process could run.
func (m *Manager) markFailed(inst *instance, err error) {
	inst.mu.Lock()
	inst.state = api.InstanceStateFailed
	inst.lastError = err.Error()
	inst.mu.Unlock()
}

// view renders the current state of an instance.
func (m *Manager) view(inst *instance) api.InstanceView {
	inst.mu.Lock()
	view := api.InstanceView{
		ID:        inst.id,
		Core:      inst.core,
		Version:   inst.version,
		Build:     inst.build,
		State:     inst.state,
		Port:      inst.port,
		RconPort:  inst.rconPort,
		Directory: inst.dir,
		Seed:      inst.worldOpts.Seed,
		PID:       inst.pid,
		Quota:     inst.quota.View(),
		Error:     inst.lastError,

		LastRestoreMs: inst.restoreMs,
	}
	if inst.pack != nil {
		hosted := *inst.pack
		view.ResourcePack = &hosted
	}
	pid := inst.pid
	startedAt, stoppedAt := inst.startedAt, inst.stoppedAt
	inst.mu.Unlock()

	if !startedAt.IsZero() {
		view.StartedAt = startedAt.Format(time.RFC3339Nano)
	}
	if !stoppedAt.IsZero() {
		view.StoppedAt = stoppedAt.Format(time.RFC3339Nano)
	}
	view.Metrics = m.metrics(pid)
	return view
}

// metrics samples one process. A process that exited between the state read
// and the sample simply reports zero instead of failing the request.
func (m *Manager) metrics(pid int) api.InstanceMetrics {
	if pid <= 0 {
		return api.InstanceMetrics{}
	}
	sample, err := ProcessMetrics(pid)
	if err != nil {
		return api.InstanceMetrics{PID: pid}
	}
	sample.CPUPercent = m.cpu.percent(pid, sample.CPUSeconds, time.Now())
	return sample.View()
}

// lookup finds an instance by id.
func (m *Manager) lookup(id string) (*instance, error) {
	key := strings.ToLower(strings.TrimSpace(id))
	m.mu.Lock()
	defer m.mu.Unlock()
	inst, ok := m.instances[key]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, key)
	}
	return inst, nil
}

// drop removes an instance from the registry.
func (m *Manager) drop(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.instances, id)
}

// worldOptions merges the manager defaults with the request overrides.
func (m *Manager) worldOptions(core string, override *api.WorldOptions) world.DeterministicOptions {
	opts := m.opts.World
	opts.Core = core
	if override != nil {
		if override.Seed != nil {
			opts.Seed = *override.Seed
		}
		if override.WorldName != nil {
			opts.WorldName = *override.WorldName
		}
		if override.RconPassword != nil {
			opts.RconPassword = *override.RconPassword
		}
		if override.OnlineMode != nil {
			opts.OnlineMode = *override.OnlineMode
		}
		if override.SpawnMonsters != nil {
			opts.SpawnMonsters = *override.SpawnMonsters
		}
		if override.SpawnAnimals != nil {
			opts.SpawnAnimals = *override.SpawnAnimals
		}
		if override.SpawnNPCs != nil {
			opts.SpawnNPCs = *override.SpawnNPCs
		}
		if override.GenerateStructures != nil {
			opts.GenerateStructures = *override.GenerateStructures
		}
		if override.WeatherCycle != nil {
			opts.WeatherCycle = *override.WeatherCycle
		}
		if override.MobSpawning != nil {
			opts.MobSpawning = *override.MobSpawning
		}
		if override.RandomTickSpeed != nil {
			opts.RandomTickSpeed = *override.RandomTickSpeed
		}
	}
	return opts.WithDefaults()
}

// deployPayload resolves the bytes of a deploy request.
func (m *Manager) deployPayload(req api.DeployRequest) ([]byte, error) {
	if content := strings.TrimSpace(req.Content); content != "" {
		data, err := base64.StdEncoding.DecodeString(content)
		if err != nil {
			return nil, fmt.Errorf("%w: content is not valid base64: %v", ErrInvalidRequest, err)
		}
		if len(data) == 0 {
			return nil, fmt.Errorf("%w: content is empty", ErrInvalidRequest)
		}
		return data, nil
	}
	if raw := strings.TrimSpace(req.Path); raw != "" {
		abs, err := filepath.Abs(raw)
		if err != nil {
			return nil, fmt.Errorf("%w: resolve %q: %v", ErrInvalidRequest, raw, err)
		}
		if !m.allowedPath(abs) {
			return nil, fmt.Errorf("%w: %s is outside the daemon directories", ErrInvalidRequest, abs)
		}
		data, err := os.ReadFile(abs)
		if err != nil {
			return nil, fmt.Errorf("%w: read %s: %v", ErrInvalidRequest, abs, err)
		}
		if len(data) == 0 {
			return nil, fmt.Errorf("%w: %s is empty", ErrInvalidRequest, abs)
		}
		return data, nil
	}
	return nil, fmt.Errorf("%w: deploy content or path is required", ErrInvalidRequest)
}

// allowedPath reports whether path lives below a directory the daemon owns.
func (m *Manager) allowedPath(path string) bool {
	roots := []string{m.opts.WorkDir}
	if m.opts.CacheDir != "" {
		roots = append(roots, m.opts.CacheDir)
	}
	for _, root := range roots {
		if within(root, path) {
			return true
		}
	}
	return false
}

// sendCommand writes a console command to a running instance.
func (m *Manager) sendCommand(inst *instance, line string) bool {
	inst.mu.Lock()
	defer inst.mu.Unlock()
	if inst.stdin == nil || inst.state != api.InstanceStateRunning {
		return false
	}
	_, err := io.WriteString(inst.stdin, strings.TrimRight(line, "\r\n")+"\n")
	return err == nil
}

// ports returns the ports of the current run.
func (i *instance) ports() (int, int) {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.port, i.rconPort
}

// provisioned returns the state prepare wrote.
func (i *instance) provisioned() (CoreArtifact, string, world.DeterministicOptions) {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.artifact, i.javaPath, i.worldOpts
}

// setProvisioned records the state prepare wrote.
func (i *instance) setProvisioned(worldOpts world.DeterministicOptions, artifact CoreArtifact, javaPath string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.worldOpts = worldOpts
	i.artifact = artifact
	i.javaPath = javaPath
}

// isRunning reports whether the instance currently has a child process.
func (i *instance) isRunning() bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.cmd != nil
}

// validateInstanceID rejects ids that could escape the work directory.
func validateInstanceID(id string) error {
	if !instanceIDPattern.MatchString(id) || strings.Contains(id, "..") {
		return fmt.Errorf("%w: invalid instance id %q", ErrInvalidRequest, id)
	}
	return nil
}

// sanitizeIDPart turns a core name into a safe id prefix.
func sanitizeIDPart(value string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(value)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "inst"
	}
	return b.String()
}

// safeFilename validates a single path component of a deployment.
func safeFilename(name string) (string, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return "", fmt.Errorf("%w: filename is required", ErrInvalidRequest)
	}
	if trimmed == "." || trimmed == ".." || trimmed != filepath.Base(trimmed) ||
		strings.ContainsAny(trimmed, "/"+string(os.PathSeparator)) || strings.ContainsRune(trimmed, 0) {
		return "", fmt.Errorf("%w: invalid filename %q", ErrInvalidRequest, name)
	}
	return trimmed, nil
}

// within reports whether path is root or lives below it.
func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// fileExists reports whether path names an existing regular file.
func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// linkOrCopy provisions src at dst. A hardlink costs nothing and keeps the
// shared cache and the instance directory on one inode; a copy is the fallback
// when the two live on different filesystems.
func linkOrCopy(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), dirPerm); err != nil {
		return fmt.Errorf("instance: prepare %s: %w", filepath.Dir(dst), err)
	}
	if err := os.Remove(dst); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("instance: replace %s: %w", dst, err)
	}
	if err := os.Link(src, dst); err == nil {
		return nil
	}
	return copyFile(src, dst)
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("instance: open %s: %w", src, err)
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, filePerm)
	if err != nil {
		return fmt.Errorf("instance: create %s: %w", dst, err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return fmt.Errorf("instance: copy %s to %s: %w", src, dst, err)
	}
	if err := out.Close(); err != nil {
		return fmt.Errorf("instance: close %s: %w", dst, err)
	}
	return nil
}

// writeFileAtomic stages data next to path and renames it into place, so a
// running server never reads a half-written artifact.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".deploy-*")
	if err != nil {
		return fmt.Errorf("instance: stage %s: %w", path, err)
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("instance: write %s: %w", name, err)
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("instance: chmod %s: %w", name, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("instance: close %s: %w", name, err)
	}
	if err := os.Rename(name, path); err != nil {
		return fmt.Errorf("instance: install %s: %w", path, err)
	}
	return nil
}
