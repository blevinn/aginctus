package gateway

import (
	"bytes"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"github.com/blevinn/aginctus/internal/filestate"
	"github.com/blevinn/aginctus/internal/orchestration/environment"
	incus "github.com/lxc/incus/v7/client"
	"github.com/lxc/incus/v7/shared/api"
)

//go:embed guest/litellm_admin.py
var liteLLMAdminProgram string

var adminAlias = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
var adminSource = regexp.MustCompile(`^openai/[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
var adminSecretPattern = regexp.MustCompile(`^[!-~]+$`)

func validAdminSecret(s string) bool {
	return len(s) >= 16 && len(s) <= 4096 && adminSecretPattern.MatchString(s)
}

var errGatewayAdmin = errors.New("protected gateway administration unverified; inspect operation before retry")

type gatewayAdminReply struct {
	Verified bool   `json:"verified"`
	Key      string `json:"key,omitempty"`
}

type boundedAdminOutput struct {
	bytes.Buffer
	overflow bool
}

func (b *boundedAdminOutput) Write(p []byte) (int, error) {
	if len(p) > 8192-b.Len() {
		b.overflow = true
		return len(p), nil
	}
	return b.Buffer.Write(p)
}

// The private administrator source stays outside accepted state. The only
// secret returned from the guest is a newly issued scoped workload key.
func (e *protectedExecution) adminCall(ctx context.Context, action string, payload map[string]string) (gatewayAdminReply, error) {
	var reply gatewayAdminReply
	raw, err := json.Marshal(payload)
	if err != nil || len(raw) > 16384 {
		return reply, errGatewayAdmin
	}
	defer clear(raw)
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	var out boundedAdminOutput
	done := make(chan bool)
	op, err := e.sdk.ExecInstance(e.plan.pair.LiteLLM.Name, api.InstanceExecPost{Command: []string{"/app/.venv/bin/python", "-I", "-S", "-c", liteLLMAdminProgram, action}, WaitForWS: true},
		&incus.InstanceExecArgs{Stdin: io.NopCloser(bytes.NewReader(raw)), Stdout: &out, Stderr: io.Discard, DataDone: done})
	if err != nil || op == nil || op.WaitContext(ctx) != nil {
		return reply, errGatewayAdmin
	}
	select {
	case <-done:
	case <-ctx.Done():
		return reply, errGatewayAdmin
	}
	defer clear(out.Bytes())
	code, ok := op.Get().Metadata["return"].(float64)
	dec := json.NewDecoder(bytes.NewReader(out.Bytes()))
	dec.DisallowUnknownFields()
	if !ok || code != 0 || out.overflow || dec.Decode(&reply) != nil || dec.Decode(&struct{}{}) != io.EOF {
		return gatewayAdminReply{}, errGatewayAdmin
	}
	if action != "issue-key" && reply.Key != "" {
		return gatewayAdminReply{}, errGatewayAdmin
	}
	return reply, ctx.Err()
}

func (e *protectedExecution) adminGuard(ctx context.Context) error {
	if e.verifyPrivateGatewayNetwork(ctx) != nil {
		return errGatewayAdmin
	}
	images, _, err := e.pinnedImages(ctx)
	if err != nil {
		return errGatewayAdmin
	}
	material, err := e.credentialMaterial()
	if err != nil {
		return errGatewayAdmin
	}
	receipt, err := e.deliveryReceipt()
	if err != nil || e.verifyDelivery(ctx, receipt, material, images) != nil {
		return errGatewayAdmin
	}
	for _, spec := range []NativeGatewayInstanceSpec{e.plan.pair.Postgres, e.plan.pair.LiteLLM} {
		i, _, err := e.sdk.GetInstance(spec.Name)
		if err != nil || i == nil || i.Status != "Running" || !gatewayLauncherMatches(i, spec, e.plan.pair.Postgres.Name) {
			return errGatewayAdmin
		}
	}
	return e.guard(ctx)
}

func RegisterLocalProtectedGatewayModel(ctx context.Context, grantPath, operatorPath, alias, source, keyPath string) (id string, err error) {
	if !adminAlias.MatchString(alias) || !adminSource.MatchString(source) || !filepath.IsAbs(keyPath) || !trustedGatewayPath(filepath.Dir(keyPath)) {
		return "", errGatewayAdmin
	}
	e, err := openProtectedExecution(ctx, grantPath, operatorPath, "gateway-model-register")
	if err != nil {
		return "", err
	}
	id = e.session.ID()
	defer func() { err = errors.Join(err, e.finish(ctx, err == nil)) }()
	raw, err := filestate.ReadPrivateFile(keyPath, 4096)
	if err != nil {
		return id, errGatewayAdmin
	}
	defer clear(raw)
	key := string(bytes.TrimSpace(raw))
	if !validAdminSecret(key) || e.adminGuard(ctx) != nil {
		return id, errGatewayAdmin
	}
	if e.session.BeginEffect(ctx, "register-model") != nil || e.adminGuard(ctx) != nil {
		return id, errGatewayAdmin
	}
	reply, err := e.adminCall(ctx, "register-model", map[string]string{"model": alias, "source": source, "key": key})
	if err != nil || !reply.Verified || e.adminGuard(ctx) != nil || e.session.MarkApplied(ctx) != nil {
		return id, errGatewayAdmin
	}
	return id, nil
}

// A caller selects one exact accepted workload and one independently approved
// alias; the remote key alias is retained before the API call. Unknown results
// block the writer and never trigger automatic issuance retries.
type protectedWorkloadKey struct {
	Revision environment.AcceptedRevision `json:"revision"`
	Workload string                       `json:"workload"`
	Model    string                       `json:"model"`
	Alias    string                       `json:"alias"`
	Key      string                       `json:"key"`
	Verified bool                         `json:"verified"`
}

func (e *protectedExecution) keyRecordPath(workload, alias string) string {
	return filepath.Join(e.provenance.directory, workload+"-"+alias+"-key.json")
}
func ManageLocalProtectedGatewayKey(ctx context.Context, grantPath, operatorPath, workload, model, alias string, revoke bool) (id, keyAlias string, err error) {
	if !adminAlias.MatchString(workload) || !adminAlias.MatchString(model) || (revoke && !adminAlias.MatchString(alias)) || (!revoke && alias != "") {
		return "", "", errGatewayAdmin
	}
	operation, action := "gateway-key-issue", "issue-key"
	if revoke {
		operation, action = "gateway-key-revoke", "revoke-key"
	}
	e, err := openProtectedExecution(ctx, grantPath, operatorPath, operation)
	if err != nil {
		return "", "", err
	}
	id = e.session.ID()
	defer func() { err = errors.Join(err, e.finish(ctx, err == nil)) }()
	if (!revoke && !slices.Contains(e.candidate.SelectedWorkloads, workload)) || e.adminGuard(ctx) != nil {
		return id, "", errGatewayAdmin
	}
	if !revoke {
		var token [16]byte
		_, _ = rand.Read(token[:])
		alias = "aginctus-" + hex.EncodeToString(token[:])
	}
	keyAlias = alias
	path := e.keyRecordPath(workload, alias)
	var key protectedWorkloadKey
	payload := map[string]string{"model": model}
	if revoke {
		raw, err := filestate.ReadPrivateFile(path, 8192)
		if err != nil {
			return id, alias, errGatewayAdmin
		}
		defer clear(raw)
		if json.Unmarshal(raw, &key) != nil || !e.validKeyRecord(key, workload, model, alias) {
			return id, alias, errGatewayAdmin
		}
		if _, err := os.Lstat(path + ".revoked"); !errors.Is(err, os.ErrNotExist) {
			return id, alias, errGatewayAdmin
		}
		payload["key"] = key.Key
	} else {
		payload["keyAlias"] = alias
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return id, alias, errGatewayAdmin
		}
		// Nonsecret durable evidence before issuance. No automatic retry.
		intent := protectedWorkloadKey{Revision: e.revision, Workload: workload, Model: model, Alias: alias}
		if writeSuccessorEvidence(path+".intent", intent) != nil {
			return id, alias, errGatewayAdmin
		}
	}
	if e.session.BeginEffect(ctx, action) != nil || e.adminGuard(ctx) != nil {
		return id, alias, errGatewayAdmin
	}
	reply, err := e.adminCall(ctx, action, payload)
	if err != nil {
		return id, alias, errGatewayAdmin
	}
	if !revoke {
		if !validAdminSecret(reply.Key) || len(reply.Key) < 3 || reply.Key[:3] != "sk-" {
			return id, alias, errGatewayAdmin
		}
		key = protectedWorkloadKey{Revision: e.revision, Workload: workload, Model: model, Alias: alias, Key: reply.Key, Verified: reply.Verified}
		if writeSuccessorEvidence(path, key) != nil {
			return id, alias, errGatewayAdmin
		}
	}
	if !reply.Verified || e.adminGuard(ctx) != nil {
		return id, alias, errGatewayAdmin
	}
	if revoke {
		// Keep the exact private record until separately authorized guest
		// cleanup. The revocation marker never contains a secret.
		if writeSuccessorEvidence(path+".revoked", keyRevocation{Revision: e.revision, Workload: workload, Model: model, Alias: alias, Verified: true}) != nil {
			return id, alias, errGatewayAdmin
		}
	}
	if e.session.MarkApplied(ctx) != nil {
		return id, alias, errGatewayAdmin
	}
	return id, alias, nil
}

type keyRevocation struct {
	Revision environment.AcceptedRevision `json:"revision"`
	Workload string                       `json:"workload"`
	Model    string                       `json:"model"`
	Alias    string                       `json:"alias"`
	Verified bool                         `json:"verified"`
}

func (e *protectedExecution) validKeyRecord(k protectedWorkloadKey, workload, model, alias string) bool {
	// Historical keys must remain revocable after promotion or deselection.
	// The root-protected store is scoped to the same gateway environment.
	return k.Revision.ValidateIdentity() == nil && k.Revision.ServerID == e.revision.ServerID &&
		k.Revision.Project == e.revision.Project && k.Revision.EnvironmentID == e.revision.EnvironmentID &&
		k.Workload == workload && k.Model == model && k.Alias == alias && validAdminSecret(k.Key)
}
