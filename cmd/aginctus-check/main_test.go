package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestRejectsUnsafeOrUnknownFlagsBeforeAnySuite(t *testing.T) {
	for _, args := range [][]string{
		{"--format", "json", "--verbose"},
		{"--format", "xml"},
		{"--vm-run-id", "invalid", "--verbose"},
		{"--vm-run-id", "", "--verbose"},
		{"--vm-run-id"},
		{"--unknown"},
		{"extra"},
	} {
		var out, err bytes.Buffer
		if code := execute(context.Background(), args, &out, &err); code != 2 {
			t.Fatalf("unexpected argument status for %q: %d", args, code)
		}
		if out.Len() != 0 {
			t.Fatalf("invalid arguments produced report for %q", args)
		}
	}
}

func TestExplicitEmptyVMRunIDFailsClosed(t *testing.T) {
	working, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(filepath.Clean(filepath.Join(working, "..", ".."))); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Chdir(working); err != nil {
			t.Fatal(err)
		}
	}()
	var out, stderr bytes.Buffer
	if code := execute(context.Background(), []string{"--format=json", "--vm-run-id="}, &out, &stderr); code != 1 {
		t.Fatalf("empty VM run ID returned %d: %s", code, stderr.String())
	}
	if !bytes.Contains(out.Bytes(), []byte(`"status":"error"`)) {
		t.Fatalf("empty VM selector did not emit an error report: %s", out.String())
	}
}

func TestCoverageAndAcceptanceSelectionCannotRunDefaultSuites(t *testing.T) {
	working, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(filepath.Clean(filepath.Join(working, "..", ".."))); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Chdir(working); err != nil {
			t.Fatal(err)
		}
	}()
	for _, args := range [][]string{
		{"--format=json", "--coverage"},
		{"--format=json", "--acceptance-run-id=invalid"},
	} {
		var stdout, stderr bytes.Buffer
		if code := execute(context.Background(), args, &stdout, &stderr); code != 1 {
			t.Fatalf("read-only selector returned %d: %s", code, stderr.String())
		}
		if !bytes.Contains(stdout.Bytes(), []byte("\"schema_version\":1")) ||
			!bytes.Contains(stdout.Bytes(), []byte("\"complete_acceptance\":false")) &&
				!bytes.Contains(stdout.Bytes(), []byte("\"profile\":\"local_acceptance_view\"")) {
			t.Fatalf("invalid read-only reporting: %s", stdout.String())
		}
	}
	for _, args := range [][]string{
		{"--hermetic-json=/tmp/fixture.json"},
		{"--coverage", "--hermetic-json="},
		{"--coverage", "--vm-run-id=invalid"},
		{"--acceptance-run-id=foo", "--vm-run-id=bar"},
		{"--coverage", "--verbose"},
	} {
		var stdout, stderr bytes.Buffer
		if code := execute(context.Background(), args, &stdout, &stderr); code != 2 || stdout.Len() != 0 {
			t.Fatalf("conflicting selector did not fail before execution: %q, %d, %s", args, code, stdout.String())
		}
	}
}

func TestJSONProgressOptInIsBoundedAndSeparate(t *testing.T) {
	working, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(filepath.Clean(filepath.Join(working, "..", ".."))); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(working); err != nil {
			t.Error(err)
		}
	})
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "just"), []byte(`#!/bin/sh
[ -z "$AGINCTUS_CHECK_PROGRESS" ] || exit 99
printf 'raw-output-canary\n' >&2
[ "$2" != lint ] || exit 7
if [ "$2" = nix ]; then
  if [ "$AGINCTUS_CHECK_NIX_PHASES" = 1 ]; then
    printf '%s\n' 'evaluating flake...' 'checking flake output '\''packages'\''...' 'checking derivation packages.x86_64-linux.vm-fixture...' 'running 3 flake checks...' >&2
    printf '%s\n' 'checking derivation packages.x86_64-linux.stdout-canary...'
    printf '%s\n' 'checking derivation /private/secret-canary...' >&2
  fi
else
  [ -z "$AGINCTUS_CHECK_NIX_PHASES" ] || exit 98
fi
`), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	// Ambient recipe-only flags must not opt the coordinator into collection.
	t.Setenv("AGINCTUS_CHECK_NIX_PHASES", "1")
	for _, optIn := range []string{"", "1"} {
		t.Setenv("AGINCTUS_CHECK_PROGRESS", optIn)
		var out, stderr bytes.Buffer
		if code := execute(context.Background(), []string{"--format=json"}, &out, &stderr); code != 1 {
			t.Fatalf("unexpected exit %d: %s", code, stderr.String())
		}
		var report struct {
			Status  string
			Results []struct {
				ID       string
				ExitCode int `json:"exit_code"`
			}
		}
		if err := json.Unmarshal(out.Bytes(), &report); err != nil {
			t.Fatalf("stdout was not a single JSON report: %s (%v)", out.String(), err)
		}
		if report.Status != "fail" || len(report.Results) != 8 ||
			report.Results[7].ExitCode != 0 ||
			report.Results[1].ID != "lint" || report.Results[1].ExitCode != 7 {
			t.Fatalf("unexpected suite status: %#v", report)
		}
		if bytes.Contains(out.Bytes(), []byte("raw-output-canary")) ||
			bytes.Contains(stderr.Bytes(), []byte("raw-output-canary")) {
			t.Fatal("raw subprocess output leaked")
		}
		if optIn == "" && stderr.Len() != 0 {
			t.Fatalf("unexpected default progress: %s", stderr.String())
		}
		if optIn == "1" &&
			(bytes.Count(stderr.Bytes(), []byte("[hermetic suite]")) != 16 ||
				bytes.Count(stderr.Bytes(), []byte("[hermetic nix]")) != 4 ||
				bytes.Contains(stderr.Bytes(), []byte("-canary")) ||
				!bytes.Contains(stderr.Bytes(), []byte("stage=evaluation kind=derivation id=packages.x86_64-linux.vm-fixture")) ||
				!bytes.Contains(stderr.Bytes(), []byte("stage=final-check-build count=3")) ||
				!bytes.Contains(stderr.Bytes(), []byte("end id=lint status=fail duration_ms="))) {
			t.Fatalf("missing or unexpected suite progress: %s", stderr.String())
		}
	}
}
