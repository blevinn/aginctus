package runner

import (
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
)

const maxNixEvaluationMarkers = 256

var (
	nixOutputID    = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9]{0,63}$`)
	nixAttributeID = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.+-]{0,119}$`)
)

// nixPhaseReporter consumes only Nix's raw activity markers on stderr. It
// reconstructs bounded diagnostics rather than forwarding any original line.
// The final build marker follows evaluation and queryMissing; its absence
// cannot rule out downloads or builds triggered during evaluation.
type nixPhaseReporter struct {
	out              io.Writer
	evaluating       bool
	finalBuild       bool
	evaluationEvents int
}

func (r *nixPhaseReporter) observe(line string) {
	// Nix 2.36 raw log adds literal ellipses to startActivity's text.
	message, ok := strings.CutSuffix(line, "...")
	if !ok || r.finalBuild {
		return
	}
	if message == "evaluating flake" && !r.evaluating {
		r.evaluating = true
		_, _ = fmt.Fprintln(r.out, "[hermetic nix] stage=evaluation")
		return
	}
	if !r.evaluating {
		return
	}

	if count, ok := strings.CutPrefix(message, "running "); ok {
		digits, ok := strings.CutSuffix(count, " flake checks")
		n, err := strconv.ParseUint(digits, 10, 32)
		if ok && err == nil && len(digits) <= 9 {
			r.finalBuild = true
			_, _ = fmt.Fprintf(r.out, "[hermetic nix] stage=final-check-build count=%d\n", n)
		}
		return
	}

	if r.evaluationEvents >= maxNixEvaluationMarkers {
		return
	}
	for _, marker := range []struct {
		prefix string
		suffix string
		kind   string
		id     *regexp.Regexp
	}{
		{"checking flake output '", "'", "output", nixOutputID},
		{"checking derivation ", "", "derivation", nixAttributeID},
		{"checking NixOS configuration '", "'", "nixos-configuration", nixAttributeID},
	} {
		name, ok := strings.CutPrefix(message, marker.prefix)
		if !ok {
			continue
		}
		name, ok = strings.CutSuffix(name, marker.suffix)
		if !ok || !marker.id.MatchString(name) {
			return
		}
		r.evaluationEvents++
		_, _ = fmt.Fprintf(r.out, "[hermetic nix] stage=evaluation kind=%s id=%s\n", marker.kind, name)
		return
	}
}
