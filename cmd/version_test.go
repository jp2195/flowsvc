package cmd_test

import (
	"context"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestEveryBinaryPrintsItsVersion builds every command the way the Makefile
// and the Dockerfiles do -- -X on both buildinfo vars -- and runs each with
// -version. A wrong -X target is silently ignored by the linker, so this is
// the test that notices the path going stale.
func TestEveryBinaryPrintsItsVersion(t *testing.T) {
	if testing.Short() {
		t.Skip("builds four binaries")
	}
	dir := t.TempDir()
	ldflags := "-X github.com/jp2195/netkit/buildinfo.Version=v0.0.0-test " +
		"-X github.com/jp2195/netkit/buildinfo.Revision=testrev"
	for _, bin := range []string{"flow-collector", "flow-writer", "flow-api", "flowctl"} {
		t.Run(bin, func(t *testing.T) {
			out := filepath.Join(dir, bin)
			build := exec.Command("go", "build", "-ldflags", ldflags, "-o", out, "./"+bin)
			if b, err := build.CombinedOutput(); err != nil {
				t.Fatalf("go build: %v\n%s", err, b)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			b, err := exec.CommandContext(ctx, out, "-version").CombinedOutput()
			if err != nil {
				t.Fatalf("%s -version: %v\n%s", bin, err, b)
			}
			want := bin + " v0.0.0-test (testrev, " + runtime.Version() + ")"
			if got := strings.TrimSpace(string(b)); got != want {
				t.Errorf("%s -version = %q, want %q", bin, got, want)
			}
		})
	}
}
