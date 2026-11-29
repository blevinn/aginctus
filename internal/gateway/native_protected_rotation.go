package gateway

import (
	"context"
	_ "embed"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/blevinn/aginctus/internal/filestate"
	"github.com/blevinn/aginctus/internal/orchestration/environment"
	incus "github.com/lxc/incus/v7/client"
	"github.com/lxc/incus/v7/shared/api"
)

//go:embed guest/postgres_rotate.sh
var postgresRotateProgram string

func passwordRotationSuccessor(prior environment.AcceptedRevision, old environment.Candidate, next environment.AcceptedRevision, current environment.Candidate) bool {
	if prior.ValidateAgainst(old) != nil || next.ValidateAgainst(current) != nil ||
		old.Gateway == nil || current.Gateway == nil || !old.Environment.SameEnvironment(current.Environment) ||
		prior.ID != next.ParentID || prior.Generation == ^uint64(0) || prior.Generation+1 != next.Generation ||
		old.Gateway.CredentialVersion == current.Gateway.CredentialVersion {
		return false
	}
	spec := *old.Gateway
	spec.CredentialVersion = current.Gateway.CredentialVersion
	return spec == *current.Gateway
}

// RotateLocalProtectedPostgresPassword is intentionally offline and narrow:
// stopped pair, exact predecessor, unchanged topology/images/master/salt,
// retained database incarnation, and separately approved new credential
// version. Start only PostgreSQL; never bring LiteLLM or its relay up.
func RotateLocalProtectedPostgresPassword(ctx context.Context, grantPath, operatorPath, parentRevisionPath, parentCandidatePath, previousSecretPath string, volumeAt time.Time) (id string, err error) {
	if volumeAt.IsZero() || !filepath.IsAbs(previousSecretPath) || filepath.Clean(previousSecretPath) != previousSecretPath ||
		!trustedGatewayPath(filepath.Dir(previousSecretPath)) { return "", errCredentialDelivery }
	e, err := openProtectedExecution(ctx, grantPath, operatorPath, "gateway-rotate-postgres")
	if err != nil { return "", err }
	id = e.session.ID()
	defer func(){ err = errors.Join(err,e.finish(ctx,err==nil)) }()
	prior, old, err := readGatewayParent(parentRevisionPath,parentCandidatePath)
	if err != nil || !passwordRotationSuccessor(prior,old,e.revision,e.candidate) { return id,errCredentialDelivery }
	previous := *e
	previous.revision,previous.candidate = prior,old
	previous.grant.RevisionID = prior.ID
	previous.provenance = &LocalGatewayImageProvenance{directory:e.provenance.directory,protected:&previous.grant}
	loadOld := func()(GatewayCredentialMaterial,error){
		raw,err:=filestate.ReadPrivateFile(previousSecretPath,8192)
		if err!=nil { return GatewayCredentialMaterial{},errCredentialDelivery }
		defer clear(raw)
		return parseProtectedCredentialFile(raw,previous.grant,old.Gateway.CredentialVersion)
	}
	from,err:=loadOld()
	if err!=nil { return id,errCredentialDelivery }
	to,err:=e.credentialMaterial()
	if err!=nil || to.password==from.password || to.master!=from.master || to.salt!=from.salt { return id,errCredentialDelivery }
	receipt,err:=previous.deliveryReceipt()
	if err!=nil { return id,errCredentialDelivery }
	images,resolved,err:=previous.pinnedImages(ctx)
	if err!=nil { return id,errProtectedGateway }
	guard:=func(ctx context.Context,pgStatus string)error{
		if e.verifyPrivateGatewayNetwork(ctx)!=nil || ObserveNativeGatewayAttachmentsWithReader(ctx,e.plan.top,e.plan.devices,e.sdk)!=nil { return errProtectedGateway }
		oldNow,oldErr:=loadOld()
		newNow,newErr:=e.credentialMaterial()
		if oldErr!=nil || newErr!=nil || oldNow!=from || newNow!=to { return errCredentialDelivery }
		volume,etag,err:=e.sdk.GetStoragePoolVolume(e.candidate.Gateway.DatabasePool,"custom",e.plan.top.DatabaseVolume)
		if err!=nil || etag=="" || verifyGatewayVolume(volume,e.grant.ProtectedProject,e.grant.EnvironmentID,e.plan.top.DatabaseVolume,e.plan.pair.Postgres.Name)!=nil ||
			!volume.CreatedAt.Equal(volumeAt) || len(volume.UsedBy)!=1 { return errProtectedGateway }
		obs,err:=observePinnedGatewayInstances(ctx,e.plan.top,e.plan.pair,images,e.sdk)
		if err!=nil || len(obs)!=2 || obs[0].Status!=NativeGatewayCompatible || obs[1].Status!=NativeGatewayCompatible { return errProtectedGateway }
		for n,spec:=range []NativeGatewayInstanceSpec{e.plan.pair.Postgres,e.plan.pair.LiteLLM}{
			i,etag,err:=e.sdk.GetInstance(spec.Name)
			status,at:=pgStatus,receipt.PostgresCreatedAt
			if n==1 {status,at="Stopped",receipt.LiteLLMCreatedAt}
			if err!=nil || i==nil || etag=="" || i.Status!=status || !i.CreatedAt.Equal(at) || i.Stateful ||
				!gatewayLauncherMatches(i,spec,e.plan.pair.Postgres.Name) || !equalNativeDevices(i.ExpandedDevices,spec.Devices){ return errProtectedGateway }
		}
		return ctx.Err()
	}
	oldEntries,newEntries:=gatewayCredentialEntries(e.plan.pair,from),gatewayCredentialEntries(e.plan.pair,to)
	readAll:=func(entries []gatewayCredentialEntry)bool{
		for _,entry:=range entries { if !gatewayCredentialReadback(e.sdk,entry){return false} }
		return true
	}
	receipt.Revision,receipt.Version=e.revision,to.version
	receiptPath:=filepath.Join(e.provenance.directory,e.revision.ID+"-delivery.json")
	if existing,readErr:=e.readDeliveryReceipt(receiptPath);readErr==nil {
		if existing!=receipt || e.verifyDelivery(ctx,receipt,to,images)!=nil {return id,errCredentialDelivery}
		return id,nil
	} else if !errors.Is(readErr,os.ErrNotExist){ return id,errCredentialDelivery }
	if guard(ctx,"Stopped")!=nil || !readAll(oldEntries){ return id,errCredentialDelivery }
	pg:=e.plan.pair.Postgres.Name
	transition:=func(action,before,after string)error{
		if guard(ctx,before)!=nil || e.session.BeginEffect(ctx,action+"-postgres")!=nil || guard(ctx,before)!=nil{return errProtectedGateway}
		_,etag,err:=e.sdk.GetInstance(pg)
		if err!=nil || etag==""{return errProtectedGateway}
		op,err:=e.sdk.UpdateInstanceState(pg,api.InstanceStatePut{Action:action,Timeout:-1,Force:false},etag)
		if err!=nil || op==nil || e.session.RecordDaemonOperation(ctx,op.Get().ID)!=nil || op.WaitContext(ctx)!=nil ||
			guard(ctx,after)!=nil || e.session.MarkApplied(ctx)!=nil{return errProtectedGateway}
		return nil
	}
	if err:=transition("start","Stopped","Running");err!=nil{return id,err}
	// Wait for actual old SCRAM authentication before the password mutation.
	physical:=e.candidate.Environment
	physical.Binding.Project=e.grant.ProtectedProject
	probe:=protectedRuntimeSDK{e.sdk,e,ctx,func(ctx context.Context)error{return guard(ctx,"Running")}}
	wait,cancel:=context.WithTimeout(ctx,2*time.Minute)
	for {
		if VerifyNativeGatewayPostgresReadyWithClient(wait,physical,physical.Binding,probe)==nil { break }
		select {case <-wait.Done():cancel();return id,errCredentialDelivery;case <-time.After(time.Second):}
	}
	cancel()
	if guard(ctx,"Running")!=nil || !readAll(oldEntries) || e.session.BeginEffect(ctx,"rotate-postgres-password")!=nil || guard(ctx,"Running")!=nil {return id,errCredentialDelivery}
	done:=make(chan bool)
	op,err:=e.sdk.ExecInstance(pg,api.InstanceExecPost{Command:[]string{"env","-i","PATH=/usr/local/bin:/usr/bin:/bin","sh","-c",postgresRotateProgram},WaitForWS:true},
		&incus.InstanceExecArgs{Stdin:io.NopCloser(strings.NewReader(to.password+"\n")),Stdout:io.Discard,Stderr:io.Discard,DataDone:done})
	if err!=nil||op==nil||op.WaitContext(ctx)!=nil{return id,errCredentialDelivery}
	select{case <-done:case <-ctx.Done():return id,errCredentialDelivery}
	code,ok:=op.Get().Metadata["return"].(float64)
	if !ok||code!=0||guard(ctx,"Running")!=nil||e.session.MarkApplied(ctx)!=nil{return id,errCredentialDelivery}
	if err:=transition("stop","Running","Stopped");err!=nil{return id,err}
	// Replace only the three password-bearing files after stopped exact
	// old readback. Any lost response leaves the delivery effect unresolved.
	if !readAll(oldEntries)||guard(ctx,"Stopped")!=nil||e.session.BeginEffect(ctx,"deliver")!=nil{return id,errCredentialDelivery}
	for n,entry:=range newEntries{
		if entry.data==oldEntries[n].data{continue}
		if guard(ctx,"Stopped")!=nil || !gatewayCredentialReadback(e.sdk,oldEntries[n]) {return id,errCredentialDelivery}
		if e.sdk.CreateInstanceFile(entry.guest,entry.path,incus.InstanceFileArgs{UID:entry.uid,GID:entry.gid,Mode:entry.mode,Type:"file",WriteMode:"overwrite",Content:strings.NewReader(entry.data)})!=nil ||
			!gatewayCredentialReadback(e.sdk,entry){return id,errCredentialDelivery}
	}
	if !readAll(newEntries)||guard(ctx,"Stopped")!=nil{return id,errCredentialDelivery}
	for i,spec:=range []environment.GatewayImageSpec{e.candidate.Gateway.Postgres,e.candidate.Gateway.LiteLLM}{
		role:=gatewayRoles[i]
		evidence:=[]NativeGatewayCreateImage{images.Postgres,images.LiteLLM}[i].Evidence
		metadata,err:=projectRuntimeMetadata(e.grant,role,spec,evidence,resolved[i])
		if err!=nil||guard(ctx,"Stopped")!=nil{return id,errProtectedGateway}
		if _,err:=metadata.resolve(e.grant,role,spec,evidence);err!=nil{return id,errProtectedGateway}
		got,err:=e.provenance.ExistingImageEvidence(ctx,e.revision,role)
		if errors.Is(err,errGatewayProvenanceAbsent){
			if e.provenance.record(ctx,e.revision,role,evidence)!=nil{return id,errProtectedGateway}
		}else if err!=nil||got!=evidence{return id,errProtectedGateway}
		if writeSuccessorEvidence(e.runtimeMetadataPath(role),metadata)!=nil{return id,errProtectedGateway}
	}
	if e.verifyDelivery(ctx,receipt,to,images)!=nil||writeSuccessorEvidence(receiptPath,receipt)!=nil||e.session.MarkApplied(ctx)!=nil{return id,errCredentialDelivery}
	return id,guard(ctx,"Stopped")
}
