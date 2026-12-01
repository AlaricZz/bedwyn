// The fixture is a separate HTTP process so gateway and direct requests see the same upstream.
package main

import (
	"encoding/json"
	"flag"
	"log"
	"net"
	"net/http"
	"regexp"
	"sync/atomic"
	"time"
)

var resource = regexp.MustCompile(`^/(tickets|reports)/([A-Za-z0-9_-]{1,64})$`)
var sequence atomic.Uint64

func serve(w http.ResponseWriter, r *http.Request) {
	match := resource.FindStringSubmatch(r.URL.EscapedPath())
	if r.Method != http.MethodGet || match == nil {
		http.NotFound(w, r)
		return
	}
	delay, kind := 20*time.Millisecond, "ticket"
	if match[1] == "reports" {
		delay, kind = 30*time.Second, "report"
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-r.Context().Done():
		return
	case <-timer.C:
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(struct {
		Kind     string `json:"kind"`
		ID       string `json:"id"`
		Provider string `json:"provider"`
		Sequence uint64 `json:"sequence"`
	}{kind, match[2], "fixture-a", sequence.Add(1)})
}

func main() {
	addr := flag.String("listen", "127.0.0.1:18081", "fixture listen address")
	flag.Parse()
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("Fixture listening on http://%s", ln.Addr())
	server := http.Server{Handler: http.HandlerFunc(serve), ReadHeaderTimeout: 5 * time.Second}
	log.Fatal(server.Serve(ln))
}
