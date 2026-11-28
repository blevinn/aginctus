package gateway

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/lxc/incus/v7/shared/api"
)

func (e *protectedExecution) incarnationReceiptPath(pg, llm time.Time) string {
	// Canonical UTC timestamps; no secret or secret digest in the key.
	key := sha256.Sum256([]byte(pg.UTC().Format(time.RFC3339Nano) + "\n" + llm.UTC().Format(time.RFC3339Nano)))
	return filepath.Join(e.provenance.directory, fmt.Sprintf("%s-delivery-%x.json", e.revision.ID, key))
}

func replacementPairAfter(prior GatewayCredentialDeliveryReceipt, pg, llm time.Time) bool {
	return prior.Verified && !prior.PostgresCreatedAt.IsZero() && !prior.LiteLLMCreatedAt.IsZero() &&
		pg.After(prior.PostgresCreatedAt) && llm.After(prior.LiteLLMCreatedAt)
}

// RepublishLocalProtectedGatewayCredentials completes a deliberately separate
// reinstantiation operation. Both old stopped roots must have been removed
// and new stopped roots provisioned under their respective grants. The
// administrator explicitly selects prior and new incarnations and the retained
// database volume. The existing versioned source remains the trusted secret
// authority; this operation is not a password/key rotation.
func RepublishLocalProtectedGatewayCredentials(ctx context.Context, grantPath, operatorPath string, oldPG, oldLLM, newPG, newLLM, volumeAt time.Time) (receipt GatewayCredentialDeliveryReceipt, id string, err error) {
	if oldPG.IsZero() || oldLLM.IsZero() || !newPG.After(oldPG) || !newLLM.After(oldLLM) || volumeAt.IsZero() {
		return receipt, "", errCredentialDelivery
	}
	e, err := openProtectedExecution(ctx, grantPath, operatorPath, "gateway-republish")
	if err != nil {
		return receipt, "", err
	}
	id = e.session.ID()
	defer func() { err = errors.Join(err, e.finish(ctx, err == nil)) }()
	prior, err := e.readDeliveryReceipt(e.incarnationReceiptPath(oldPG, oldLLM))
	if errors.Is(err, os.ErrNotExist) {
		prior, err = e.baseDeliveryReceipt()
	}
	if err != nil || !prior.PostgresCreatedAt.Equal(oldPG) || !prior.LiteLLMCreatedAt.Equal(oldLLM) ||
		!replacementPairAfter(prior, newPG, newLLM) || volumeAt.After(oldPG) {
		return receipt, id, errCredentialDelivery
	}
	images, resolved, err := e.pinnedImages(ctx)
	if err != nil {
		return receipt, id, errProtectedGateway
	}
	material, err := e.credentialMaterial()
	if err != nil {
		return receipt, id, errCredentialDelivery
	}
	guard := func(ctx context.Context) error {
		if e.guard(ctx) != nil {
			return errProtectedGateway
		}
		current, err := e.credentialMaterial()
		if err != nil || current != material {
			return errCredentialDelivery
		}
		if ObserveNativeGatewayAttachmentsWithReader(ctx, e.plan.top, e.plan.devices, e.sdk) != nil {
			return errProtectedGateway
		}
		volume, etag, err := e.sdk.GetStoragePoolVolume(e.candidate.Gateway.DatabasePool, "custom", e.plan.top.DatabaseVolume)
		if err != nil || etag == "" || verifyGatewayVolume(volume, e.grant.ProtectedProject, e.grant.EnvironmentID, e.plan.top.DatabaseVolume, e.plan.pair.Postgres.Name) != nil ||
			!volume.CreatedAt.Equal(volumeAt) || len(volume.UsedBy) != 1 {
			return errProtectedGateway
		}
		for index, spec := range []NativeGatewayInstanceSpec{e.plan.pair.Postgres, e.plan.pair.LiteLLM} {
			i, etag, err := e.sdk.GetInstance(spec.Name)
			at := []time.Time{newPG, newLLM}[index]
			pin := []NativeGatewayCreateImage{images.Postgres, images.LiteLLM}[index]
			if err != nil || etag == "" || !matchesNativeGatewayInstance(i, spec, pin.Expected.IncusFingerprint) || i.StatusCode != api.Stopped ||
				i.Stateful || !i.CreatedAt.Equal(at) || !equalNativeDevices(i.ExpandedDevices, spec.Devices) {
				return errProtectedGateway
			}
		}
		return ctx.Err()
	}
	if guard(ctx) != nil {
		return receipt, id, errProtectedGateway
	}
	path := e.incarnationReceiptPath(newPG, newLLM)
	if current, readErr := e.readDeliveryReceipt(path); readErr == nil {
		if !current.PostgresCreatedAt.Equal(newPG) || !current.LiteLLMCreatedAt.Equal(newLLM) || e.verifyDelivery(ctx, current, material, images) != nil {
			return receipt, id, errCredentialDelivery
		}
		return current, id, nil
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return receipt, id, errCredentialDelivery
	}
	// No overwritten destination, no repair of partial deliveries. The domain
	// publisher proves both new roots have absent credential directories.
	if e.session.BeginEffect(ctx, "deliver") != nil {
		return receipt, id, errProtectedGateway
	}
	receipt, err = StageStoppedGatewayCredentialFiles(ctx, e.revision, e.candidate, e.plan.top, e.plan.devices, e.plan.pair, images, resolved[0], resolved[1], material, e.sdk, guard)
	if err != nil {
		return receipt, id, err
	}
	if guard(ctx) != nil || !receipt.PostgresCreatedAt.Equal(newPG) || !receipt.LiteLLMCreatedAt.Equal(newLLM) ||
		e.verifyDelivery(ctx, receipt, material, images) != nil || writeSuccessorEvidence(path, receipt) != nil || e.session.MarkApplied(ctx) != nil {
		return receipt, id, errCredentialDelivery
	}
	return receipt, id, nil
}
