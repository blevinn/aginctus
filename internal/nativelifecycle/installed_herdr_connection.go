package nativelifecycle

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
	"time"

	herdrops "github.com/blevinn/aginctus/internal/cli/operations/herdr"
	"github.com/blevinn/aginctus/internal/incus/statevolume"
	"github.com/blevinn/aginctus/internal/orchestration/environment"
	"github.com/blevinn/aginctus/internal/orchestration/native"
	incus "github.com/lxc/incus/v7/client"
	"github.com/lxc/incus/v7/shared/api"
)

var errConnectionUnverified = errors.New("native Herdr connection or authority unverified")

// limitedGuestOutput retains only bounded protocol output. Discard overflow
// without failing the websocket copy; never expose arbitrary guest stderr.
type limitedGuestOutput struct {
	bytes.Buffer
	overflow bool
}

func (w *limitedGuestOutput) Write(p []byte) (int, error) {
	if len(p) > 65536-w.Len() {
		w.overflow = true
		return len(p), nil
	}
	_, _ = w.Buffer.Write(p)
	return len(p), nil
}

func scopedGuestExec(ctx context.Context, sdk incus.InstanceServer, instance, input string, command []string) (string, int, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var out limitedGuestOutput
	done := make(chan bool)
	op, err := sdk.ExecInstance(instance, api.InstanceExecPost{Command: command, WaitForWS: true},
		&incus.InstanceExecArgs{Stdin: io.NopCloser(strings.NewReader(input)), Stdout: &out, Stderr: io.Discard, DataDone: done})
	if err != nil || op == nil || op.WaitContext(ctx) != nil {
		return "", -1, errConnectionUnverified
	}
	select {
	case <-done:
	case <-ctx.Done():
		return "", -1, errConnectionUnverified
	}
	code, ok := op.Get().Metadata["return"].(float64)
	if !ok || code != float64(int(code)) || out.overflow {
		return "", -1, errConnectionUnverified
	}
	if code != 0 {
		return "", int(code), errConnectionUnverified
	}
	return out.String(), 0, ctx.Err()
}

func connectionAction(command []string) string {
	if len(command) < 2 {
		return ""
	}
	if command[1] == "reconcile" {
		switch command[0] {
		case "aginctus-ssh-authorize":
			return "ssh-authorize"
		case "aginctus-ssh-host-trust":
			return "ssh-pin"
		case "aginctus-ssh-machine-config":
			return "ssh-configure"
		}
	}
	if command[0] == "aginctus-ssh-client-identity" && command[1] == "ensure" { return "ssh-identity-ensure" }
	if command[1] == "remove" || command[1] == "remove-exact" {
		switch command[0] {
		case "aginctus-ssh-authorize": return "ssh-revoke"
		case "aginctus-ssh-host-trust": return "ssh-unpin"
		case "aginctus-ssh-machine-config": return "ssh-unconfigure"
		}
	}
	if len(command) >= 3 && command[0] == "herdr" && command[1] == "machine" {
		switch command[2] { case "add": return "herdr-register"; case "remove": return "herdr-unregister" }
	}
	return ""
}

func verifyConnectionGuest(i *api.Instance, project, name, fingerprint string, at time.Time, markers map[string]string, devices map[string]map[string]string) bool {
	if i == nil || i.Project != project || i.Name != name || i.Type != "container" || i.Status != "Running" ||
		i.Stateful || i.Ephemeral || at.IsZero() || !i.CreatedAt.Equal(at) || len(i.Profiles) != 0 ||
		i.Config["volatile.base_image"] != fingerprint || !reflect.DeepEqual(i.Devices, devices) || !reflect.DeepEqual(i.ExpandedDevices, devices) {
		return false
	}
	for key, value := range markers {
		if i.Config[key] != value || i.ExpandedConfig[key] != value {
			return false
		}
	}
	for _, config := range []map[string]string{i.Config, i.ExpandedConfig} {
		for key := range config {
			if strings.HasPrefix(key, "raw.") || strings.HasPrefix(key, "security.") {
				return false
			}
		}
	}
	return true
}

// ConnectInstalledHerdr reuses the existing guest-owned SSH identity, public
// authorization, strict host pin and saved machine registration. The actual
// caller's restricted Incus transport is the only guest-exec authority.
// No default-project fallback, host shell, private-key export or auto-rotation.
func ConnectInstalledHerdr(ctx context.Context, configPath, workloadGrantPath, herdrGrantPath, project, id, revision, workloadID string, workloadAt, herdrAt, volumeAt time.Time, bootstrap, detach bool) (operationID string, err error) {
	if bootstrap && detach { return "", errConnectionUnverified }
	operation := "herdr-connect"
	if bootstrap { operation = "herdr-connect-bootstrap" }
	if detach { operation = "herdr-disconnect" }
	wg, err := environment.ReadWorkloadHostGrant(workloadGrantPath)
	if err != nil { return "", errConnectionUnverified }
	hg, err := environment.ReadWorkloadHostGrant(herdrGrantPath)
	if err != nil { return "", errConnectionUnverified }
	operator, err := environment.ReadRestrictedOperatorReadConfig(configPath)
	if err != nil || project != operator.Project || wg.Project != project || hg.Project != project ||
		wg.EnvironmentID != id || hg.EnvironmentID != id || wg.WorkloadID != workloadID || hg.WorkloadID != "herdr-client" ||
		wg.ServerID != "sha256:"+operator.TrustedServerSHA256 || hg.ServerID != wg.ServerID ||
		wg.Bridge != hg.Bridge || wg.Pool != hg.Pool || workloadAt.IsZero() || herdrAt.IsZero() || volumeAt.IsZero() {
		return "", errConnectionUnverified
	}
	sdk, err := environment.OpenExplicitRestrictedIncusProject(ctx, operator.Connection())
	if err != nil { return "", errConnectionUnverified }
	defer sdk.Disconnect()
	session, c, closeReads, err := environment.OpenProjectExecution(ctx, operator, project, id, revision, workloadID, operation)
	if err != nil { return "", err }
	defer closeReads()
	operationID = session.ID()
	defer func() {
		finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		err = errors.Join(err, session.Finish(finish, err == nil))
	}()
	h := c.Herdr
	if h == nil || h.InstanceName != hg.Instance || h.StoragePool != hg.Pool || h.ManagementNetwork != hg.Bridge ||
		!slices.Contains(c.SelectedWorkloads, workloadID) || session.Revision().ValidateAgainst(c) != nil {
		return operationID, errConnectionUnverified
	}
	var fingerprint string
	for _, w := range c.Workloads {
		if w.ID == workloadID && w.InstanceName == wg.Instance && w.InstanceType == "container" && w.EnsureRunning &&
			len(w.Profiles) == 0 && w.Native != nil && w.Native.Runtime == "opencode" &&
			w.Native.StoragePool == wg.Pool && w.Native.ManagementNetwork == wg.Bridge {
			fingerprint = w.ImageFingerprint
		}
	}
	if fingerprint == "" || wg.Instance == hg.Instance || !herdrops.ManagedSSHHostAlias.MatchString(wg.Instance) {
		return operationID, errConnectionUnverified
	}
	v := statevolume.Volume{Pool: hg.Pool, Instance: hg.Instance, Class: "system", Project: project, EnvironmentID: id}
	common := func(g environment.WorkloadHostGrant) map[string]map[string]string {
		return map[string]map[string]string{"root": {"type":"disk","path":"/","pool":g.Pool}, "management":{"type":"nic","network":g.Bridge,"name":"eth0"}}
	}
	hd, wd := common(hg), common(wg)
	hd["state_system"] = map[string]string{"type":"disk","pool":hg.Pool,"source":v.Name(),"path":"/var/lib/aginctus/state/system"}
	guard := func(ctx context.Context) error {
		nowW, werr := environment.ReadWorkloadHostGrant(workloadGrantPath)
		nowH, herr := environment.ReadWorkloadHostGrant(herdrGrantPath)
		if werr != nil || herr != nil || nowW != wg || nowH != hg ||
			native.VerifyProjectTransport(ctx, sdk, c.Environment.Binding, operator.TrustedServerSHA256) != nil ||
			verifyWorkloadBridge(ctx, wg) != nil || verifyWorkloadBridge(ctx, hg) != nil || session.Check(ctx) != nil {
			return errConnectionUnverified
		}
		p, _, err := sdk.GetProject(project)
		if err != nil || p == nil || p.Config["restricted"] != "true" || p.Config["restricted.networks.access"] != wg.Bridge ||
			p.Config["restricted.storage-pools.access"] != wg.Pool || p.Config["features.storage.volumes"] != "true" {
			return errConnectionUnverified
		}
		hi, _, herr := sdk.GetInstance(hg.Instance)
		wi, _, werr := sdk.GetInstance(wg.Instance)
		volume, _, verr := sdk.GetStoragePoolVolume(v.Pool, "custom", v.Name())
		if herr != nil || werr != nil || verr != nil || statevolume.Verify(v, volume) != nil || !volume.CreatedAt.Equal(volumeAt) || len(volume.UsedBy) != 1 ||
			!verifyConnectionGuest(hi,project,hg.Instance,h.ImageFingerprint,herdrAt,map[string]string{"user.aginctus.managed":"true","user.aginctus.resource":"infrastructure","user.aginctus.role":"herdr-client","user.aginctus.environment-id":id},hd) ||
			!verifyConnectionGuest(wi,project,wg.Instance,fingerprint,workloadAt,map[string]string{"user.aginctus.managed":"true","user.aginctus.resource":"workload","user.aginctus.role":"agent-workload","user.aginctus.runtime":"opencode","user.aginctus.workload":workloadID,"user.aginctus.environment-id":id},wd) {
			return errConnectionUnverified
		}
		return ctx.Err()
	}
	exec := func(ctx context.Context, instance, stdin string, command ...string) (string, int, error) {
		if (instance != wg.Instance && instance != hg.Instance) || guard(ctx) != nil {
			return "", -1, errConnectionUnverified
		}
		action := connectionAction(command)
		if action != "" && (session.BeginEffect(ctx, action) != nil || guard(ctx) != nil) {
			return "", -1, errConnectionUnverified
		}
		output, status, err := scopedGuestExec(ctx, sdk, instance, stdin, command)
		if guard(ctx) != nil { return "", -1, errConnectionUnverified }
		if err == nil && action != "" && session.MarkApplied(ctx) != nil { return "", -1, errConnectionUnverified }
		return output, status, err
	}
	target := herdrops.ConnectionTarget{ClientName:hg.Instance, WorkloadName:wg.Instance, WorkloadID:workloadID}
	actions := herdrops.Actions{AuthorizeExec:exec, TrustExec:exec, MachineExec:exec,
		CheckRunningPair:func(ctx context.Context, client,name,logical string)error{
			if client!=hg.Instance || name!=wg.Instance || logical!=workloadID{return errConnectionUnverified}
			return guard(ctx)
		}}
	if detach { return operationID, disconnectHerdr(ctx, target, exec) }
	// Mount verification precedes identity inspection or creation. An absent
	// manifest is not implicit authority to regenerate a key.
	if _, _, err := exec(ctx,hg.Instance,"","mountpoint","-q","/var/lib/aginctus/state/system"); err != nil { return operationID, errConnectionUnverified }
	if _, _, err := exec(ctx,hg.Instance,"","mountpoint","-q","/var/lib/aginctus/ssh"); err != nil { return operationID, errConnectionUnverified }
	if _, status, err := exec(ctx,hg.Instance,"","aginctus-ssh-client-identity","inspect"); err != nil {
		if !bootstrap || status != 3 { return operationID, errConnectionUnverified }
		raw, _, err := exec(ctx,hg.Instance,"","aginctus-ssh-client-identity","ensure")
		if err != nil { return operationID, errConnectionUnverified }
		if _, err := herdrops.ParsePublicIdentity(raw); err != nil { return operationID, errConnectionUnverified }
	}
	if err := herdrops.AuthorizeTarget(ctx,target,actions); err != nil { return operationID, errConnectionUnverified }
	if err := herdrops.RegisterTarget(ctx,target,actions,func(ctx context.Context)error{return herdrops.PinTarget(ctx,target,actions)}); err != nil {
		return operationID, errConnectionUnverified
	}
	if _, err := remoteWorkspaceCount(ctx,target,exec); err != nil { return operationID, err }
	return operationID, guard(ctx)
}

func remoteWorkspaceCount(ctx context.Context, target herdrops.ConnectionTarget, exec herdrops.GuestExec) (int,error) {
	raw,_,err := exec(ctx,target.ClientName,"","herdr","--machine",target.WorkloadName,"workspace","list")
	if err != nil { return 0, errConnectionUnverified }
	var response struct { Result struct { Type string; Workspaces []json.RawMessage } }
	if json.Unmarshal([]byte(raw), &response) != nil || response.Result.Type != "workspace_list" || response.Result.Workspaces == nil { return 0, errConnectionUnverified }
	return len(response.Result.Workspaces),nil
}

// Detach is explicit and only allowed after the operator has quiesced remote
// work. A zero-workspace observation does not attest to unrelated SSH sessions.
func disconnectHerdr(ctx context.Context, target herdrops.ConnectionTarget, exec herdrops.GuestExec) error {
	client, alias := target.ClientName,target.WorkloadName
	identity,_,err := exec(ctx,client,"","aginctus-ssh-client-identity","inspect")
	if err != nil { return errConnectionUnverified }
	key,err := herdrops.ParsePublicIdentity(identity)
	if err != nil { return errConnectionUnverified }
	generation := strings.TrimPrefix(strings.Fields(key)[2],"aginctus:")
	installed,_,err := exec(ctx,alias,"","aginctus-ssh-authorize","inspect","agent")
	if err != nil || herdrops.VerifyManagedAuthorization(key,installed) != nil { return errConnectionUnverified }
	raw,_,err := exec(ctx,alias,"","cat","/etc/ssh/ssh_host_ed25519_key.pub")
	if err != nil { return errConnectionUnverified }
	hostKey,err := herdrops.ParseWorkloadHostKey(raw)
	if err != nil { return errConnectionUnverified }
	pinned,_,err := exec(ctx,client,"","aginctus-ssh-host-trust","inspect",alias)
	if err != nil || strings.TrimSpace(pinned) != alias+" "+hostKey { return errConnectionUnverified }
	raw,_,err = exec(ctx,alias,"","ip","-4","-o","addr","show","dev","eth0")
	if err != nil { return errConnectionUnverified }
	address,err := herdrops.ParseManagementAddress(raw)
	if err != nil { return errConnectionUnverified }
	if _,_,err := exec(ctx,client,"","aginctus-ssh-machine-config","inspect",alias,address,generation); err != nil { return errConnectionUnverified }
	raw,_,err = exec(ctx,client,"","herdr","machine","list","--json")
	if err != nil { return errConnectionUnverified }
	var rows []struct { ID string; Label string; Target string; Session string; Enabled bool }
	if json.Unmarshal([]byte(raw), &rows) != nil { return errConnectionUnverified }
	profile := ""
	for _,row := range rows {
		if row.Label == alias {
			if profile != "" || row.ID == "" || strings.HasPrefix(row.ID,"-") || row.Target != alias || row.Session != "default" || !row.Enabled { return errConnectionUnverified }
			profile = row.ID
		} else if row.Target == alias { return errConnectionUnverified }
	}
	if profile == "" { return errConnectionUnverified }
	count,err := remoteWorkspaceCount(ctx,target,exec)
	if err != nil || count != 0 { return errConnectionUnverified }
	if _,_,err := exec(ctx,client,"","herdr","machine","remove",profile); err != nil { return errConnectionUnverified }
	raw,_,err = exec(ctx,client,"","herdr","machine","list","--json")
	if err != nil { return errConnectionUnverified }
	machines,err := herdrops.ParseSavedMachines(raw)
	if err != nil { return errConnectionUnverified }
	for _,m := range machines { if m.Label == alias || m.SSHTarget == alias { return errConnectionUnverified } }
	if _,_,err := exec(ctx,alias,key+"\n","aginctus-ssh-authorize","remove-exact","agent"); err != nil { return errConnectionUnverified }
	if _,code,_ := exec(ctx,alias,"","aginctus-ssh-authorize","inspect","agent"); code != 3 { return errConnectionUnverified }
	if _,_,err := exec(ctx,client,"","aginctus-ssh-machine-config","remove",alias,address,generation); err != nil { return errConnectionUnverified }
	if _,code,_ := exec(ctx,client,"","aginctus-ssh-machine-config","inspect",alias,address,generation); code != 3 { return errConnectionUnverified }
	if _,_,err := exec(ctx,client,hostKey+"\n","aginctus-ssh-host-trust","remove",alias); err != nil { return errConnectionUnverified }
	if _,code,_ := exec(ctx,client,"","aginctus-ssh-host-trust","inspect",alias); code != 3 { return errConnectionUnverified }
	return nil
}
