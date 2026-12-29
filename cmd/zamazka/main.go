package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	"zamazka/internal/app"
)

var appVersion string = "dev"

func main() {
	os.Exit(runMain())
}

func runMain() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.Run(ctx, os.Args[1:], os.Stdout, appVersion); err != nil {
		log.Printf("Application failed: %v", err)
		return 1
	}
	return 0
}
