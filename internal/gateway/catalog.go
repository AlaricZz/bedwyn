package gateway

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const Version = "0.1.0-dev"

const (
	draftTTL  = 30 * time.Minute
	maxDrafts = 128
)

type publishedTool struct {
	Operation   operation `json:"operation"`
	UpstreamURL string    `json:"upstreamUrl"`
	Subjects    []string  `json:"subjects"`
}
type publication struct {
	Version int64                    `json:"version"`
	Tools   map[string]publishedTool `json:"tools"`
}
type snapshot struct {
	publication publication
	handlers    map[string]http.Handler
}
type draft struct {
	ID          string    `json:"id"`
	BaseVersion int64     `json:"baseVersion"`
	Operation   operation `json:"operation"`
	Tested      bool      `json:"tested"`
	route       *readRoute
	expiresAt   time.Time
	timer       *time.Timer
}
type catalog struct {
	file     string
	lock     *os.File
	subjects []string
	upstream string
	client   *http.Client
	live     atomic.Pointer[snapshot]
	mu       sync.Mutex // Only control-plane changes take this lock. Trials release it before network I/O.
	drafts   map[string]*draft
	closed   bool
}

func openCatalog(cfg Config, client *http.Client) (*catalog, error) {
	c := &catalog{
		file:     cfg.CatalogFile,
		subjects: slices.Sorted(maps.Keys(cfg.Clients)),
		upstream: cfg.UpstreamURL,
		client:   client,
		drafts:   map[string]*draft{},
	}
	if err := os.MkdirAll(filepath.Dir(c.file), 0700); err != nil {
		return nil, err
	}
	lock, err := lockCatalog(c.file + ".lock")
	if err != nil {
		return nil, fmt.Errorf("cannot lock publication catalog: %w", err)
	}
	c.lock = lock
	p := publication{Tools: map[string]publishedTool{}}
	data, err := os.ReadFile(c.file)
	switch {
	case err == nil:
		p = publication{Version: -1}
		err = json.Unmarshal(data, &p)
	case errors.Is(err, os.ErrNotExist):
		err = nil
	}
	if err == nil {
		var s *snapshot
		s, err = c.compile(p)
		if err == nil {
			c.live.Store(s)
			return c, nil
		}
	}
	lock.Close()
	return nil, fmt.Errorf("cannot load publication catalog: %w", err)
}

func serverHandler(tools []*readRoute) http.Handler {
	s := mcp.NewServer(&mcp.Implementation{Name: "bedwyn", Version: Version}, &mcp.ServerOptions{
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
	})
	for _, route := range tools {
		destructive := false
		spec := &mcp.Tool{Name: route.op.Name, Description: route.op.Description, InputSchema: route.op.InputSchema,
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: &destructive}}
		s.AddTool(spec, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			body, err := route.read(ctx, req.Params.Arguments)
			if err != nil {
				return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}}}, nil
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(body)}}}, nil
		})
	}
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, MaxRequestBodyBytes: 256 << 10})
}

func (c *catalog) compile(p publication) (*snapshot, error) {
	if p.Version < 0 || p.Tools == nil {
		return nil, errors.New("invalid publication version or tools")
	}
	bySubject := map[string][]*readRoute{}
	for key, entry := range p.Tools {
		if key != entry.Operation.Name || len(entry.Subjects) == 0 {
			return nil, errors.New("invalid published tool or grant")
		}
		route, err := compileRoute(entry.Operation, entry.UpstreamURL, c.client)
		if err != nil {
			return nil, err
		}
		for _, sub := range entry.Subjects {
			bySubject[sub] = append(bySubject[sub], route)
		}
	}
	s := &snapshot{p, map[string]http.Handler{}}
	for _, sub := range c.subjects {
		s.handlers[sub] = serverHandler(bySubject[sub])
	}
	return s, nil
}

func (c *catalog) stage(op operation) (draft, error) {
	route, err := compileRoute(op, c.upstream, c.client)
	if err != nil {
		return draft{}, err
	}
	idBytes := make([]byte, 16)
	rand.Read(idBytes)
	idBytes[6] = (idBytes[6] & 15) | 0x40
	idBytes[8] = (idBytes[8] & 63) | 0x80
	id := fmt.Sprintf("%x-%x-%x-%x-%x", idBytes[:4], idBytes[4:6], idBytes[6:8], idBytes[8:10], idBytes[10:])
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return draft{}, &problem{http.StatusServiceUnavailable, "Catalog is closed"}
	}
	now := time.Now()
	var oldestStale string
	for key, d := range c.drafts {
		switch {
		case !now.Before(d.expiresAt), d.Operation.Name == op.Name:
			c.removeDraft(key)
		case d.route == nil:
			if oldestStale == "" || d.expiresAt.Before(c.drafts[oldestStale].expiresAt) {
				oldestStale = key
			}
		}
	}
	if len(c.drafts) >= maxDrafts {
		if oldestStale == "" {
			return draft{}, &problem{http.StatusTooManyRequests, "Draft limit reached. Wait for a draft to expire or publish an existing draft"}
		}
		c.removeDraft(oldestStale)
	}
	d := draft{ID: id, BaseVersion: c.live.Load().publication.Version, Operation: op, route: route, expiresAt: now.Add(draftTTL)}
	d.timer = time.AfterFunc(time.Until(d.expiresAt), func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.drafts, id)
	})
	c.drafts[id] = &d
	return d, nil
}

// removeDraft is called with c.mu held and id present in c.drafts.
func (c *catalog) removeDraft(id string) {
	c.drafts[id].timer.Stop()
	delete(c.drafts, id)
}

func (c *catalog) currentDraft(id string) (*draft, error) {
	d := c.drafts[id]
	if d == nil {
		return nil, &problem{404, "Unknown draft"}
	}
	if !time.Now().Before(d.expiresAt) {
		c.removeDraft(id)
		return nil, &problem{404, "Unknown draft"}
	}
	if d.BaseVersion != c.live.Load().publication.Version {
		return nil, &problem{409, "Publication changed. Import and try again"}
	}
	return d, nil
}

func (c *catalog) trial(ctx context.Context, id string, args json.RawMessage) (json.RawMessage, error) {
	c.mu.Lock()
	prior, err := c.currentDraft(id)
	if err != nil {
		c.mu.Unlock()
		return nil, err
	}
	trial := *prior
	trial.Tested = false
	c.drafts[id] = &trial
	c.mu.Unlock()

	body, err := trial.route.read(ctx, args)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.drafts[id] != &trial || !time.Now().Before(trial.expiresAt) {
		return nil, &problem{409, "Trial was superseded"}
	}
	trial.Tested = true
	return body, nil
}

func (c *catalog) publish(id string, subjects []string) (publication, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	d, err := c.currentDraft(id)
	if err != nil {
		return publication{}, err
	}
	if !d.Tested {
		return publication{}, &problem{409, "Try this draft successfully before publishing"}
	}
	if len(subjects) == 0 {
		return publication{}, bad("Select at least one service identity")
	}
	for _, s := range subjects {
		if !slices.Contains(c.subjects, s) {
			return publication{}, bad("Unknown service identity")
		}
	}
	slices.Sort(subjects)
	tools := maps.Clone(c.live.Load().publication.Tools)
	tools[d.Operation.Name] = publishedTool{d.Operation, c.upstream, slices.Compact(subjects)}
	p, err := c.commit(tools)
	if err == nil {
		c.removeDraft(id)
	}
	return p, err
}

func (c *catalog) revoke(name string) (publication, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p := c.live.Load().publication
	if _, ok := p.Tools[name]; !ok {
		return p, nil
	}
	tools := maps.Clone(p.Tools)
	delete(tools, name)
	return c.commit(tools)
}

func (c *catalog) commit(tools map[string]publishedTool) (publication, error) {
	if c.closed {
		return publication{}, &problem{http.StatusServiceUnavailable, "Catalog is closed"}
	}
	p := publication{c.live.Load().publication.Version + 1, tools}
	next, err := c.compile(p)
	if err != nil {
		return publication{}, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(c.file), ".publication-*.tmp")
	if err != nil {
		return publication{}, err
	}
	defer os.Remove(tmp.Name())
	err = json.NewEncoder(tmp).Encode(p)
	if err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return publication{}, err
	}
	if err = os.Rename(tmp.Name(), c.file); err != nil {
		return publication{}, err
	}
	c.live.Store(next)
	for id, d := range c.drafts {
		if d.route != nil {
			// Keep the conflict response available without retaining the tool definition.
			c.drafts[id] = &draft{BaseVersion: d.BaseVersion, expiresAt: d.expiresAt, timer: d.timer}
		}
	}
	return p, nil
}

func (c *catalog) close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	for id := range c.drafts {
		c.removeDraft(id)
	}
	return c.lock.Close()
}
