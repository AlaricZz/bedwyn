package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestOpenAPIImportAndArgumentConstraints(t *testing.T) {
	doc, err := os.ReadFile("../../examples/tickets.openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	// Numeric YAML keys and local pointers are both common in exported specs.
	data := strings.ReplaceAll(string(doc), "'200':", "200:")
	data = strings.Replace(data, "'^[A-Za-z0-9_-]{1,64}$'", "'^(?=OPS-)[A-Z0-9-]+$'\n        minLength: 5\n        maxLength: 12", 1)
	op, err := selectOperation([]byte(data), "get_ticket")
	if err != nil {
		t.Fatal(err)
	}
	route, err := compileRoute(op, "https://tickets.example/a/", http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	got, err := route.address([]byte(`{"id":"OPS-1"}`))
	if err != nil || got != "https://tickets.example/a/tickets/OPS-1" {
		t.Fatalf("address %q, %v", got, err)
	}
	for _, args := range []string{`{"id":"ABC-1"}`, `{"id":"OPS-"}`, `{"id":"OPS-123456789"}`, `{"id":"OPS-1","extra":"x"}`, `{}`} {
		if _, err := route.address([]byte(args)); err == nil {
			t.Errorf("unexpected arguments accepted: %s", args)
		}
	}
	for _, data := range []string{data + "\n---\n{}", strings.Replace(data, "openapi: 3.1.0", "openapi: 3.1.0\nopenapi: 3.0.3", 1)} {
		if _, err := selectOperation([]byte(data), "get_ticket"); err == nil {
			t.Error("ambiguous document accepted")
		}
	}
}

func TestSegmentEscapingAndUpstreamResponseLimit(t *testing.T) {
	path := make(chan string, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path <- r.URL.EscapedPath()
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`"` + strings.Repeat("x", maxResponseBytes) + `"`))
	}))
	defer upstream.Close()
	route, err := compileRoute(testOperation(), upstream.URL+"/prefix", upstream.Client())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = route.read(context.Background(), []byte(`{"id":"ticket №42 ?#"}`)); err == nil {
		t.Fatal("oversized response accepted")
	}
	if got := <-path; got != "/prefix/tickets/ticket%20%E2%84%9642%20%3F%23" {
		t.Fatalf("unexpected URI path %s", got)
	}
	for _, value := range []string{".", "..", "a/b", "a%2Fb", "a\\b", "a\nb"} {
		args, _ := json.Marshal(map[string]string{"id": value})
		if _, err := route.address(args); err == nil {
			t.Errorf("not a single path segment: %q", value)
		}
	}
}

func TestCancellationReachesUpstream(t *testing.T) {
	entered := make(chan struct{})
	upstreamDone := make(chan struct{})
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
		close(upstreamDone)
	}))
	defer target.Close()
	route, err := compileRoute(testOperation(), target.URL, target.Client())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := route.read(ctx, []byte(`{"id":"A"}`)); done <- err }()
	<-entered
	cancel()
	select {
	case <-upstreamDone:
	case <-time.After(3 * time.Second):
		t.Fatal("upstream request remained live")
	}
	if err := <-done; err == nil {
		t.Fatal("cancelled call succeeded")
	}
}
