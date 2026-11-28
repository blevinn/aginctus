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

func runProtectedGatewayCarryForward(args []string) int {
	if len(args) != 4 {
		fmt.Fprintln(os.Stderr, "usage: aginctus internal gateway-protected-carry-forward GRANT OPERATOR_CONFIG PARENT_REVISION PARENT_CANDIDATE")
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	id, err := gateway.CarryForwardLocalProtectedGateway(ctx, args[0], args[1], args[2], args[3])
	if id != "" && json.NewEncoder(os.Stdout).Encode(map[string]any{"operationId": id, "carriedForward": err == nil}) != nil {
		return 1
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "protected gateway successor evidence unverified")
		return 1
	}
	return 0
}
