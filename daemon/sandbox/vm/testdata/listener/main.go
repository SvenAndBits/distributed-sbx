// listener supplies the real container socket for the published-port proof.
package main

import (
	"flag"
	"log"
	"net/http"
	"time"
)

func main() {
	address := flag.String("listen", "", "Listening address")
	flag.Parse()
	// Require the fixture caller to name the port the proof publishes.
	if *address == "" {
		log.Fatal("-listen is required")
	}
	server := &http.Server{
		Addr:              *address,
		ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}),
	}
	log.Fatal(server.ListenAndServe())
}
