package diff

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/smile-minecraft/mc-dev-serve/internal/scenario"
)

// DefaultTop is how many differences a report carries unless the caller asks
// for another number.
const DefaultTop = 10

// Verdicts of one diff run.
const (
	VerdictPass = "pass"
	VerdictFail = "fail"
)

// Side identifies one server of a diff run.
type Side struct {
	// Instance is the daemon instance id that serves this side.
	Instance string `json:"instance"`
	// Core is the server core, for example paper or pumpkin.
	Core string `json:"core,omitempty"`
	// Host and Port address the instance.
	Host string `json:"host"`
	Port int    `json:"port"`
}

// Metrics records what each side produced, so a report explains itself even
// when both servers agree.
type Metrics struct {
	OracleBlocks    int `json:"oracleBlocks"`
	TargetBlocks    int `json:"targetBlocks"`
	OracleEntities  int `json:"oracleEntities"`
	TargetEntities  int `json:"targetEntities"`
	OraclePullbacks int `json:"oraclePullbacks"`
	TargetPullbacks int `json:"targetPullbacks"`
	OraclePackets   int `json:"oraclePackets"`
	TargetPackets   int `json:"targetPackets"`
	OracleTick      int `json:"oracleTick"`
	TargetTick      int `json:"targetTick"`
}

// Report is the structured result of one scenario run. It carries the ranked
// Top-N differences instead of every difference, and the path of the complete
// JSON report so a caller reads the full document only when it needs to.
type Report struct {
	Scenario string `json:"scenario"`
	Oracle   Side   `json:"oracle"`
	Target   Side   `json:"target"`
	Passed   bool   `json:"passed"`
	Verdict  string `json:"verdict"`
	Counts   Counts `json:"counts"`
	TopDiffs []Diff `json:"topDiffs"`
	// Diffs holds the complete un-truncated list of differences in persisted
	// report files. It is omitted from compact in-memory/CLI/MCP responses.
	Diffs           []Diff  `json:"diffs,omitempty"`
	Truncated       bool    `json:"truncated"`
	ReportPath      string  `json:"reportPath"`
	OracleTracePath string  `json:"oracleTracePath"`
	TargetTracePath string  `json:"targetTracePath"`
	DurationMs      float64 `json:"durationMs"`
	Metrics         Metrics `json:"metrics"`
}

// WriteReport stores the complete report as indented JSON.
func WriteReport(path string, report Report) error {
	if report.TopDiffs == nil {
		report.TopDiffs = []Diff{}
	}
	encoded, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return fmt.Errorf("encode report: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create report directory: %w", err)
	}
	if err := os.WriteFile(path, append(encoded, '\n'), 0o644); err != nil {
		return fmt.Errorf("write report %s: %w", path, err)
	}
	return nil
}

// ReadReport loads one report written by WriteReport.
func ReadReport(path string) (Report, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Report{}, fmt.Errorf("read report %s: %w", path, err)
	}
	var report Report
	if err := json.Unmarshal(data, &report); err != nil {
		return Report{}, fmt.Errorf("report %s: %w", path, err)
	}
	return report, nil
}

// metricsOf projects two snapshots onto the report metrics.
func metricsOf(oracle, target *Snapshot) Metrics {
	return Metrics{
		OracleBlocks:    len(oracle.Blocks),
		TargetBlocks:    len(target.Blocks),
		OracleEntities:  len(oracle.Entities),
		TargetEntities:  len(target.Entities),
		OraclePullbacks: oracle.Pullbacks,
		TargetPullbacks: target.Pullbacks,
		OraclePackets:   len(oracle.Packets),
		TargetPackets:   len(target.Packets),
		OracleTick:      oracle.MaxTick(),
		TargetTick:      target.MaxTick(),
	}
}

// topDiffs compresses a ranked difference list to its first limit entries and
// reports whether anything was cut off.
func topDiffs(diffs []Diff, limit int) ([]Diff, bool) {
	if limit <= 0 {
		limit = DefaultTop
	}
	if len(diffs) <= limit {
		return diffs, false
	}
	return diffs[:limit], true
}

// assertionDiffs evaluates the scenario assertions on both servers.
func assertionDiffs(assertions []scenario.Assertion, oracle, target *Snapshot) []Diff {
	diffs := []Diff{}
	for _, assertion := range assertions {
		condition, err := scenario.ParseCondition(assertion.Condition)
		if err != nil {
			continue
		}
		oracleOK := condition.Match(oracle)
		targetOK := condition.Match(target)
		if oracleOK && targetOK {
			continue
		}
		summary := assertion.Description
		if summary == "" {
			summary = assertion.Condition
		}
		diff := &ConditionDiff{
			Source:          "assertion",
			Condition:       assertion.Condition,
			Step:            assertion.Description,
			OracleSatisfied: oracleOK,
			TargetSatisfied: targetOK,
			Reason:          conditionReason(oracleOK, targetOK),
		}
		diffs = append(diffs, Diff{
			Kind: DiffCondition,
			Summary: fmt.Sprintf("assertion %q is unmet (%s): oracle %t, target %t",
				assertion.Condition, diff.Reason, oracleOK, targetOK),
			Condition: diff,
		})
	}
	return diffs
}

// conditionReason names which side failed a condition.
func conditionReason(oracleOK, targetOK bool) string {
	switch {
	case !oracleOK && !targetOK:
		return "both-unmet"
	case !oracleOK:
		return "oracle-unmet"
	default:
		return "target-unmet"
	}
}
