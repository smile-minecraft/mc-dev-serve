package diagnostics

import (
	"strings"
	"testing"
)

// lines joins a sample log with newlines.
func lines(rows ...string) string {
	return strings.Join(rows, "\n")
}

func TestParseGradleKotlinErrors(t *testing.T) {
	text := lines(
		"> Task :compileKotlin FAILED",
		"e: file:///work/proj/src/main/kotlin/com/example/Foo.kt:42:13: Unresolved reference: bar",
		"e: file:///work/proj/src/main/kotlin/com/example/Foo.kt:42:13: Unresolved reference: bar",
		"w: file:///work/proj/src/main/kotlin/com/example/Foo.kt:7:1: Unused import",
		"BUILD FAILED in 3s",
	)
	summary := Parse(text, Options{})
	if len(summary.Diagnostics) != 2 {
		t.Fatalf("diagnostics = %+v", summary.Diagnostics)
	}
	first := summary.Diagnostics[0]
	if first.Kind != KindGradle || first.Severity != SeverityError {
		t.Fatalf("first = %+v", first)
	}
	if first.File != "/work/proj/src/main/kotlin/com/example/Foo.kt" || first.Line != 42 || first.Column != 13 {
		t.Fatalf("location = %s:%d:%d", first.File, first.Line, first.Column)
	}
	if first.Summary != "Unresolved reference: bar" {
		t.Fatalf("summary = %q", first.Summary)
	}
	if first.Count != 2 {
		t.Fatalf("count = %d, want the repeated error merged", first.Count)
	}
	if summary.Diagnostics[1].Severity != SeverityWarning {
		t.Fatalf("warnings must rank after errors: %+v", summary.Diagnostics[1])
	}
	if summary.TotalLines != 5 {
		t.Fatalf("totalLines = %d", summary.TotalLines)
	}
}

func TestParseGradleJavacError(t *testing.T) {
	text := lines(
		"> Task :compileJava FAILED",
		"/work/proj/src/main/java/com/example/Bar.java:42: error: cannot find symbol",
		"        Baz.baz();",
		"  symbol:   variable Baz",
	)
	summary := Parse(text, Options{})
	if len(summary.Diagnostics) != 1 {
		t.Fatalf("diagnostics = %+v", summary.Diagnostics)
	}
	diag := summary.Diagnostics[0]
	if diag.Kind != KindGradle || diag.File != "/work/proj/src/main/java/com/example/Bar.java" {
		t.Fatalf("diagnostic = %+v", diag)
	}
	if diag.Line != 42 || diag.Summary != "cannot find symbol" {
		t.Fatalf("diagnostic = %+v", diag)
	}
}

func TestParseMavenErrors(t *testing.T) {
	text := lines(
		"[INFO] --- maven-compiler-plugin:3.11.0:compile (default-compile) @ demo ---",
		"[ERROR] /work/proj/src/main/java/com/example/Bar.java:[42,13] cannot find symbol",
		"[WARNING] /work/proj/src/main/java/com/example/Bar.java:[7,8] deprecated api",
		"[ERROR] Failed to execute goal org.apache.maven.plugins:maven-compiler-plugin:3.11.0:compile",
		"[INFO] BUILD FAILURE",
	)
	summary := Parse(text, Options{})
	if len(summary.Diagnostics) != 3 {
		t.Fatalf("diagnostics = %+v", summary.Diagnostics)
	}
	first := summary.Diagnostics[0]
	if first.Kind != KindMaven || first.File != "/work/proj/src/main/java/com/example/Bar.java" {
		t.Fatalf("first = %+v", first)
	}
	if first.Line != 42 || first.Column != 13 || first.Summary != "cannot find symbol" {
		t.Fatalf("first = %+v", first)
	}
	last := summary.Diagnostics[len(summary.Diagnostics)-1]
	if last.Severity != SeverityWarning {
		t.Fatalf("warnings must rank after errors: %+v", last)
	}
	if summary.Counts[string(KindMaven)] != 3 {
		t.Fatalf("counts = %+v", summary.Counts)
	}
}

func TestParseCargoErrors(t *testing.T) {
	text := lines(
		"   Compiling demo v0.1.0 (/work/proj)",
		"error[E0308]: mismatched types",
		" --> src/main.rs:42:13",
		"  |",
		"42 |     let x: u32 = 1;",
		"error: could not compile demo (bin demo) due to 1 previous error",
	)
	summary := Parse(text, Options{})
	if len(summary.Diagnostics) != 2 {
		t.Fatalf("diagnostics = %+v", summary.Diagnostics)
	}
	first := summary.Diagnostics[0]
	if first.Kind != KindCargo || first.File != "src/main.rs" || first.Line != 42 || first.Column != 13 {
		t.Fatalf("first = %+v", first)
	}
	if first.Summary != "E0308: mismatched types" {
		t.Fatalf("summary = %q", first.Summary)
	}
	second := summary.Diagnostics[1]
	if second.Kind != KindCargo || second.File != "" {
		t.Fatalf("second = %+v", second)
	}
}

func TestParseJavaStacktrace(t *testing.T) {
	text := lines(
		"[12:00:00] [Server thread/ERROR]: Encountered an unexpected exception",
		"java.lang.NullPointerException: Cannot invoke String.length() because s is null",
		"\tat com.example.plugin.TickHandler.run(TickHandler.java:42)",
		"\tat net.minecraft.server.MinecraftServer.tickServer(MinecraftServer.java:1234)",
		"\tat java.base/java.lang.Thread.run(Thread.java:833)",
		"Caused by: java.lang.IllegalStateException: world is closed",
		"\tat com.example.plugin.WorldState.get(WorldState.java:88)",
		"\t... 12 more",
	)
	summary := Parse(text, Options{})
	if len(summary.Diagnostics) != 2 {
		t.Fatalf("diagnostics = %+v", summary.Diagnostics)
	}
	first := summary.Diagnostics[0]
	if first.Kind != KindJava || first.Severity != SeverityError {
		t.Fatalf("first = %+v", first)
	}
	if first.File != "TickHandler.java" || first.Line != 42 {
		t.Fatalf("first location = %s:%d", first.File, first.Line)
	}
	if first.Summary != "java.lang.NullPointerException: Cannot invoke String.length() because s is null" {
		t.Fatalf("summary = %q", first.Summary)
	}
	if len(first.Frames) != 2 {
		t.Fatalf("frames = %+v, want the JDK frame dropped", first.Frames)
	}
	if first.Frames[1].Class != "net.minecraft.server.MinecraftServer" || first.Frames[1].Method != "tickServer" {
		t.Fatalf("frames = %+v", first.Frames)
	}
	cause := summary.Diagnostics[1]
	if cause.File != "WorldState.java" || cause.Line != 88 {
		t.Fatalf("cause = %+v", cause)
	}
	if cause.Summary != "java.lang.IllegalStateException: world is closed" {
		t.Fatalf("cause summary = %q", cause.Summary)
	}
}

func TestParseJavaThreadHeaderAndFrameLimit(t *testing.T) {
	text := lines(
		"Exception in thread \"main\" java.lang.IllegalArgumentException: bad tick",
		"\tat com.example.A.one(A.java:1)",
		"\tat com.example.A.two(A.java:2)",
		"\tat com.example.A.three(A.java:3)",
	)
	summary := Parse(text, Options{MaxFrames: 2})
	if len(summary.Diagnostics) != 1 {
		t.Fatalf("diagnostics = %+v", summary.Diagnostics)
	}
	diag := summary.Diagnostics[0]
	if len(diag.Frames) != 2 {
		t.Fatalf("frames = %d, want the configured limit", len(diag.Frames))
	}
	if diag.File != "A.java" || diag.Line != 1 {
		t.Fatalf("location = %s:%d", diag.File, diag.Line)
	}
	if diag.Summary != "java.lang.IllegalArgumentException: bad tick" {
		t.Fatalf("summary = %q", diag.Summary)
	}
}

func TestParseRustPanic(t *testing.T) {
	text := lines(
		"thread 'main' panicked at src/foo.rs:42:5:",
		"index out of bounds: the len is 3 but the index is 5",
		"note: run with RUST_BACKTRACE=1 to display a backtrace",
	)
	summary := Parse(text, Options{})
	if len(summary.Diagnostics) != 1 {
		t.Fatalf("diagnostics = %+v", summary.Diagnostics)
	}
	diag := summary.Diagnostics[0]
	if diag.Kind != KindRust || diag.Severity != SeverityError {
		t.Fatalf("diagnostic = %+v", diag)
	}
	if diag.File != "src/foo.rs" || diag.Line != 42 || diag.Column != 5 {
		t.Fatalf("location = %s:%d:%d", diag.File, diag.Line, diag.Column)
	}
	if diag.Summary != "panic in thread 'main': index out of bounds: the len is 3 but the index is 5" {
		t.Fatalf("summary = %q", diag.Summary)
	}
}

func TestParseRustPanicLegacyFormat(t *testing.T) {
	text := lines(
		"thread worker panicked at called Option::unwrap() on a None value, src/net.rs:17:9",
	)
	summary := Parse(text, Options{})
	if len(summary.Diagnostics) != 0 {
		t.Fatalf("diagnostics = %+v, want none without the quoted message", summary.Diagnostics)
	}

	quoted := lines(
		"thread 'worker' panicked at 'called Option::unwrap() on a None value', src/net.rs:17:9",
	)
	summary = Parse(quoted, Options{})
	if len(summary.Diagnostics) != 1 {
		t.Fatalf("diagnostics = %+v", summary.Diagnostics)
	}
	diag := summary.Diagnostics[0]
	if diag.Kind != KindRust || diag.File != "src/net.rs" || diag.Line != 17 || diag.Column != 9 {
		t.Fatalf("diagnostic = %+v", diag)
	}
	if diag.Summary != "panic in thread 'worker': called Option::unwrap() on a None value" {
		t.Fatalf("summary = %q", diag.Summary)
	}
}

func TestParseWatchdogReport(t *testing.T) {
	text := lines(
		"[12:00:00] [Server thread/WARN]: A single server tick took 60.00 seconds (should be max 0.05)",
		"[12:00:00] [Server thread/WARN]: Considering it to be crashed, server will forcibly shutdown.",
		"[12:00:00] [Server thread/WARN]: Server thread dump (Look for the stuck thread below):",
		"\"Server thread\" #12 prio=5 os_prio=0 tid=0x0000 nid=0x1 runnable",
		"\tat net.minecraft.server.MinecraftServer.tickServer(MinecraftServer.java:1234)",
		"\tat com.example.plugin.LaggyTask.run(LaggyTask.java:77)",
		"\tat java.base/java.lang.Thread.run(Thread.java:833)",
	)
	summary := Parse(text, Options{})
	if len(summary.Diagnostics) != 1 {
		t.Fatalf("diagnostics = %+v", summary.Diagnostics)
	}
	diag := summary.Diagnostics[0]
	if diag.Kind != KindWatchdog || diag.Severity != SeverityError {
		t.Fatalf("diagnostic = %+v", diag)
	}
	if diag.Summary != "A single server tick took 60.00 seconds" {
		t.Fatalf("summary = %q", diag.Summary)
	}
	if len(diag.Frames) != 2 {
		t.Fatalf("frames = %+v, want the stuck frames without the JDK frame", diag.Frames)
	}
	if diag.File != "MinecraftServer.java" || diag.Line != 1234 {
		t.Fatalf("stuck location = %s:%d", diag.File, diag.Line)
	}
}

func TestParseCompressesNoise(t *testing.T) {
	rows := make([]string, 0, 200)
	for i := 0; i < 190; i++ {
		rows = append(rows, "[12:00:00] [Server thread/INFO]: tick noise")
	}
	rows = append(rows, "java.lang.IllegalStateException: boom")
	rows = append(rows, "\tat com.example.App.run(App.java:9)")
	summary := Parse(lines(rows...), Options{})
	if summary.TotalLines != 192 {
		t.Fatalf("totalLines = %d", summary.TotalLines)
	}
	if summary.NoiseLines != 190 {
		t.Fatalf("noiseLines = %d, want the 190 noise lines compressed", summary.NoiseLines)
	}
	if len(summary.Diagnostics) != 1 {
		t.Fatalf("diagnostics = %+v", summary.Diagnostics)
	}
	if summary.Diagnostics[0].File != "App.java" || summary.Diagnostics[0].Line != 9 {
		t.Fatalf("diagnostic = %+v", summary.Diagnostics[0])
	}
}

func TestParseTopNTruncates(t *testing.T) {
	rows := make([]string, 0, 12)
	for i := 1; i <= 12; i++ {
		rows = append(rows, "e: file:///work/src/Main.kt:"+itoa(i)+":1: error number "+itoa(i))
	}
	summary := Parse(lines(rows...), Options{TopN: 3})
	if summary.TotalDiagnostics != 12 {
		t.Fatalf("totalDiagnostics = %d", summary.TotalDiagnostics)
	}
	if len(summary.Diagnostics) != 3 {
		t.Fatalf("diagnostics = %d, want the Top-3", len(summary.Diagnostics))
	}
	if !summary.Truncated {
		t.Fatal("truncated = false, want true")
	}
	if summary.Diagnostics[0].Line != 1 || summary.Diagnostics[2].Line != 3 {
		t.Fatalf("order = %+v", summary.Diagnostics)
	}
}

func TestParseEmptyInput(t *testing.T) {
	summary := Parse("", Options{})
	if summary.TotalLines != 0 || summary.TotalDiagnostics != 0 || summary.Truncated {
		t.Fatalf("summary = %+v", summary)
	}
	if len(summary.Diagnostics) != 0 {
		t.Fatalf("diagnostics = %+v", summary.Diagnostics)
	}
}

func TestParseLongSummaryIsShortened(t *testing.T) {
	long := strings.Repeat("x", 400)
	summary := Parse("java.lang.IllegalStateException: "+long, Options{})
	if len(summary.Diagnostics) != 1 {
		t.Fatalf("diagnostics = %+v", summary.Diagnostics)
	}
	if got := len([]rune(summary.Diagnostics[0].Summary)); got > maxSummaryRunes+3 {
		t.Fatalf("summary length = %d, want it shortened", got)
	}
}

// itoa renders a small positive integer without importing strconv.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	digits := ""
	for n > 0 {
		digits = string(rune('0'+n%10)) + digits
		n /= 10
	}
	return digits
}
