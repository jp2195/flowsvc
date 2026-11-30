package decode

import (
	"os/exec"
	"strings"
	"testing"
)

const goflow2 = "github.com/netsampler/goflow2"

// TestOnlyDecodeImportsGoFlow2: GoFlow2 stays behind this package. Every
// other package in the module, tests included, must reach it only through
// decode's own types.
func TestOnlyDecodeImportsGoFlow2(t *testing.T) {
	out, err := exec.Command("go", "list", "-test",
		"-f", `{{.ImportPath}}{{range .Imports}} {{.}}{{end}}{{range .TestImports}} {{.}}{{end}}`,
		"github.com/jp2195/flowsvc/...").CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, out)
	}
	self := "github.com/jp2195/flowsvc/decode"
	checked := 0
	for line := range strings.Lines(string(out)) {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		checked++
		// go list -test also prints decode's test variants, named
		// "decode [decode.test]" and "decode.test".
		pkg := strings.TrimSuffix(fields[0], ".test")
		if pkg == self {
			continue
		}
		for _, imp := range fields[1:] {
			if strings.HasPrefix(imp, goflow2) {
				t.Errorf("%s imports %s; only %s may", fields[0], imp, self)
			}
		}
	}
	if checked < 3 {
		t.Fatalf("go list described %d packages; the check would pass vacuously", checked)
	}
}

// TestNoGoFlow2InAPI: no exported identifier of this package mentions a
// GoFlow2 type, so callers never need to import it. go doc prints every
// exported declaration with its package-qualified types.
func TestNoGoFlow2InAPI(t *testing.T) {
	out, err := exec.Command("go", "doc", "-all", ".").CombinedOutput()
	if err != nil {
		t.Fatalf("go doc: %v\n%s", err, out)
	}
	doc := string(out)
	if !strings.Contains(doc, "func (d *Decoder) Decode") {
		t.Fatalf("go doc output lacks Decode; the check would pass vacuously:\n%s", doc)
	}
	for _, q := range []string{"netflow.", "netflowlegacy.", "sflow.", "goflow2"} {
		for line := range strings.Lines(doc) {
			if strings.Contains(line, q) && !strings.HasPrefix(strings.TrimSpace(line), "//") {
				t.Errorf("exported API mentions %q: %s", q, strings.TrimSpace(line))
			}
		}
	}
}
