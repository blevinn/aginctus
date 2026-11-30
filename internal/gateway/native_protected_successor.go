package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/blevinn/aginctus/internal/filestate"
	"github.com/blevinn/aginctus/internal/orchestration/environment"
	"golang.org/x/sys/unix"
)

// The current revision is authenticated and pinned by the state service. Its
// parent ID authenticates the exact predecessor envelope and candidate digest;
// local exported parent bytes alone do not establish an accepted revision.
func unchangedGatewaySuccessor(prior environment.AcceptedRevision, old environment.Candidate, next environment.AcceptedRevision, current environment.Candidate) bool {
	if prior.ValidateAgainst(old) != nil || next.ValidateAgainst(current) != nil ||
		old.Gateway == nil || current.Gateway == nil || *old.Gateway != *current.Gateway ||
		!old.Environment.SameEnvironment(current.Environment) || prior.ID != next.ParentID ||
		prior.Generation == ^uint64(0) || prior.Generation+1 != next.Generation {
		return false
	}
	return true
}

func readGatewayParent(revisionPath, candidatePath string) (environment.AcceptedRevision, environment.Candidate, error) {
	var r environment.AcceptedRevision
	for _, path := range []string{revisionPath, candidatePath} {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path || !trustedGatewayPath(filepath.Dir(path)) {
			return r, environment.Candidate{}, errProtectedGateway
		}
	}
	raw, err := filestate.ReadPrivateFile(revisionPath, 8192)
	if err != nil || json.Unmarshal(raw, &r) != nil {
		return r, environment.Candidate{}, errProtectedGateway
	}
	canonical, err := json.Marshal(r)
	if err != nil || !bytes.Equal(bytes.TrimSpace(raw), canonical) {
		return r, environment.Candidate{}, errProtectedGateway
	}
	body, err := filestate.ReadPrivateFile(candidatePath, 1<<20)
	if err != nil {
		return r, environment.Candidate{}, errProtectedGateway
	}
	c, err := environment.ParseCandidate(body)
	if err != nil || r.ValidateAgainst(c) != nil {
		return r, environment.Candidate{}, errProtectedGateway
	}
	return r, c, nil
}

// Write immutable evidence inside the protected private directory. Retrying can only confirm identical
// records, never overwrite a contradictory or partially written record.
func writeSuccessorEvidence(path string, value any) error {
	raw, err := json.Marshal(value)
	defer clear(raw)
	if err != nil || len(raw) > 8192 {
		return errProtectedGateway
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return errProtectedGateway
	}
	defer dir.Close()
	check := func() error {
		data, err := filestate.ReadPrivateFile(path, 8192)
		defer clear(data)
		if err != nil || !bytes.Equal(raw, data) || dir.Sync() != nil {
			return errProtectedGateway
		}
		return nil
	}
	if _, err := os.Lstat(path); err == nil {
		return check()
	} else if !errors.Is(err, os.ErrNotExist) {
		return errProtectedGateway
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".successor-")
	if err != nil {
		return errProtectedGateway
	}
	defer os.Remove(tmp.Name())
	_, werr := tmp.Write(raw)
	if errors.Join(werr, tmp.Sync(), tmp.Close()) != nil {
		return errProtectedGateway
	}
	if unix.Renameat2(unix.AT_FDCWD, tmp.Name(), unix.AT_FDCWD, path, unix.RENAME_NOREPLACE) != nil {
		return errProtectedGateway
	}
	return check()
}

// CarryForwardLocalProtectedGateway rebinds existing evidence to a direct,
// unchanged-gateway successor. No guest, alias, volume or secret is modified.
// A fresh independently administered source bound to the successor must match
// the actual files on both original guest incarnations.
func CarryForwardLocalProtectedGateway(ctx context.Context, grantPath, operatorPath, parentRevisionPath, parentCandidatePath string) (id string, err error) {
	e, err := openProtectedExecution(ctx, grantPath, operatorPath, "gateway-carry-forward")
	if err != nil {
		return "", err
	}
	id = e.session.ID()
	defer func() { err = errors.Join(err, e.finish(ctx, err == nil)) }()
	prior, old, err := readGatewayParent(parentRevisionPath, parentCandidatePath)
	if err != nil || !unchangedGatewaySuccessor(prior, old, e.revision, e.candidate) {
		return id, errProtectedGateway
	}
	previous := *e
	previous.revision, previous.candidate = prior, old
	previous.grant.RevisionID = prior.ID
	previous.provenance = &LocalGatewayImageProvenance{directory: e.provenance.directory, protected: &previous.grant}
	receipt, err := previous.deliveryReceipt()
	if err != nil {
		return id, errCredentialDelivery
	}
	images, resolved, err := previous.pinnedImages(ctx)
	if err != nil {
		return id, errProtectedGateway
	}
	material, err := e.credentialMaterial()
	if err != nil {
		return id, errCredentialDelivery
	}
	receipt.Revision = e.revision
	// Verify the actual files against the successor source and all current
	// attachment/image/incarnation checks before publishing ANY evidence.
	if e.verifyDelivery(ctx, receipt, material, images) != nil {
		return id, errCredentialDelivery
	}
	for i, spec := range []environment.GatewayImageSpec{e.candidate.Gateway.Postgres, e.candidate.Gateway.LiteLLM} {
		role := gatewayRoles[i]
		evidence := []NativeGatewayCreateImage{images.Postgres, images.LiteLLM}[i].Evidence
		metadata, err := projectRuntimeMetadata(e.grant, role, spec, evidence, resolved[i])
		if err != nil || e.guard(ctx) != nil {
			return id, errProtectedGateway
		}
		if _, err := metadata.resolve(e.grant, role, spec, evidence); err != nil {
			return id, errProtectedGateway
		}
		got, err := e.provenance.ExistingImageEvidence(ctx, e.revision, role)
		if errors.Is(err, errGatewayProvenanceAbsent) {
			if e.provenance.record(ctx, e.revision, role, evidence) != nil {
				return id, errProtectedGateway
			}
		} else if err != nil || got != evidence {
			return id, errProtectedGateway
		}
		if e.guard(ctx) != nil || writeSuccessorEvidence(e.runtimeMetadataPath(role), metadata) != nil {
			return id, errProtectedGateway
		}
	}
	// Publish the successor delivery receipt last. A partial handoff never
	// supplies startup authority. Old receipts remain immutable.
	if e.verifyDelivery(ctx, receipt, material, images) != nil ||
		writeSuccessorEvidence(filepath.Join(e.provenance.directory, e.revision.ID+"-delivery.json"), receipt) != nil {
		return id, errCredentialDelivery
	}
	return id, e.guard(ctx)
}
