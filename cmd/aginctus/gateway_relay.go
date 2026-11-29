package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/blevinn/aginctus/internal/gateway"
)

func runGatewayRelay(args []string, preflight bool) int {
	ctx,stop:=signal.NotifyContext(context.Background(),os.Interrupt,syscall.SIGTERM)
	defer stop()
	var err error
	if preflight {
		if len(args)!=6{fmt.Fprintln(os.Stderr,"usage: aginctus internal gateway-relay-preflight GRANT OPERATOR_CONFIG HOST_GRANT BRIDGE LISTEN_IP UPSTREAM_IP");return 2}
		timeout,cancel:=context.WithTimeout(ctx,30*time.Second)
		defer cancel()
		err=gateway.PreflightLocalGatewayRelay(timeout,args[0],args[1],args[2],args[3],args[4],args[5])
	}else{
		if len(args)!=3{fmt.Fprintln(os.Stderr,"usage: aginctus serve gateway-relay BRIDGE LISTEN_IP UPSTREAM_IP");return 2}
		err=gateway.ServeLocalGatewayRelay(ctx,args[0],args[1],args[2])
	}
	if err!=nil{fmt.Fprintln(os.Stderr,"protected gateway relay failed");return 1}
	return 0
}
