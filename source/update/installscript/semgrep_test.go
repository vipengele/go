package installscript_test

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"go.vipengele.org/update/installscript"
)

// TestRenderedScriptPassesSemgrep scans the rendered scripts with semgrep's auto ruleset, the
// scan consumers run over a committed copy. The rule bash.lang.security.ifs-tampering flags any
// assignment to IFS, so the scripts change it nowhere. The test skips when semgrep is not on PATH,
// and the scan needs the network to fetch the rules. The version lydite pins installs with
// `uv tool install semgrep==1.183.0`.
func TestRenderedScriptPassesSemgrep(t *testing.T) {
	semgrep, err := exec.LookPath("semgrep")
	if err != nil {
		t.Skip("semgrep is not on PATH")
	}
	for name, cfg := range map[string]struct{ template, ext string }{
		"archive": {"{name}_{version}_{os}_{arch}.{ext}", "tar.gz"},
		"raw":     {"{name}_{os}_{arch}", ""},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := installscript.Render(testConfig(cfg.template, cfg.ext))
			if err != nil {
				t.Fatalf("Render: %v", err)
			}
			file := filepath.Join(t.TempDir(), "install.sh")
			if err := os.WriteFile(file, out, 0o600); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			cmd := exec.Command(semgrep, "scan", "--config", "auto", "--json", "--quiet", file)
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			if err := cmd.Run(); err != nil {
				t.Fatalf("semgrep: %v\n%s", err, stderr.String())
			}
			var report struct {
				Results []struct {
					CheckID string `json:"check_id"`
					Start   struct {
						Line int `json:"line"`
					} `json:"start"`
				} `json:"results"`
			}
			if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
				t.Fatalf("semgrep output: %v\n%s", err, stdout.String())
			}
			for _, r := range report.Results {
				t.Errorf("semgrep finding %s at line %d", r.CheckID, r.Start.Line)
			}
		})
	}
}
