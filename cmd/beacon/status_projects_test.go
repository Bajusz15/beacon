package main

import (
	"strings"
	"testing"

	"beacon/internal/master"
)

func TestStatusShowsMissingMonitoringAndExplicitTotal(t *testing.T) {
	output := captureStdout(t, func() {
		renderStatusProjects([]master.ChildStatus{
			{Name: "healthy", Status: "healthy", Checks: master.CheckSummary{Total: 1, Passing: 1}},
			{Name: "failed", Status: "down", Checks: master.CheckSummary{Total: 1, Failing: 1}},
			{Name: "szakitmost", Status: "unknown", Message: "Monitor not configured: monitor.yml is missing"},
		}, true)
	})
	for _, expected := range []string{"3 total", "1 healthy", "1 down", "1 unknown", "Monitor not configured"} {
		if !strings.Contains(output, expected) {
			t.Errorf("missing %q in status output: %s", expected, output)
		}
	}
	for _, line := range strings.Split(output, "\n") {
		if strings.Contains(line, "szakitmost") && strings.Contains(line, "checks passing") {
			t.Errorf("unconfigured monitoring shown as check health: %s", line)
		}
	}
}
