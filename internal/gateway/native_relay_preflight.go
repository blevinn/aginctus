package gateway

import (
	"context"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/blevinn/aginctus/internal/orchestration/environment"
	"github.com/blevinn/aginctus/internal/orchestration/managementnetwork"
	incus "github.com/lxc/incus/v7/client"
)

// PreflightLocalGatewayRelay performs an explicit root-only observation.
// It gives no administrator credentials to the unprivileged relay and does
// not change networks, firewall rules, accepted state or Incus resources.
func PreflightLocalGatewayRelay(ctx context.Context, grantPath, operatorPath, hostGrantPath, bridge, listenIP, upstreamIP string) error {
	if ctx.Err()!=nil || os.Getuid()!=0 || os.Geteuid()!=0 || !trustedGatewayPath(filepath.Dir(operatorPath)){
		return errGatewayRelay
	}
	local,err:=relayAddress(listenIP)
	if err!=nil{return err}
	upstream,err:=relayAddress(upstreamIP)
	if err!=nil||local==upstream{return errGatewayRelay}
	g,err:=environment.ReadProtectedGatewayGrant(grantPath)
	if err!=nil{return errGatewayRelay}
	wg,err:=environment.ReadWorkloadHostGrant(hostGrantPath)
	if err!=nil || wg.ServerID!=g.ServerID || wg.Project!=g.Project || wg.EnvironmentID!=g.EnvironmentID ||
		wg.Bridge!=bridge || wg.IPv4NAT || wg.IPv4Routing || wg.IPv6Address!="none" ||
		(wg.IPv4DHCPGateway!=""&&wg.IPv4DHCPGateway!="none"){
		return errGatewayRelay
	}
	prefix,err:=netip.ParsePrefix(wg.IPv4Address)
	if err!=nil||prefix.Addr()!=local||prefix.Contains(upstream){return errGatewayRelay}
	reads,closeReads,err:=environment.OpenProductionOperatorReads(ctx,operatorPath)
	if err!=nil{return errGatewayRelay}
	defer closeReads()
	if reads.AcceptedSnapshot==nil{return errGatewayRelay}
	r,c,err:=reads.AcceptedSnapshot.ReadAcceptedSnapshot(ctx,g.Project,g.EnvironmentID)
	if err!=nil||g.VerifyCandidate(r,c)!=nil||c.Gateway.ManagementNetwork==bridge||c.Gateway.EgressNetwork!=""||!c.Gateway.EnsureRunning{
		return errGatewayRelay
	}
	selected:=false
	for _,w:=range c.Workloads{
		if w.ID==wg.WorkloadID && w.InstanceName==wg.Instance && w.Native!=nil && w.Native.Runtime=="opencode" &&
			w.Native.ManagementNetwork==bridge && w.Native.StoragePool==wg.Pool && slices.Contains(c.SelectedWorkloads,w.ID){selected=true}
	}
	if !selected{return errGatewayRelay}
	server,err:=incus.ConnectIncusUnixWithContext(ctx,protectedGatewaySocket,&incus.ConnectionArgs{SkipGetServer:true})
	if err!=nil{return errGatewayRelay}
	defer server.Disconnect()
	sdk:=server.UseProject(g.ProtectedProject)
	plan,err:=planProtectedGateway(g,r,c)
	if err!=nil{return errGatewayRelay}
	guard:=func(ctx context.Context)error{
		current,gerr:=environment.ReadProtectedGatewayGrant(grantPath)
		currentW,werr:=environment.ReadWorkloadHostGrant(hostGrantPath)
		now,_,rerr:=reads.AcceptedSnapshot.ReadAcceptedSnapshot(ctx,g.Project,g.EnvironmentID)
		if gerr!=nil||werr!=nil||rerr!=nil||current!=g||currentW!=wg||now!=r||verifyProtectedGatewayProject(ctx,g,c,sdk)!=nil{return errGatewayRelay}
		return ctx.Err()
	}
	e:=protectedExecution{grant:g,revision:r,candidate:c,plan:plan,sdk:sdk,guard:guard}
	if e.verifyPrivateGatewayNetwork(ctx)!=nil{return errGatewayRelay}
	spec:=managementnetwork.Spec{Name:bridge,IPv4Address:wg.IPv4Address,IPv4NAT:false,IPv4Routing:false,IPv4DHCPGateway:wg.IPv4DHCPGateway,IPv6Address:"none"}
	if spec.VerifyNative(ctx,server.UseProject("default"))!=nil{return errGatewayRelay}
	projects,err:=server.GetProjects()
	if err!=nil{return errGatewayRelay}
	found:=false
	for _,p:=range projects{
		if p.Name=="default"{continue}
		if p.Config["restricted"]!="true"||p.Config["restricted.devices.nic"]!="managed"{return errGatewayRelay}
		access:=p.Config["restricted.networks.access"]
		if p.Name==g.Project{
			found=true
			if !exactGatewayAllowlist(access,[]string{bridge}){return errGatewayRelay}
		}else{
			if access==""{return errGatewayRelay}
			for _,item:=range strings.Split(access,","){
				item=strings.TrimSpace(item)
				if item==""||item==bridge||strings.ContainsAny(item,"*?[]"){return errGatewayRelay}
			}
		}
	}
	if !found{return errGatewayRelay}
	network,_,err:=sdk.GetNetwork(c.Gateway.ManagementNetwork)
	if err!=nil||network==nil{return errGatewayRelay}
	gwPrefix,err:=netip.ParsePrefix(network.Config["ipv4.address"])
	if err!=nil||!gwPrefix.Contains(upstream)||gwPrefix.Overlaps(prefix)||gwPrefix.Addr()==upstream{return errGatewayRelay}
	store,err:=OpenLocalGatewayImageProvenance(filepath.Join(protectedGatewayRoot,g.ProtectedProject,g.EnvironmentID))
	if err!=nil{return errGatewayRelay}
	store.protected=&g
	e.provenance=store
	images,_,err:=e.pinnedImages(ctx)
	if err!=nil||ObserveNativeGatewayAttachmentsWithReader(ctx,plan.top,plan.devices,sdk)!=nil{return errGatewayRelay}
	obs,err:=observePinnedGatewayInstances(ctx,plan.top,plan.pair,images,sdk)
	if err!=nil||len(obs)!=2||obs[0].Status!=NativeGatewayCompatible||obs[1].Status!=NativeGatewayCompatible{return errGatewayRelay}
	for _,service:=range []NativeGatewayInstanceSpec{plan.pair.Postgres,plan.pair.LiteLLM}{
		i,_,err:=sdk.GetInstance(service.Name)
		if err!=nil||i==nil||i.Status!="Running"||i.CreatedAt.IsZero()||!gatewayLauncherMatches(i,service,plan.pair.Postgres.Name)||!equalNativeDevices(i.ExpandedDevices,service.Devices){return errGatewayRelay}
	}
	state,_,err:=sdk.GetInstanceState(plan.pair.LiteLLM.Name)
	if err!=nil||state==nil{return errGatewayRelay}
	iface,ok:=state.Network["eth0"]
	if !ok{return errGatewayRelay}
	count:=0
	for _,a:=range iface.Addresses{
		if a.Family=="inet"&&a.Scope=="global"{
			if a.Address!=upstream.String(){return errGatewayRelay}
			count++
		}
	}
	if count!=1{return errGatewayRelay}
	return guard(ctx)
}
