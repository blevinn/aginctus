package gateway

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/blevinn/aginctus/internal/orchestration/environment"
	acceptedstate "github.com/blevinn/aginctus/internal/orchestration/state"
)

func TestSuccessorRequiresDirectParentAndUnchangedGateway(t *testing.T) {
	top, devices, _, base := environmentGatewayCreateFixture(t)
	desc := startFixtureDescriptor(top)
	image := func(in NativeGatewayCreateImage) environment.GatewayImageSpec {
		return environment.GatewayImageSpec{Registry: in.Expected.Registry, Repository: in.Expected.Repository, Architecture: "amd64", ManifestDigest: in.Expected.ManifestDigest, ConfigDigest: in.Expected.ConfigDigest, IncusFingerprint: in.Expected.IncusFingerprint, Alias: in.Evidence.Alias}
	}
	old := environment.Candidate{APIVersion: environment.CandidateAPIVersion, Kind: environment.CandidateKind, Environment: desc, SelectedWorkloads: []string{}, Workloads: []acceptedstate.WorkloadSpec{}, Gateway: &environment.GatewaySpec{
		ManagementNetwork: top.ManagementNetwork, EgressNetwork: top.EgressNetwork, EgressIPv4: top.Services[1].Networks[1].IPv4Address,
		RootPool: devices.Postgres["root"]["pool"], DatabasePool: devices.Postgres["database"]["pool"], CredentialVersion: "fixture-v1", EnsureRunning: true,
		Postgres: image(base.imagesForCreate.Postgres), LiteLLM: image(base.imagesForCreate.LiteLLM),
	}}
	prior, err := environment.BuildAcceptedRevision(nil, nil, old)
	if err != nil {
		t.Fatal(err)
	}
	nextCandidate := old
	nextCandidate.Environment.Name = "renamed"
	next, err := environment.BuildAcceptedRevision(&prior, &old, nextCandidate)
	if err != nil {
		t.Fatal(err)
	}
	if !unchangedGatewaySuccessor(prior, old, next, nextCandidate) {
		t.Fatal("unchanged direct successor rejected")
	}
	changed := nextCandidate
	gateway := *old.Gateway
	gateway.CredentialVersion = "fixture-v2"
	changed.Gateway = &gateway
	changedRev, err := environment.BuildAcceptedRevision(&prior, &old, changed)
	if err != nil {
		t.Fatal(err)
	}
	if unchangedGatewaySuccessor(prior, old, changedRev, changed) {
		t.Fatal("changed gateway accepted")
	}
	if unchangedGatewaySuccessor(prior, old, changedRev, nextCandidate) {
		t.Fatal("candidate digest mismatch accepted")
	}
	if unchangedGatewaySuccessor(next, nextCandidate, next, nextCandidate) {
		t.Fatal("non-parent accepted")
	}
}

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
