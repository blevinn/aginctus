package gateway

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSuccessorEvidenceNeverReplacesPriorBytes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "receipt.json")
	if err := writeSuccessorEvidence(path, "same"); err != nil {
		t.Fatal(err)
	}
	if err := writeSuccessorEvidence(path, "same"); err != nil {
		t.Fatal(err)
	}
	if err := writeSuccessorEvidence(path, "different"); err == nil {
		t.Fatal("contradictory evidence accepted")
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != `"same"` {
		t.Fatal("original evidence replaced")
	}
	if err := writeSuccessorEvidence(path+"-missing/receipt", "same"); err == nil {
		t.Fatal("missing parent directory accepted")
	}
}
