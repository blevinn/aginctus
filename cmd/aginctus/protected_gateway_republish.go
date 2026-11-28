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

func runProtectedGatewayRepublish(args []string) int {
	if len(args) != 8 || args[7] != "--confirm-reinstantiation" {
		fmt.Fprintln(os.Stderr, "usage: aginctus internal gateway-protected-republish GRANT OPERATOR_CONFIG OLD_PG OLD_LLM NEW_PG NEW_LLM VOLUME_CREATED_AT --confirm-reinstantiation")
		return 2
	}
	var times [5]time.Time
	for i := range times {
		at, err := time.Parse(time.RFC3339Nano, args[2+i])
		if err != nil || at.IsZero() {
			fmt.Fprintln(os.Stderr, "invalid creation timestamp")
			return 2
		}
		times[i] = at
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	receipt, id, err := gateway.RepublishLocalProtectedGatewayCredentials(ctx, args[0], args[1], times[0], times[1], times[2], times[3], times[4])
	if id != "" && json.NewEncoder(os.Stdout).Encode(map[string]any{"operationId": id, "receipt": receipt}) != nil {
		return 1
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "protected gateway reinstantiation publication failed; inspect operation")
		return 1
	}
	return 0
}
