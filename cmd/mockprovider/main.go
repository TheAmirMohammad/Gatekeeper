package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"

	"github.com/gatekeeper/gatekeeper/internal/mockprovider"
)

func main() {
	port := flag.Int("port", 9000, "Port for mockprovider server")
	flag.Parse()

	if envPort := os.Getenv("PORT"); envPort != "" {
		_, _ = fmt.Sscanf(envPort, "%d", port)
	}

	server := mockprovider.NewServer(mockprovider.ChaosConfig{})
	addr := fmt.Sprintf(":%d", *port)
	log.Printf("Mock Provider listening on http://localhost:%d\n", *port)
	if err := http.ListenAndServe(addr, server); err != nil {
		log.Fatalf("Server stopped: %v", err)
	}
}
