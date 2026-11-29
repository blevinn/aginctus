package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/blevinn/aginctus/internal/gateway"
)

func runProtectedWorkloadKey(args []string,clearKey bool)int{
	if len(args)!=8{fmt.Fprintln(os.Stderr,"usage: aginctus internal gateway-protected-key-deliver GRANT OPERATOR_CONFIG HOST_GRANT WORKLOAD MODEL KEY_ALIAS UPSTREAM_IP INSTANCE_CREATED_AT (key-clear uses same arguments)");return 2}
	at,err:=time.Parse(time.RFC3339Nano,args[7])
	if err!=nil||at.IsZero(){fmt.Fprintln(os.Stderr,"exact instance creation timestamp required");return 2}
	ctx,stop:=signal.NotifyContext(context.Background(),os.Interrupt,syscall.SIGTERM)
	defer stop()
	ctx,cancel:=context.WithTimeout(ctx,5*time.Minute)
	defer cancel()
	id,err:=gateway.DeliverLocalProtectedWorkloadKey(ctx,args[0],args[1],args[2],args[3],args[4],args[5],args[6],at,clearKey)
	if id!=""&&json.NewEncoder(os.Stdout).Encode(map[string]any{"operationId":id,"verified":err==nil})!=nil{return 1}
	if err!=nil{fmt.Fprintln(os.Stderr,"protected workload key operation failed; inspect journal");return 1}
	return 0
}
