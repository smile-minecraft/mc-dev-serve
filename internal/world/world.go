// Package world generates the deterministic test-world configuration every
// instance starts from and manages the clean snapshot that makes a reset take
// well under a second.
//
// Everything this package writes stays inside the instance directory
// (/work/<instance_id>/): no path it produces ever leaves that tree, so a
// reset on the container tmpfs can never write back into a host bind mount.
package world

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Deterministic world defaults.
const (
	// DefaultSeed is the fixed seed used when the caller does not pick one.
	DefaultSeed = "123456789"
	// DefaultWorldName is the level-name written to server.properties.
	DefaultWorldName = "world"
	// DefaultPort is the game port written when the caller does not pick one.
	DefaultPort = 25565
	// DefaultRconPort is the RCON port written when the caller does not pick one.
	DefaultRconPort = 25575
	// DefaultRconPassword is the RCON password written when none is supplied.
	DefaultRconPassword = "mcdevserve"
	// DefaultDifficulty is the difficulty of a deterministic test world.
	DefaultDifficulty = "normal"
	// DefaultMaxPlayers bounds the player slots of a test world.
	DefaultMaxPlayers = 20
	// DefaultViewDistance keeps chunk loading cheap and repeatable.
	DefaultViewDistance = 6

	// CorePumpkin is the non-JVM core with its own configuration layout.
	CorePumpkin = "pumpkin"

	// EulaFileName is the Mojang EULA acceptance file.
	EulaFileName = "eula.txt"
	// ServerPropertiesName is the JVM server configuration file.
	ServerPropertiesName = "server.properties"
	// ResourcePackKey names the resource pack download URL in
	// server.properties.
	ResourcePackKey = "resource-pack"
	// ResourcePackSHA1Key names the SHA-1 of that resource pack.
	ResourcePackSHA1Key = "resource-pack-sha1"
	// ResourcePackRequiredKey forces clients to download the pack.
	ResourcePackRequiredKey = "resource-pack-required"
	// PumpkinConfigName is the configuration file of the pumpkin core.
	PumpkinConfigName = "pumpkin.toml"
	// DeterministicName records the gamerules applied to a deterministic world.
	DeterministicName = "deterministic.properties"
	// ConfigDirName holds auxiliary per-core configuration.
	ConfigDirName = "config"
	// WorldDirName is the directory the server stores the level in.
	WorldDirName = "world"

	filePerm = 0o644
	dirPerm  = 0o755
)

// Gamerule is one deterministic gamerule, for example doWeatherCycle=false.
type Gamerule struct {
	Name  string
	Value string
}

// Property is one ordered key/value pair of a properties file.
type Property struct {
	Key   string
	Value string
}

// DeterministicOptions describes the deterministic test world of one instance.
//
// The zero value is already deterministic: random spawning and the weather
// cycle are off, the seed is fixed and authentication is disabled. Callers
// override individual fields to relax a setting on purpose.
type DeterministicOptions struct {
	// Core is the game core the world is prepared for. pumpkin selects the
	// non-JVM layout, every other core uses server.properties.
	Core string
	// Seed is the fixed level seed.
	Seed string
	// WorldName is the level-name (and the level directory).
	WorldName string
	// Port is the game port written to the core configuration.
	Port int
	// RconPort is the RCON port written to the core configuration.
	RconPort int
	// RconPassword is the RCON password.
	RconPassword string
	// OnlineMode enables Mojang authentication; off keeps test clients offline.
	OnlineMode bool
	// SpawnMonsters, SpawnAnimals and SpawnNPCs enable random mob spawning.
	SpawnMonsters bool
	SpawnAnimals  bool
	SpawnNPCs     bool
	// GenerateStructures enables world structure generation.
	GenerateStructures bool
	// WeatherCycle enables the doWeatherCycle gamerule.
	WeatherCycle bool
	// MobSpawning enables the doMobSpawning gamerule.
	MobSpawning bool
	// RandomTickSpeed sets randomTickSpeed; zero freezes random block ticks.
	RandomTickSpeed int
	// Difficulty is the server difficulty.
	Difficulty string
	// MaxPlayers is the player slot count.
	MaxPlayers int
	// ViewDistance is the view (and simulation) distance in chunks.
	ViewDistance int
	// ResourcePackURL is the download URL written to resource-pack. Empty
	// leaves the key out of server.properties.
	ResourcePackURL string
	// ResourcePackSHA1 is the lowercase hex SHA-1 of the pack written to
	// resource-pack-sha1.
	ResourcePackSHA1 string
	// RequireResourcePack writes resource-pack-required=true.
	RequireResourcePack bool
}

// WithDefaults fills every unset field with its deterministic default.
func (o DeterministicOptions) WithDefaults() DeterministicOptions {
	o.Core = strings.ToLower(strings.TrimSpace(o.Core))
	if o.Seed == "" {
		o.Seed = DefaultSeed
	}
	if o.WorldName == "" {
		o.WorldName = DefaultWorldName
	}
	if o.Port <= 0 {
		o.Port = DefaultPort
	}
	if o.RconPort <= 0 {
		o.RconPort = DefaultRconPort
	}
	if o.RconPassword == "" {
		o.RconPassword = DefaultRconPassword
	}
	if o.Difficulty == "" {
		o.Difficulty = DefaultDifficulty
	}
	if o.MaxPlayers <= 0 {
		o.MaxPlayers = DefaultMaxPlayers
	}
	if o.ViewDistance <= 0 {
		o.ViewDistance = DefaultViewDistance
	}
	if o.RandomTickSpeed < 0 {
		o.RandomTickSpeed = 0
	}
	return o
}

// WithResourcePack returns a copy of the options hosting one resource pack.
// An empty URL leaves the pack keys out of the generated configuration.
func (o DeterministicOptions) WithResourcePack(url, sha1 string, required bool) DeterministicOptions {
	o.ResourcePackURL = strings.TrimSpace(url)
	o.ResourcePackSHA1 = strings.ToLower(strings.TrimSpace(sha1))
	o.RequireResourcePack = required
	return o
}

// WithPorts returns a copy of the options pinned to the given ports.
func (o DeterministicOptions) WithPorts(port, rconPort int) DeterministicOptions {
	o = o.WithDefaults()
	if port > 0 {
		o.Port = port
	}
	if rconPort > 0 {
		o.RconPort = rconPort
	}
	return o
}

// IsJVM reports whether the core runs on the JVM and therefore uses
// server.properties.
func (o DeterministicOptions) IsJVM() bool {
	return strings.ToLower(strings.TrimSpace(o.Core)) != CorePumpkin
}

// Gamerules returns the gamerules that keep a test world deterministic.
func (o DeterministicOptions) Gamerules() []Gamerule {
	o = o.WithDefaults()
	return []Gamerule{
		{Name: "doWeatherCycle", Value: strconv.FormatBool(o.WeatherCycle)},
		{Name: "doMobSpawning", Value: strconv.FormatBool(o.MobSpawning)},
		{Name: "doFireTick", Value: "false"},
		{Name: "randomTickSpeed", Value: strconv.Itoa(o.RandomTickSpeed)},
	}
}

// ServerProperties returns the deterministic server.properties entries sorted
// by key so the generated file is byte-for-byte stable.
func (o DeterministicOptions) ServerProperties() []Property {
	o = o.WithDefaults()
	props := []Property{
		{Key: "broadcast-rcon-to-ops", Value: "false"},
		{Key: "difficulty", Value: o.Difficulty},
		{Key: "enable-command-block", Value: "false"},
		{Key: "enable-rcon", Value: "true"},
		{Key: "generate-structures", Value: strconv.FormatBool(o.GenerateStructures)},
		{Key: "level-name", Value: o.WorldName},
		{Key: "level-seed", Value: o.Seed},
		{Key: "max-players", Value: strconv.Itoa(o.MaxPlayers)},
		{Key: "max-tick-time", Value: "-1"},
		{Key: "motd", Value: "mc-dev-serve deterministic test world"},
		{Key: "online-mode", Value: strconv.FormatBool(o.OnlineMode)},
		{Key: "rcon.password", Value: o.RconPassword},
		{Key: "rcon.port", Value: strconv.Itoa(o.RconPort)},
		{Key: "server-port", Value: strconv.Itoa(o.Port)},
		{Key: "simulation-distance", Value: strconv.Itoa(o.ViewDistance)},
		{Key: "spawn-animals", Value: strconv.FormatBool(o.SpawnAnimals)},
		{Key: "spawn-monsters", Value: strconv.FormatBool(o.SpawnMonsters)},
		{Key: "spawn-npcs", Value: strconv.FormatBool(o.SpawnNPCs)},
		{Key: "view-distance", Value: strconv.Itoa(o.ViewDistance)},
		{Key: "white-list", Value: "false"},
	}
	if o.ResourcePackURL != "" {
		props = append(props, Property{Key: ResourcePackKey, Value: o.ResourcePackURL})
		if o.ResourcePackSHA1 != "" {
			props = append(props, Property{Key: ResourcePackSHA1Key, Value: o.ResourcePackSHA1})
		}
		if o.RequireResourcePack {
			props = append(props, Property{Key: ResourcePackRequiredKey, Value: "true"})
		}
	}
	sort.Slice(props, func(i, j int) bool { return props[i].Key < props[j].Key })
	return props
}

// Eula returns the contents of eula.txt with the EULA accepted.
func (o DeterministicOptions) Eula() string {
	return "# Generated by mc-dev-serve: a test world accepts the Minecraft EULA.\neula=true\n"
}

// DeterministicProperties returns the manifest that records the seed and the
// gamerules of this world. The daemon replays the gamerules over the server
// console, and the file keeps the intent visible next to the world itself.
func (o DeterministicOptions) DeterministicProperties() string {
	o = o.WithDefaults()
	var b strings.Builder
	b.WriteString("# Generated by mc-dev-serve: deterministic test world.\n")
	b.WriteString("seed=" + o.Seed + "\n")
	for _, rule := range o.Gamerules() {
		b.WriteString("gamerule." + rule.Name + "=" + rule.Value + "\n")
	}
	return b.String()
}

// ConsoleCommands returns the console commands that apply the deterministic
// gamerules to a running server.
func (o DeterministicOptions) ConsoleCommands() []string {
	rules := o.Gamerules()
	out := make([]string, 0, len(rules))
	for _, rule := range rules {
		out = append(out, fmt.Sprintf("gamerule %s %s", rule.Name, rule.Value))
	}
	return out
}

// PumpkinConfig returns the pumpkin.toml written for the non-JVM core. It
// carries the game port and the world directory so one instance directory can
// hold several isolated worlds side by side.
func (o DeterministicOptions) PumpkinConfig() string {
	o = o.WithDefaults()
	var b strings.Builder
	b.WriteString("# Generated by mc-dev-serve: deterministic test world for the pumpkin core.\n")
	b.WriteString("[server]\n")
	b.WriteString("port = " + strconv.Itoa(o.Port) + "\n")
	b.WriteString("max_players = " + strconv.Itoa(o.MaxPlayers) + "\n")
	b.WriteString("view_distance = " + strconv.Itoa(o.ViewDistance) + "\n")
	b.WriteString("online_mode = " + strconv.FormatBool(o.OnlineMode) + "\n")
	b.WriteString("\n[world]\n")
	b.WriteString("directory = \"" + o.WorldName + "\"\n")
	b.WriteString("name = \"" + o.WorldName + "\"\n")
	b.WriteString("seed = " + strconv.Quote(o.Seed) + "\n")
	b.WriteString("difficulty = \"" + o.Difficulty + "\"\n")
	b.WriteString("generate_structures = " + strconv.FormatBool(o.GenerateStructures) + "\n")
	b.WriteString("spawn_monsters = " + strconv.FormatBool(o.SpawnMonsters) + "\n")
	b.WriteString("spawn_animals = " + strconv.FormatBool(o.SpawnAnimals) + "\n")
	b.WriteString("spawn_npcs = " + strconv.FormatBool(o.SpawnNPCs) + "\n")
	b.WriteString("weather_cycle = " + strconv.FormatBool(o.WeatherCycle) + "\n")
	b.WriteString("mob_spawning = " + strconv.FormatBool(o.MobSpawning) + "\n")
	b.WriteString("random_tick_speed = " + strconv.Itoa(o.RandomTickSpeed) + "\n")
	b.WriteString("\n[logging]\n")
	b.WriteString("level = \"info\"\n")
	return b.String()
}

// Apply writes the deterministic configuration of this world into dir and
// returns the absolute paths it wrote. It is idempotent: applying the same
// options twice leaves the directory in the same state.
func (o DeterministicOptions) Apply(dir string) ([]string, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("world: instance directory is required")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("world: resolve %q: %w", dir, err)
	}
	o = o.WithDefaults()
	if err := os.MkdirAll(abs, dirPerm); err != nil {
		return nil, fmt.Errorf("world: prepare %s: %w", abs, err)
	}

	writes := make(map[string]string, 4)
	if o.IsJVM() {
		writes[filepath.Join(abs, ServerPropertiesName)] = renderProperties(o.ServerProperties())
		writes[filepath.Join(abs, EulaFileName)] = o.Eula()
	} else {
		writes[filepath.Join(abs, PumpkinConfigName)] = o.PumpkinConfig()
	}
	writes[filepath.Join(abs, ConfigDirName, DeterministicName)] = o.DeterministicProperties()

	paths := make([]string, 0, len(writes))
	for path := range writes {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		if err := os.MkdirAll(filepath.Dir(path), dirPerm); err != nil {
			return nil, fmt.Errorf("world: prepare %s: %w", filepath.Dir(path), err)
		}
		if err := os.WriteFile(path, []byte(writes[path]), filePerm); err != nil {
			return nil, fmt.Errorf("world: write %s: %w", path, err)
		}
	}
	return paths, nil
}

func renderProperties(props []Property) string {
	var b strings.Builder
	b.WriteString("# Generated by mc-dev-serve: deterministic test world.\n")
	for _, prop := range props {
		b.WriteString(prop.Key + "=" + prop.Value + "\n")
	}
	return b.String()
}
