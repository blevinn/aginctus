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

func runProtectedGatewayAdmin(args []string, operation string)int{
	ctx,stop:=signal.NotifyContext(context.Background(),os.Interrupt,syscall.SIGTERM)
	defer stop()
	ctx,cancel:=context.WithTimeout(ctx,3*time.Minute)
	defer cancel()
	var id,alias string
	var err error
	switch operation{
	case "model-register":
		if len(args)!=5{fmt.Fprintln(os.Stderr,"usage: aginctus internal gateway-protected-model-register GRANT OPERATOR_CONFIG MODEL SOURCE KEY_FILE");return 2}
		id,err=gateway.RegisterLocalProtectedGatewayModel(ctx,args[0],args[1],args[2],args[3],args[4])
	case "key-issue","key-revoke":
		revoke:=operation=="key-revoke"
		if len(args)!=4&&!revoke||len(args)!=5&&revoke{fmt.Fprintln(os.Stderr,"usage: aginctus internal gateway-protected-key-issue GRANT OPERATOR_CONFIG WORKLOAD MODEL; key-revoke additionally requires KEY_ALIAS");return 2}
		if revoke{alias=args[4]}
		id,alias,err=gateway.ManageLocalProtectedGatewayKey(ctx,args[0],args[1],args[2],args[3],alias,revoke)
	default:return 2
	}
	if id!=""&&json.NewEncoder(os.Stdout).Encode(map[string]any{"operationId":id,"keyAlias":alias,"verified":err==nil})!=nil{return 1}
	if err!=nil{fmt.Fprintln(os.Stderr,"protected gateway administration failed; inspect exact operation");return 1}
	return 0
}
