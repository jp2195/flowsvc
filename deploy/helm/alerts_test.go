// Package helm_test checks the alert rules against the code.
package helm_test

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestAlertMetricsExist: every flowsvc_ series the alert rules name is one a
// daemon declares. An alert on a series that does not exist never fires, and
// nothing says so.
func TestAlertMetricsExist(t *testing.T) {
	b, err := os.ReadFile("flowsvc/files/alerts.yaml")
	if err != nil {
		t.Fatal(err)
	}
	source := map[string]string{
		"collector": "../../cmd/flow-collector/metrics.go",
		"writer":    "../../cmd/flow-writer/metrics.go",
		"events":    "../../cmd/flow-events/metrics.go",
		"api":       "../../api/metrics.go",
	}
	names := regexp.MustCompile(`flowsvc_([a-z]+)_([a-z_]+)`).FindAllStringSubmatch(string(b), -1)
	if len(names) < 15 {
		t.Fatalf("only %d series in the alert rules", len(names))
	}
	slices.SortFunc(names, func(a, b []string) int { return strings.Compare(a[0], b[0]) })
	for _, n := range slices.CompactFunc(names, func(a, b []string) bool { return a[0] == b[0] }) {
		src, err := os.ReadFile(filepath.FromSlash(source[n[1]]))
		if err != nil {
			t.Fatalf("%s: %v", n[0], err)
		}
		if !strings.Contains(string(src), `"`+n[2]+`"`) {
			t.Errorf("%s: %s declares no %q", n[0], source[n[1]], n[2])
		}
	}
}
