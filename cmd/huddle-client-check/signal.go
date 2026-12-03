package main

import (
	"context"
	"os"
	"os/signal"
)

// signalContext is cancelled by Ctrl-C, so a stuck wait ends with a report.
func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt)
}
