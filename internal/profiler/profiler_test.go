package profiler

import (
	"math"
	"reflect"
	"strings"
	"testing"
)

func TestComputeMSPTPercentiles(t *testing.T) {
	stats := ComputeMSPT([]float64{50, 10, 30, 20, 40})
	want := MSPTStats{P50: 30, P95: 50, P99: 50, Max: 50, Avg: 30, Samples: 5}
	if stats != want {
		t.Fatalf("ComputeMSPT = %+v, want %+v", stats, want)
	}
}

func TestComputeMSPTExactPercentiles(t *testing.T) {
	samples := make([]float64, 0, 100)
	for i := 1; i <= 100; i++ {
		samples = append(samples, float64(i))
	}
	stats := ComputeMSPT(samples)
	if stats.P50 != 50 || stats.P95 != 95 || stats.P99 != 99 || stats.Max != 100 {
		t.Fatalf("percentiles = %+v, want p50=50 p95=95 p99=99 max=100", stats)
	}
	if stats.Avg != 50.5 || stats.Samples != 100 {
		t.Fatalf("avg = %v samples = %d, want 50.5 and 100", stats.Avg, stats.Samples)
	}
}

func TestComputeMSPTRejectsInvalidSamples(t *testing.T) {
	if stats := ComputeMSPT(nil); stats != (MSPTStats{}) {
		t.Fatalf("ComputeMSPT(nil) = %+v, want the zero stats", stats)
	}
	stats := ComputeMSPT([]float64{math.NaN(), -3, math.Inf(1), 12, 18})
	if stats.Samples != 2 || stats.P50 != 12 || stats.Max != 18 {
		t.Fatalf("ComputeMSPT = %+v, want only the two valid samples", stats)
	}
}

func TestParseSparkMSPTFromTPSText(t *testing.T) {
	text := strings.Join([]string{
		"TPS from last 5s, 1m, 5m:",
		" * 20.0, 20.0, 19.9",
		"Tick durations (min/med/95%ile/max ms) from last 5s, 1m:",
		" * 1.25/3.5/6.75/12.5; 1.1/2.9/5.0/9.0",
	}, "\n")
	stats, ok := ParseSparkMSPT(text)
	if !ok {
		t.Fatalf("ParseSparkMSPT found no tick duration in %q", text)
	}
	if stats.P50 != 3.5 || stats.P95 != 6.75 || stats.Max != 12.5 {
		t.Fatalf("stats = %+v, want p50=3.5 p95=6.75 max=12.5", stats)
	}
}

func TestParseSparkMSPTFromKeyValues(t *testing.T) {
	text := strings.Join([]string{
		"spark healthreport",
		"MSPT P50: 12.5 ms",
		"MSPT P95: 18.0 ms",
		"MSPT P99: 41.5 ms",
		"max: 60.0",
		"avg: 11.25",
		"samples: 2400",
	}, "\n")
	stats, ok := ParseSparkMSPT(text)
	if !ok {
		t.Fatalf("ParseSparkMSPT found no tick duration in %q", text)
	}
	want := MSPTStats{P50: 12.5, P95: 18, P99: 41.5, Max: 60, Avg: 11.25, Samples: 2400}
	if stats != want {
		t.Fatalf("stats = %+v, want %+v", stats, want)
	}
}

func TestParseSparkMSPTFromJSON(t *testing.T) {
	text := `{"metadata":{"name":"spark"},"mspt":{"p50":9.5,"p95":14.25,"p99":22.5,"max":38.0,"avg":10.0,"samples":1200}}`
	stats, ok := ParseSparkMSPT(text)
	if !ok {
		t.Fatalf("ParseSparkMSPT found no tick duration in %q", text)
	}
	want := MSPTStats{P50: 9.5, P95: 14.25, P99: 22.5, Max: 38, Avg: 10, Samples: 1200}
	if stats != want {
		t.Fatalf("stats = %+v, want %+v", stats, want)
	}
}

func TestParseSparkMSPTWithoutTickData(t *testing.T) {
	for _, text := range []string{"", "   ", "TPS from last 5s: 20.0", `{"tps":20.0}`, "spark profiler started"} {
		if stats, ok := ParseSparkMSPT(text); ok {
			t.Fatalf("ParseSparkMSPT(%q) = %+v, want no tick duration", text, stats)
		}
	}
}

func TestComputeMemoryTrend(t *testing.T) {
	trend := ComputeMemoryTrend([]float64{512, 640.5, 700, 640.5, 704})
	want := MemoryTrend{StartMB: 512, PeakMB: 704, EndMB: 704, DeltaMB: 192, Samples: 5}
	if trend != want {
		t.Fatalf("ComputeMemoryTrend = %+v, want %+v", trend, want)
	}
	if empty := ComputeMemoryTrend(nil); empty != (MemoryTrend{}) {
		t.Fatalf("ComputeMemoryTrend(nil) = %+v, want the zero trend", empty)
	}
	shrinking := ComputeMemoryTrend([]float64{800, 600})
	if shrinking.DeltaMB != -200 {
		t.Fatalf("delta = %v, want -200", shrinking.DeltaMB)
	}
}

func TestParseSparkHotspotsFromText(t *testing.T) {
	text := strings.Join([]string{
		"Spark flame summary:",
		"  net.minecraft.server.level.ServerLevel.tick 23.45% 40.12% (1234 samples)",
		"  net.minecraft.world.entity.Entity.tick 11.2% 18.0% (600 samples)",
		"  io.papermc.paper.threadedregions.RegionizedServer.tick 3.0% (120 samples)",
		"TPS from last 5s: 20.0",
	}, "\n")
	hotspots := ParseSparkHotspots(text, 2)
	if len(hotspots) != 2 {
		t.Fatalf("hotspots = %d, want the Top-2 of three", len(hotspots))
	}
	if hotspots[0].Method != "net.minecraft.server.level.ServerLevel.tick" {
		t.Fatalf("first hotspot = %q, want the hottest method", hotspots[0].Method)
	}
	if hotspots[0].SelfPercent != 23.45 || hotspots[0].TotalPercent != 40.12 || hotspots[0].Samples != 1234 {
		t.Fatalf("first hotspot = %+v, want self 23.45 total 40.12 samples 1234", hotspots[0])
	}
	if hotspots[0].Source != SourceSpark {
		t.Fatalf("source = %q, want %q", hotspots[0].Source, SourceSpark)
	}
	if hotspots[1].Method != "net.minecraft.world.entity.Entity.tick" {
		t.Fatalf("second hotspot = %q", hotspots[1].Method)
	}
	all := ParseSparkHotspots(text, 0)
	if len(all) != 3 {
		t.Fatalf("default Top-N returned %d hotspots, want 3", len(all))
	}
	if all[2].TotalPercent != 3 {
		t.Fatalf("single percentage hotspot = %+v, want total 3", all[2])
	}
}

func TestParseSparkHotspotsFromJSON(t *testing.T) {
	text := `{"data":{"children":[{"method":"a.B.c","self":4.5,"total":9.0,"samples":45},{"class":"x.Y","method":"d","selfPercent":12.5,"totalPercent":30.0,"samples":125}]}}`
	hotspots := ParseSparkHotspots(text, 10)
	if len(hotspots) != 2 {
		t.Fatalf("hotspots = %+v, want two", hotspots)
	}
	if hotspots[0].Method != "x.Y.d" || hotspots[0].SelfPercent != 12.5 || hotspots[0].TotalPercent != 30 {
		t.Fatalf("first hotspot = %+v, want the class qualified method with 12.5/30", hotspots[0])
	}
	if hotspots[1].Method != "a.B.c" || hotspots[1].SelfPercent != 4.5 {
		t.Fatalf("second hotspot = %+v", hotspots[1])
	}
}

func TestParseSparkHotspotsWithoutData(t *testing.T) {
	for _, text := range []string{"", "spark profiler started", `{"metadata":{"name":"spark"}}`} {
		if hotspots := ParseSparkHotspots(text, 5); len(hotspots) != 0 {
			t.Fatalf("ParseSparkHotspots(%q) = %+v, want none", text, hotspots)
		}
	}
}

func TestParseJFRHotspotsFromSampleBlocks(t *testing.T) {
	text := strings.Join([]string{
		"jdk.ExecutionSample {",
		"  startTime = 12:00:00.000",
		"  stackTrace = [",
		"    net.minecraft.server.MinecraftServer.tickServer(MinecraftServer.java:1234)",
		"    net.minecraft.server.MinecraftServer.runServer(MinecraftServer.java:1000)",
		"  ]",
		"}",
		"jdk.ExecutionSample {",
		"  stackTrace = [",
		"    net.minecraft.server.MinecraftServer.tickServer(MinecraftServer.java:1234)",
		"    net.minecraft.world.level.Level.tick(Level.java:42)",
		"  ]",
		"}",
		"jdk.ExecutionSample {",
		"  stackTrace = [",
		"    net.minecraft.world.level.Level.tick(Level.java:42)",
		"  ]",
		"}",
	}, "\n")
	hotspots := ParseJFRHotspots(text, 10)
	if len(hotspots) != 2 {
		t.Fatalf("hotspots = %+v, want two methods", hotspots)
	}
	if hotspots[0].Method != "net.minecraft.server.MinecraftServer.tickServer" {
		t.Fatalf("first hotspot = %q, want the most sampled method", hotspots[0].Method)
	}
	if hotspots[0].Samples != 2 || hotspots[0].SelfPercent != 66.67 {
		t.Fatalf("first hotspot = %+v, want 2 samples and 66.67 self", hotspots[0])
	}
	if hotspots[0].TotalPercent != 66.67 || hotspots[0].Source != SourceJFR {
		t.Fatalf("first hotspot = %+v, want a jfr source with 66.67 total", hotspots[0])
	}
	if hotspots[1].Method != "net.minecraft.world.level.Level.tick" || hotspots[1].Samples != 1 {
		t.Fatalf("second hotspot = %+v", hotspots[1])
	}
	if top := ParseJFRHotspots(text, 1); len(top) != 1 {
		t.Fatalf("Top-1 returned %d hotspots", len(top))
	}
}

func TestParseJFRHotspotsFromJSON(t *testing.T) {
	text := `{"events":[{"method":"net.minecraft.server.MinecraftServer.tickServer","selfPercent":48.5,"totalPercent":92.0,"samples":985}]}`
	hotspots := ParseJFRHotspots(text, 0)
	if len(hotspots) != 1 {
		t.Fatalf("hotspots = %+v, want one", hotspots)
	}
	want := Hotspot{
		Method:       "net.minecraft.server.MinecraftServer.tickServer",
		SelfPercent:  48.5,
		TotalPercent: 92,
		Samples:      985,
		Source:       SourceJFR,
	}
	if hotspots[0] != want {
		t.Fatalf("hotspot = %+v, want %+v", hotspots[0], want)
	}
}

func TestParseJFRHotspotsFromSummary(t *testing.T) {
	text := strings.Join([]string{
		"jfr summary recording.jfr",
		"",
		" EVENT NAME                              COUNT",
		" jdk.ExecutionSample                     1,234",
		" jdk.GarbageCollection                  42",
	}, "\n")
	hotspots := ParseJFRHotspots(text, 5)
	if len(hotspots) != 2 {
		t.Fatalf("hotspots = %+v, want two events", hotspots)
	}
	if hotspots[0].Method != "jdk.ExecutionSample" || hotspots[0].Samples != 1234 {
		t.Fatalf("first hotspot = %+v, want the sample event with 1234 samples", hotspots[0])
	}
	if hotspots[0].SelfPercent != 96.71 {
		t.Fatalf("self = %v, want 96.71", hotspots[0].SelfPercent)
	}
}

func TestParseJFRHotspotsWithoutData(t *testing.T) {
	for _, text := range []string{"", "jfr summary recording.jfr", "jdk.ExecutionSample { stackTrace = [ ] }"} {
		if hotspots := ParseJFRHotspots(text, 5); len(hotspots) != 0 {
			t.Fatalf("ParseJFRHotspots(%q) = %+v, want none", text, hotspots)
		}
	}
}

func TestExtractFoliaExceptions(t *testing.T) {
	logText := strings.Join([]string{
		"[12:00:00] [Server thread/INFO]: Starting minecraft server",
		"[12:00:01] [Region Scheduler Thread #0/ERROR]: java.lang.IllegalStateException: Thread failed main thread check: Cannot add entity",
		"[12:00:01] [Region Scheduler Thread #0/ERROR]: \tat java.base/java.util.Objects.requireNonNull(Objects.java:233)",
		"[12:00:01] [Region Scheduler Thread #0/ERROR]: \tat io.papermc.paper.threadedregions.RegionizedServer.checkMainThread(RegionizedServer.java:147)",
		"[12:00:02] [Region Scheduler Thread #0/ERROR]: java.lang.IllegalStateException: Thread failed main thread check: Cannot add entity",
		"[12:00:02] [Region Scheduler Thread #0/ERROR]: \tat io.papermc.paper.threadedregions.RegionizedServer.checkMainThread(RegionizedServer.java:147)",
		"[12:00:03] [Server thread/WARN]: java.lang.UnsupportedOperationException: Asynchronously accessing the world of another region",
		"[12:00:03] [Server thread/WARN]: \tat io.papermc.paper.threadedregions.RegionizedWorldData.getData(RegionizedWorldData.java:88)",
		"[12:00:04] [Region Scheduler Thread #1/WARN]: Not executing on the region tick thread",
	}, "\n")

	exceptions := ExtractFoliaExceptions(logText, 10)
	if len(exceptions) != 3 {
		t.Fatalf("exceptions = %+v, want three distinct findings", exceptions)
	}
	first := exceptions[0]
	if first.Kind != FoliaKindMainThreadCheck || first.Count != 2 {
		t.Fatalf("first exception = %+v, want a main-thread-check repeated twice", first)
	}
	if first.Thread != "Region Scheduler Thread #0" {
		t.Fatalf("thread = %q, want the region scheduler thread", first.Thread)
	}
	if first.File != "RegionizedServer.java" || first.Line != 147 {
		t.Fatalf("location = %s:%d, want RegionizedServer.java:147", first.File, first.Line)
	}
	if first.Message == "" {
		t.Fatalf("message is empty: %+v", first)
	}
	kinds := map[string]FoliaException{}
	for _, exception := range exceptions {
		kinds[exception.Kind] = exception
	}
	async, ok := kinds[FoliaKindAsyncAccess]
	if !ok {
		t.Fatalf("the asynchronous access was not reported: %+v", exceptions)
	}
	if async.File != "RegionizedWorldData.java" || async.Line != 88 {
		t.Fatalf("async location = %s:%d, want RegionizedWorldData.java:88", async.File, async.Line)
	}
	if _, ok := kinds[FoliaKindRegionThread]; !ok {
		t.Fatalf("the tick thread violation was not reported: %+v", exceptions)
	}
}

func TestExtractFoliaExceptionsTopNAndEmpty(t *testing.T) {
	logText := strings.Join([]string{
		"[12:00:01] [Server thread/ERROR]: java.lang.IllegalStateException: Thread failed main thread check: one",
		"[12:00:02] [Server thread/ERROR]: java.lang.IllegalStateException: Thread failed main thread check: two",
	}, "\n")
	if top := ExtractFoliaExceptions(logText, 1); len(top) != 1 {
		t.Fatalf("Top-1 returned %d findings", len(top))
	}
	if all := ExtractFoliaExceptions(logText, 0); len(all) != 2 {
		t.Fatalf("unbounded extraction returned %d findings, want 2", len(all))
	}
	clean := strings.Join([]string{
		"[12:00:00] [Server thread/INFO]: Starting minecraft server",
		"[12:00:00] [Server thread/INFO]: Done (1.234s)!",
	}, "\n")
	if found := ExtractFoliaExceptions(clean, 10); len(found) != 0 {
		t.Fatalf("a clean log reported %+v", found)
	}
}

func TestFoliaRegionOwnershipKind(t *testing.T) {
	logText := "[12:00:00] [Server thread/ERROR]: java.lang.UnsupportedOperationException: Cannot modify block outside of its region"
	found := ExtractFoliaExceptions(logText, 5)
	if len(found) != 1 || found[0].Kind != FoliaKindRegionOwnership {
		t.Fatalf("findings = %+v, want one region-ownership violation", found)
	}
}

func TestHotspotSourcesAreDistinct(t *testing.T) {
	if SourceSpark == SourceJFR {
		t.Fatal("the spark and jfr sources must differ")
	}
	empty := ParseSparkHotspots("", 3)
	if !reflect.DeepEqual(empty, []Hotspot{}) {
		t.Fatalf("empty spark report = %#v, want an empty list", empty)
	}
}
