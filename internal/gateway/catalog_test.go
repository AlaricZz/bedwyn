package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func testOperation() operation {
	return operation{Name: "get_ticket", Description: "Read ticket", Path: "/tickets/{id}", InputSchema: inputSchema{
		Type: "object", Properties: map[string]parameter{"id": {Type: "string"}}, Required: []string{"id"},
	}}
}

func TestSupersededTrialCannotAuthorizePublication(t *testing.T) {
	entered := make(chan struct{})
	resume := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-resume
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"A"}`))
	}))
	defer upstream.Close()
	cfg := Config{Clients: map[string]string{"reader": "test"}, UpstreamURL: upstream.URL, CatalogFile: filepath.Join(t.TempDir(), "catalog.json")}
	c, err := openCatalog(cfg, upstream.Client())
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	op := testOperation()
	d, err := c.stage(op)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := c.trial(context.Background(), d.ID, []byte(`{"id":"A"}`)); done <- err }()
	<-entered
	replacement, err := c.stage(op)
	close(resume)
	if err != nil {
		t.Fatal(err)
	}
	if p, ok := (<-done).(*problem); !ok || p.status != 409 {
		t.Fatalf("superseded trial: %v", p)
	}
	if _, err := c.publish(replacement.ID, []string{"reader"}); err == nil {
		t.Fatal("replacement published without a trial")
	}
	if c.live.Load().publication.Version != 0 {
		t.Fatal("live state changed")
	}
}

func TestConcurrentPublicationAndRestore(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"A"}`))
	}))
	defer target.Close()
	file := filepath.Join(t.TempDir(), "published", "catalog.json")
	cfg := Config{Clients: map[string]string{"reader": "test"}, UpstreamURL: target.URL, CatalogFile: file}
	c, err := openCatalog(cfg, target.Client())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if c != nil {
			c.close()
		}
	}()
	d, err := c.stage(testOperation())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.trial(context.Background(), d.ID, []byte(`{"id":"A"}`)); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make(chan error, 8)
	for range cap(results) {
		wg.Go(func() { _, err := c.publish(d.ID, []string{"reader"}); results <- err })
	}
	wg.Wait()
	close(results)
	successes := 0
	for err := range results {
		if err == nil {
			successes++
		}
	}
	if successes != 1 {
		t.Fatalf("%d publication successes", successes)
	}
	before := c.live.Load()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var p publication
	if json.Unmarshal(data, &p) != nil || p.Version != 1 || p.Tools["get_ticket"].UpstreamURL != target.URL {
		t.Fatal("unexpected file", string(data))
	}
	// A failed atomic rename must leave the existing runtime snapshot in service.
	original := c.file
	c.file = filepath.Dir(file)
	if _, err := c.revoke("get_ticket"); err == nil || c.live.Load() != before {
		t.Fatal("failed revoke changed the live snapshot")
	}
	c.file = original
	c.close()
	c = nil
	cfg.UpstreamURL = target.URL + "/new"
	restored, err := openCatalog(cfg, target.Client())
	if err != nil {
		t.Fatal(err)
	}
	defer restored.close()
	tool := restored.live.Load().publication.Tools["get_ticket"]
	if tool.UpstreamURL != target.URL || len(tool.Subjects) != 1 || tool.Subjects[0] != "reader" {
		t.Fatalf("invalid restored grant: %+v", tool)
	}
}

func TestInvalidCatalogAndCredentialsFailAtStartup(t *testing.T) {
	file := filepath.Join(t.TempDir(), "catalog.json")
	cfg := Config{AdminToken: "admin", Clients: map[string]string{"reader": "admin"}, UpstreamURL: "http://localhost", CatalogFile: file}
	if g, err := New(cfg); err == nil {
		g.Close()
		t.Fatal("duplicate bearer accepted")
	}
	cfg.Clients["reader"] = "reader"
	if err := os.WriteFile(file, []byte(`{"version":7}`), 0600); err != nil {
		t.Fatal(err)
	}
	if g, err := New(cfg); err == nil {
		g.Close()
		t.Fatal("corrupt catalog silently reset")
	}
}

func TestDraftsExpireWithoutTraffic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := Config{UpstreamURL: "http://localhost", CatalogFile: filepath.Join(t.TempDir(), "catalog.json")}
		c, err := openCatalog(cfg, http.DefaultClient)
		if err != nil {
			t.Fatal(err)
		}
		defer c.close()
		if _, err := c.stage(testOperation()); err != nil {
			t.Fatal(err)
		}

		time.Sleep(draftTTL)
		synctest.Wait()

		c.mu.Lock()
		remaining := len(c.drafts)
		c.mu.Unlock()
		if remaining != 0 {
			t.Fatalf("%d expired drafts retained without traffic", remaining)
		}
	})
}

func TestDraftLimitAndInvalidation(t *testing.T) {
	cfg := Config{
		Clients: map[string]string{"reader": "test"}, UpstreamURL: "http://localhost",
		CatalogFile: filepath.Join(t.TempDir(), "catalog.json"),
	}
	c, err := openCatalog(cfg, http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	op := testOperation()
	var oldest draft
	for i := range maxDrafts {
		op.Name = fmt.Sprintf("ticket_%d", i)
		d, err := c.stage(op)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			oldest = d
		}
	}
	_, err = c.stage(testOperation())
	if p, ok := err.(*problem); !ok || p.status != http.StatusTooManyRequests {
		t.Fatalf("import at capacity: %v", err)
	}
	replacement, err := c.stage(op)
	if err != nil {
		t.Fatalf("replace at capacity: %v", err)
	}
	c.mu.Lock()
	c.drafts[replacement.ID].Tested = true
	c.mu.Unlock()
	if _, err := c.publish(replacement.ID, []string{"reader"}); err != nil {
		t.Fatal(err)
	}
	_, err = c.publish(oldest.ID, []string{"reader"})
	if p, ok := err.(*problem); !ok || p.status != http.StatusConflict {
		t.Fatalf("stale publish: %v", err)
	}
	c.mu.Lock()
	stale := c.drafts[oldest.ID]
	c.mu.Unlock()
	if stale == nil || stale.route != nil || stale.Operation.Name != "" {
		t.Fatal("stale draft retained its operation")
	}

	if _, err := c.stage(testOperation()); err != nil {
		t.Fatal(err)
	}
	op.Name = "one_more"
	if _, err := c.stage(op); err != nil {
		t.Fatalf("stale record blocked an import: %v", err)
	}
	c.mu.Lock()
	remaining := len(c.drafts)
	c.mu.Unlock()
	if remaining != maxDrafts {
		t.Fatalf("stored %d records, want %d", remaining, maxDrafts)
	}
}
