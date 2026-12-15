// Standalone observer for deployments that keep the database follower isolated.
package main

import (
	"context"
	"github.com/saicon-network/saicon/indexer/internal/chain"
	"log"
	"net/http"
	"os"
	"time"
)

func main() {
	ctx := context.Background()
	env := os.Getenv
	network, rpc := env("CHAIN_ID"), env("INDEXER_RPC_URL")
	if network == "" || rpc == "" {
		log.Fatal("missing network or RPC")
	}
	if dest := env("REPORT_URL"); dest != "" {
		seed, err := os.ReadFile("/run/monitor.seed")
		if err != nil {
			log.Fatal(err)
		}
		if err = chain.Report(ctx, network, rpc, dest, seed); err != nil {
			log.Fatal(err)
		}
		return
	}
	m, err := chain.NewNodeMonitor(network, rpc, rpc, env("INDEXER_REST_URL"))
	if err != nil {
		log.Fatal(err)
	}
	reports, err := m.EnableReports(env("REPORT_PUBLIC"), env("REPORT_NODE"), env("REPORT_CONSENSUS"))
	if err != nil {
		log.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("GET /v1/nodes", m)
	mux.Handle("POST /v1/node-observation", reports)
	go m.Run(ctx)
	s := http.Server{Addr: ":8080", Handler: mux, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192}
	log.Fatal(s.ListenAndServe())
}
