// Command attribution-server serves the cost-attribution API.
//
//	POST /attribute     attribute one call and add it to the ledger
//	GET  /report/{day}  per-tenant totals for UTC day number {day}
//
// Day numbers count UTC days since 1970; the day of Unix second t is t/86400.
package main

import (
	"flag"
	"log"
	"net/http"
	"os"

	"shared-cost-attribution"
)

func main() {
	addr := flag.String("addr", ":8080", "listen address")
	logFile := flag.String("log-file", "", "log file (default: stderr)")
	flag.Parse()

	logger := log.New(os.Stderr, "", log.LstdFlags)
	if *logFile != "" {
		f, err := os.OpenFile(*logFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			logger.Fatalf("open log file: %v", err)
		}
		defer f.Close()
		logger = log.New(f, "", log.LstdFlags)
	}

	srv := &http.Server{
		Addr:    *addr,
		Handler: attribution.NewHandler(attribution.NewLedger(), logger),
	}
	logger.Printf("listening on %s", *addr)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		logger.Fatalf("serve: %v", err)
	}
}
