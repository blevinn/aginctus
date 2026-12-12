package runner

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

func TestNixPhaseRecordsAreBoundedAndSanitized(t *testing.T) {
	var out bytes.Buffer
	c := newFailureCollector("nix")
	c.nixPhases = &nixPhaseReporter{out: &out}
	for _, part := range []string{
		"checking derivation before-eval...\n",
		"evaluating f", "lake...\r\n",
		"evaluating flake...\n",
		"checking flake output 'checks'...\n",
		"checking NixOS configuration 'nixosConfigurations.test'...\n",
		"checking derivation packages.x86_64-linux.first...\n",
		"checking derivation /tmp/canary...\n",
		"checking derivation test::canary...\n",
		"checking derivation contains raw canary...\n",
		"checking derivation " + strings.Repeat("x", maxLineBytes) + "...\n",
		"error: private-canary\n",
		"running 999999999999999 flake checks...\n",
	} {
		_, _ = c.Write([]byte(part))
	}
	for i := range maxNixEvaluationMarkers {
		_, _ = fmt.Fprintf(c, "checking derivation packages.x86_64-linux.fixture-%d...\n", i)
	}
	_, _ = c.Write([]byte("running 0 flake checks...\nrunning 1 flake checks...\nchecking derivation after-build...\n"))
	got := out.String()
	if bytes.Count(out.Bytes(), []byte("\n")) != maxNixEvaluationMarkers+2 {
		t.Fatalf("wrong record count: %d", bytes.Count(out.Bytes(), []byte("\n")))
	}
	for _, want := range []string{
		"stage=evaluation\n", "kind=output id=checks\n", "kind=nixos-configuration id=nixosConfigurations.test\n",
		"kind=derivation id=packages.x86_64-linux.first\n", "stage=final-check-build count=0\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, rejected := range []string{"canary", "before-eval", "after-build", "count=1", "fixture-253"} {
		if strings.Contains(got, rejected) {
			t.Errorf("unexpected %q", rejected)
		}
	}
}
