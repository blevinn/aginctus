package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/netip"
	"os"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/blevinn/aginctus/internal/filestate"
	"github.com/blevinn/aginctus/internal/orchestration/environment"
	"github.com/blevinn/aginctus/internal/orchestration/native"
	incus "github.com/lxc/incus/v7/client"
	"github.com/lxc/incus/v7/shared/api"
)

func guestGatewayAction(ctx context.Context,sdk incus.InstanceServer,instance,action string,raw []byte)(int,error){
	ctx,cancel:=context.WithTimeout(ctx,30*time.Second)
	defer cancel()
	done:=make(chan bool)
	op,err:=sdk.ExecInstance(instance,api.InstanceExecPost{Command:[]string{"/run/current-system/sw/bin/aginctus-opencode-gateway-provision",action},WaitForWS:true},
		&incus.InstanceExecArgs{Stdin:io.NopCloser(bytes.NewReader(raw)),Stdout:io.Discard,Stderr:io.Discard,DataDone:done})
	if err!=nil||op==nil||op.WaitContext(ctx)!=nil{return -1,errGatewayAdmin}
	select{case <-done:case <-ctx.Done():return -1,errGatewayAdmin}
	code,ok:=op.Get().Metadata["return"].(float64)
	if !ok||code!=float64(int(code)){return -1,errGatewayAdmin}
	return int(code),ctx.Err()
}

// Deliver or clear exactly one selected workload key over the caller's
// restricted logical-project connection. The admin SDK is never used to
// execute a workload command. Clearance requires positively revoked access.
func DeliverLocalProtectedWorkloadKey(ctx context.Context,grantPath,operatorPath,hostGrantPath,workload,model,alias,upstreamIP string,instanceAt time.Time,clearKey bool)(id string,err error){
	if !adminAlias.MatchString(workload)||!adminAlias.MatchString(model)||!adminAlias.MatchString(alias)||instanceAt.IsZero(){return "",errGatewayAdmin}
	operation,action:="gateway-key-deliver","deliver-key"
	if clearKey{operation,action="gateway-key-clear","clear-key"}
	e,err:=openProtectedExecution(ctx,grantPath,operatorPath,operation)
	if err!=nil{return "",err}
	id=e.session.ID()
	defer func(){err=errors.Join(err,e.finish(ctx,err==nil))}()
	wg,err:=environment.ReadWorkloadHostGrant(hostGrantPath)
	if err!=nil||wg.ServerID!=e.grant.ServerID||wg.Project!=e.grant.Project||wg.EnvironmentID!=e.grant.EnvironmentID||wg.WorkloadID!=workload{return id,errGatewayAdmin}
	prefix,err:=netip.ParsePrefix(wg.IPv4Address)
	if err!=nil{return id,errGatewayAdmin}
	listenIP:=prefix.Addr().String()
	operator,err:=environment.ReadRestrictedOperatorReadConfig(operatorPath)
	if err!=nil||operator.Project!=wg.Project{return id,errGatewayAdmin}
	sdk,err:=environment.OpenExplicitRestrictedIncusProject(ctx,operator.Connection())
	if err!=nil{return id,errGatewayAdmin}
	defer sdk.Disconnect()
	var fingerprint string
	for _,w:=range e.candidate.Workloads{
		if w.ID==workload&&w.InstanceName==wg.Instance&&w.InstanceType=="container"&&w.EnsureRunning&&len(w.Profiles)==0&&w.Native!=nil&&w.Native.Runtime=="opencode"&&w.Native.StoragePool==wg.Pool&&w.Native.ManagementNetwork==wg.Bridge{
			fingerprint=w.ImageFingerprint
		}
	}
	if fingerprint==""||!slices.Contains(e.candidate.SelectedWorkloads,workload){return id,errGatewayAdmin}
	path:=e.keyRecordPath(workload,alias)
	load:=func()(protectedWorkloadKey,error){
		var k protectedWorkloadKey
		raw,err:=filestate.ReadPrivateFile(path,8192)
		if err!=nil{return k,errGatewayAdmin}
		defer clear(raw)
		if json.Unmarshal(raw,&k)!=nil||!e.validKeyRecord(k,workload,model,alias){return protectedWorkloadKey{},errGatewayAdmin}
		return k,nil
	}
	key,err:=load()
	if err!=nil||(!clearKey&&(!key.Verified||key.Revision!=e.revision)){return id,errGatewayAdmin}
	revocationState:=func()bool{
		raw,err:=filestate.ReadPrivateFile(path+".revoked",8192)
		if !clearKey{return errors.Is(err,os.ErrNotExist)}
		var r keyRevocation
		return err==nil&&json.Unmarshal(raw,&r)==nil&&r.Verified&&r.Workload==workload&&r.Model==model&&r.Alias==alias&&r.Revision.ValidateIdentity()==nil&&
			r.Revision.ServerID==e.revision.ServerID&&r.Revision.Project==e.revision.Project&&r.Revision.EnvironmentID==e.revision.EnvironmentID
	}
	devices:=map[string]map[string]string{"root":{"type":"disk","pool":wg.Pool,"path":"/"},"management":{"type":"nic","network":wg.Bridge,"name":"eth0"}}
	guard:=func(ctx context.Context)error{
		now,err:=environment.ReadWorkloadHostGrant(hostGrantPath)
		k,kerr:=load()
		if err!=nil||now!=wg||kerr!=nil||k!=key||!revocationState()||e.adminGuard(ctx)!=nil||
			native.VerifyProjectTransport(ctx,sdk,e.candidate.Environment.Binding,operator.TrustedServerSHA256)!=nil||
			PreflightLocalGatewayRelay(ctx,grantPath,operatorPath,hostGrantPath,wg.Bridge,listenIP,upstreamIP)!=nil{return errGatewayAdmin}
		i,etag,err:=sdk.GetInstance(wg.Instance)
		if err!=nil||i==nil||etag==""||i.Project!=wg.Project||i.Name!=wg.Instance||i.Status!="Running"||i.Type!="container"||
			i.Stateful||i.Ephemeral||!i.CreatedAt.Equal(instanceAt)||len(i.Profiles)!=0||i.Config["volatile.base_image"]!=fingerprint||
			!reflect.DeepEqual(i.Devices,devices)||!reflect.DeepEqual(i.ExpandedDevices,devices){return errGatewayAdmin}
		for _,cfg:=range []map[string]string{i.Config,i.ExpandedConfig}{
			for name,want:=range map[string]string{"user.aginctus.managed":"true","user.aginctus.resource":"workload","user.aginctus.role":"agent-workload","user.aginctus.workload":workload,"user.aginctus.runtime":"opencode","user.aginctus.environment-id":wg.EnvironmentID}{
				if cfg[name]!=want{return errGatewayAdmin}
			}
			for name:=range cfg{if strings.HasPrefix(name,"raw.")||strings.HasPrefix(name,"security."){return errGatewayAdmin}}
		}
		return ctx.Err()
	}
	if guard(ctx)!=nil{return id,errGatewayAdmin}
	probe:="verify-key"
	if clearKey{probe="verify-revoked"}
	reply,err:=e.adminCall(ctx,probe,map[string]string{"model":model,"key":key.Key})
	if err!=nil||!reply.Verified||guard(ctx)!=nil{return id,errGatewayAdmin}
	payload,err:=json.Marshal(map[string]string{"endpoint":"http://"+listenIP+":4000/v1","model":model,"key":key.Key})
	if err!=nil{return id,errGatewayAdmin}
	defer clear(payload)
	mode:="--native-inspect"
	if clearKey{mode="--native-clear-inspect"}
	status,err:=guestGatewayAction(ctx,sdk,wg.Instance,mode,payload)
	if err!=nil||guard(ctx)!=nil{return id,errGatewayAdmin}
	if (clearKey&&status==3)||(!clearKey&&status==0){return id,nil}
	if (clearKey&&status!=0)||(!clearKey&&status!=3){return id,errGatewayAdmin}
	mode="--native"
	if clearKey{mode="--native-clear"}
	if e.session.BeginEffect(ctx,action)!=nil||guard(ctx)!=nil{return id,errGatewayAdmin}
	status,err=guestGatewayAction(ctx,sdk,wg.Instance,mode,payload)
	if err!=nil||status!=0||guard(ctx)!=nil{return id,errGatewayAdmin}
	if clearKey{mode="--native-clear-inspect"}else{mode="--native-inspect"}
	status,err=guestGatewayAction(ctx,sdk,wg.Instance,mode,payload)
	if err!=nil||clearKey&&status!=3||!clearKey&&status!=0||guard(ctx)!=nil||e.session.MarkApplied(ctx)!=nil{return id,errGatewayAdmin}
	// A revoked key record is deliberately retained privately for audit and
	// cleanup retry. The gateway denies its use; never expose it to logs.
	return id,nil
}
