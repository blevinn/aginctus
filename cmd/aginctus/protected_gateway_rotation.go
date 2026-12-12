package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/blevinn/aginctus/internal/gateway"
)

func runProtectedPostgresRotation(args []string) int {
	if len(args)!=7||args[6]!="--quiesced"{
		fmt.Fprintln(os.Stderr,"usage: aginctus internal gateway-protected-rotate-postgres GRANT OPERATOR_CONFIG PARENT_REVISION PARENT_CANDIDATE PREVIOUS_SECRET_FILE VOLUME_CREATED_AT --quiesced")
		return 2
	}
	at,err:=time.Parse(time.RFC3339Nano,args[5]);if err!=nil||at.IsZero(){return 2}
	ctx,cancel:=context.WithTimeout(context.Background(),10*time.Minute);defer cancel()
	id,err:=gateway.RotateLocalProtectedPostgresPassword(ctx,args[0],args[1],args[2],args[3],args[4],at)
	if id!=""&&json.NewEncoder(os.Stdout).Encode(map[string]any{"operationId":id,"verified":err==nil})!=nil{return 1}
	if err!=nil{fmt.Fprintln(os.Stderr,"postgres credential rotation unverified; inspect operation before retry");return 1}
	return 0
}
