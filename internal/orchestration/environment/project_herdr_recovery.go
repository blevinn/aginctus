package environment

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/lxc/incus/v7/shared/api"
)

// The service already owns a restricted project observer. Require storage
// observation on that same capability; never connect an admin socket to
// recover a Herdr journal or fall back to the executor's transport.
type herdrRecoveryVolumeObserver interface {
	GetStoragePoolVolume(string, string, string) (*api.StorageVolume, string, error)
}

func (s *LocalProjectStateStore) verifyHerdrStopRecovery(ctx context.Context, desc Descriptor, revision AcceptedRevision, grant projectExecutionGrant, op LocalNativeOperation, observer projectRecoveryObserver, lock *os.File, authorize func() bool) (Binding, error) {
	deny := func() (Binding, error) { return Binding{}, errRecoveryUnverified }
	if ctx.Err() != nil || !authorize() || grant.Operation != "herdr-recover" || grant.WorkloadID != "herdr-client" ||
		op.Execution == nil || op.Execution.Operation != "herdr-stop" || op.Execution.WorkloadID != grant.WorkloadID ||
		op.Revision != revision || len(op.Effects) != 1 {
		return deny()
	}
	effect := op.Effects[0]
	if effect.Action != "stop" || effect.Outcome != LocalNativeApplied || !daemonOperationID.MatchString(effect.DaemonID) {
		return deny()
	}
	_, candidate, err := s.ReadLocalRevision(ctx, desc, revision.ID)
	if err != nil || candidate.Herdr == nil || !grant.domainSelected(candidate) {
		return deny()
	}
	h := candidate.Herdr
	verifier := RestrictedIncusProjectVerifier{Observer: observer, PinnedServerCertificateSHA256: strings.TrimPrefix(s.binding.ServerID, "sha256:")}
	if binding, err := verifier.VerifyProject(ctx, s.binding.Project); err != nil || binding != s.binding {
		return deny()
	}
	resource := api.NewURL().Path("1.0", "instances", h.InstanceName).Project(s.binding.Project).String()
	task, _, err := observer.GetOperation(effect.DaemonID)
	if err != nil || !successfulRecoveryTask(task, effect, resource) {
		return deny()
	}
	volumes, ok := observer.(herdrRecoveryVolumeObserver)
	if !ok {
		return deny()
	}
	volumeName := h.InstanceName + "-state-system"
	observe := func() (*api.Instance, string, *api.StorageVolume, string, error) {
		instance, etag, err := observer.GetInstance(h.InstanceName)
		if err != nil || instance == nil || etag == "" || instance.Name != h.InstanceName ||
			instance.Project != s.binding.Project || instance.Type != "container" || instance.Status != "Stopped" ||
			instance.CreatedAt.IsZero() || instance.CreatedAt.After(task.CreatedAt) || instance.Ephemeral || instance.Stateful ||
			len(instance.Profiles) != 0 || instance.Config["user.aginctus.managed"] != "true" ||
			instance.Config["user.aginctus.resource"] != "infrastructure" || instance.Config["user.aginctus.role"] != "herdr-client" ||
			instance.Config["user.aginctus.environment-id"] != desc.ID || instance.Config["volatile.base_image"] != h.ImageFingerprint {
			return nil, "", nil, "", errRecoveryUnverified
		}
		device := instance.ExpandedDevices["state_system"]
		if device["type"] != "disk" || device["pool"] != h.StoragePool || device["source"] != volumeName ||
			device["path"] != "/var/lib/aginctus/state/system" || (device["readonly"] != "" && device["readonly"] != "false") {
			return nil, "", nil, "", errRecoveryUnverified
		}
		volume, volumeETag, err := volumes.GetStoragePoolVolume(h.StoragePool, "custom", volumeName)
		if err != nil || volume == nil || volumeETag == "" || volume.Name != volumeName || volume.Project != s.binding.Project ||
			volume.Type != "custom" || volume.ContentType != "filesystem" || volume.CreatedAt.IsZero() ||
			volume.CreatedAt.After(task.CreatedAt) || !slices.Equal(volume.UsedBy, []string{resource}) ||
			volume.Config["user.aginctus.managed"] != "true" || volume.Config["user.aginctus.resource"] != "state-volume" ||
			volume.Config["user.aginctus.instance"] != h.InstanceName || volume.Config["user.aginctus.state-class"] != "system" ||
			volume.Config["user.aginctus.environment-id"] != desc.ID {
			return nil, "", nil, "", errRecoveryUnverified
		}
		if _, obsolete := volume.Config["user.aginctus.environment"]; obsolete {
			return nil, "", nil, "", errRecoveryUnverified
		}
		return instance, etag, volume, volumeETag, nil
	}
	instance, etag, volume, volumeETag, err := observe()
	if err != nil {
		return deny()
	}
	again, againETag, retained, retainedETag, err := observe()
	if err != nil || againETag != etag || retainedETag != volumeETag ||
		!again.CreatedAt.Equal(instance.CreatedAt) || !retained.CreatedAt.Equal(volume.CreatedAt) {
		return deny()
	}
	held, err := lock.Stat()
	named, nameErr := os.Lstat(filepath.Join(s.root, "native-execution.flock"))
	binding, verifyErr := verifier.VerifyProject(ctx, s.binding.Project)
	if err != nil || nameErr != nil || !os.SameFile(held, named) || verifyErr != nil || binding != s.binding || !authorize() {
		return deny()
	}
	return binding, nil
}
