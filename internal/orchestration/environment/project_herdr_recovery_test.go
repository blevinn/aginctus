package environment

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lxc/incus/v7/shared/api"
)

type herdrStopRecoveryObserver struct {
	stopRecoveryObserver
	volume *api.StorageVolume
}

func (o *herdrStopRecoveryObserver) GetStoragePoolVolume(string, string, string) (*api.StorageVolume, string, error) {
	return o.volume, "volume-etag", nil
}

func TestAcknowledgedHerdrStopRecoveryRetainsIdentityVolume(t *testing.T) {
	ctx := t.Context()
	verifier, restricted := restrictedIncusVerifierFixture(t)
	c := candidateFixture()
	c.Environment.Binding = Binding{ServerID: "sha256:" + verifier.PinnedServerCertificateSHA256, Project: "team"}
	c.Herdr = &HerdrSpec{InstanceName: "herdr-fixture", ImageFingerprint: strings.Repeat("c", 64), StoragePool: "default", ManagementNetwork: "test-mgmt"}
	store, err := InitializeLocalProjectStateStore(filepath.Join(t.TempDir(), "project"), c.Environment.Binding)
	if err != nil {
		t.Fatal(err)
	}
	rev, err := store.CommitLocalCandidate(ctx, c.Environment, c.Environment.Binding, nil, c)
	if err != nil {
		t.Fatal(err)
	}
	writer := projectExecutionGrant{PeerSHA256: strings.Repeat("a", 64), ServerID: rev.ServerID, Project: rev.Project, EnvironmentID: rev.EnvironmentID, RevisionID: rev.ID, WorkloadID: "herdr-client", Operation: "herdr-stop"}
	e, err := store.beginProjectExecution(ctx, c.Environment, rev, writer)
	if err != nil {
		t.Fatal(err)
	}
	const taskID = "6916c8a6-9b7d-4abd-90b3-aedfec7ec7da"
	if err := e.beginEffect(ctx, "stop", writer); err != nil {
		t.Fatal(err)
	}
	if err := e.journal.recordDaemonOperation(ctx, taskID); err != nil {
		t.Fatal(err)
	}
	if err := e.journal.MarkApplied(); err != nil {
		t.Fatal(err)
	}
	id := e.journal.ID()
	if err := e.close(); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	resource := api.NewURL().Path("1.0", "instances", c.Herdr.InstanceName).Project(rev.Project).String()
	o := herdrStopRecoveryObserver{
		stopRecoveryObserver: stopRecoveryObserver{recoveryObserverFixture: recoveryObserverFixture{fixtureRestrictedIncusObserver: restricted,
			task: &api.Operation{ID: taskID, Class: api.OperationClassTask, StatusCode: api.Success, Description: "Stopping instance", CreatedAt: now, UpdatedAt: now, Resources: map[string][]string{"instances": {resource}}}},
			instance: &api.Instance{}},
		volume: &api.StorageVolume{},
	}
	i := o.instance
	i.Name, i.Project, i.Type, i.Status, i.CreatedAt = c.Herdr.InstanceName, rev.Project, "container", "Stopped", now.Add(-time.Minute)
	i.Config = map[string]string{"user.aginctus.managed": "true", "user.aginctus.resource": "infrastructure", "user.aginctus.role": "herdr-client", "user.aginctus.environment-id": rev.EnvironmentID, "volatile.base_image": c.Herdr.ImageFingerprint}
	i.ExpandedDevices = map[string]map[string]string{"state_system": {"type": "disk", "pool": "default", "source": "herdr-fixture-state-system", "path": "/var/lib/aginctus/state/system"}}
	v := o.volume
	v.Name, v.Project, v.Type, v.ContentType, v.CreatedAt = "herdr-fixture-state-system", rev.Project, "custom", "filesystem", now.Add(-time.Hour)
	v.Config = map[string]string{"user.aginctus.managed": "true", "user.aginctus.resource": "state-volume", "user.aginctus.instance": i.Name, "user.aginctus.state-class": "system", "user.aginctus.environment-id": rev.EnvironmentID}
	v.UsedBy = []string{resource}
	grant := writer
	grant.Operation = "herdr-recover"
	grant.PeerSHA256 = strings.Repeat("b", 64)
	v.CreatedAt = now.Add(time.Second)
	if err := store.recoverProjectExecution(ctx, c.Environment, rev, grant, id, &o, func() bool { return true }); err == nil {
		t.Fatal("replacement identity volume accepted")
	}
	v.CreatedAt = now.Add(-time.Hour)
	i.CreatedAt = now.Add(time.Second)
	if err := store.recoverProjectExecution(ctx, c.Environment, rev, grant, id, &o, func() bool { return true }); err == nil {
		t.Fatal("replacement instance accepted")
	}
	i.CreatedAt = now.Add(-time.Minute)
	task := o.task
	o.task = nil
	if err := store.recoverProjectExecution(ctx, c.Environment, rev, grant, id, &o, func() bool { return true }); err == nil {
		t.Fatal("missing acknowledged task accepted")
	}
	o.task = task
	wrong := grant
	wrong.Operation = "recover"
	if err := store.recoverProjectExecution(ctx, c.Environment, rev, wrong, id, &o, func() bool { return true }); err == nil {
		t.Fatal("ordinary workload recovery accepted for Herdr")
	}
	if err := store.recoverProjectExecution(ctx, c.Environment, rev, grant, id, &o, func() bool { return true }); err != nil {
		t.Fatal(err)
	}
	next, err := store.beginProjectExecution(ctx, c.Environment, rev, writer)
	if err != nil {
		t.Fatal(err)
	}
	if err := next.close(); err != nil {
		t.Fatal(err)
	}
}
