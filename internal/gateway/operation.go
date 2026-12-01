package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/dlclark/regexp2/v2"
)

type problem struct {
	status  int
	message string
}

func (p *problem) Error() string  { return p.message }
func bad(message string) *problem { return &problem{http.StatusBadRequest, message} }

type parameter struct {
	Type        string   `json:"type"`
	Title       string   `json:"title,omitempty"`
	Description string   `json:"description,omitempty"`
	MinLength   *int     `json:"minLength,omitempty"`
	MaxLength   *int     `json:"maxLength,omitempty"`
	Pattern     string   `json:"pattern,omitempty"`
	Enum        []string `json:"enum,omitempty"`
}
type inputSchema struct {
	Type                 string               `json:"type"`
	Properties           map[string]parameter `json:"properties"`
	Required             []string             `json:"required"`
	AdditionalProperties bool                 `json:"additionalProperties"`
}
type operation struct {
	Name        string      `json:"name"`
	Description string      `json:"description"`
	Path        string      `json:"path"`
	InputSchema inputSchema `json:"inputSchema"`
}

var (
	toolName = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,128}$`)
	variable = regexp.MustCompile(`^\{([a-zA-Z_][a-zA-Z0-9_-]*)\}$`)
	literal  = regexp.MustCompile(`^[a-zA-Z0-9._~-]+$`)
)

func pathVariables(path string) ([]string, error) {
	if !strings.HasPrefix(path, "/") || strings.Contains(path, "//") {
		return nil, bad("Expected a relative HTTP path")
	}
	names := []string{}
	for _, segment := range strings.Split(path[1:], "/") {
		if match := variable.FindStringSubmatch(segment); match != nil {
			if !slices.Contains(names, match[1]) {
				names = append(names, match[1])
			}
		} else if segment != "" && (!literal.MatchString(segment) || segment == "." || segment == "..") {
			return nil, bad("Expected literal path segments or whole-segment variables")
		}
	}
	return names, nil
}

type readRoute struct {
	op operation
	// Each placeholder is a complete segment. The base URL was pinned at publication.
	segments []string
	patterns map[string]*regexp2.Regexp
	base     string
	client   *http.Client
}

func baseURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil || u.ForceQuery || u.RawQuery != "" || strings.Contains(raw, "#") {
		return "", bad("Expected an HTTP(S) upstream base URL with an optional path prefix")
	}
	return strings.TrimRight(raw, "/"), nil
}

func compileRoute(op operation, base string, client *http.Client) (*readRoute, error) {
	target, err := baseURL(base)
	if err != nil {
		return nil, err
	}
	names, err := pathVariables(op.Path)
	if err != nil {
		return nil, err
	}
	schema := op.InputSchema
	if !toolName.MatchString(op.Name) || schema.Type != "object" || schema.AdditionalProperties ||
		schema.Properties == nil || len(names) != len(schema.Properties) || len(names) != len(schema.Required) {
		return nil, bad("Invalid tool name or path parameter schema")
	}
	route := &readRoute{op: op, base: target, client: client, segments: strings.Split(op.Path, "/"), patterns: make(map[string]*regexp2.Regexp)}
	for _, name := range names {
		p, ok := schema.Properties[name]
		if !ok || !slices.Contains(schema.Required, name) || p.Type != "string" ||
			(p.MinLength != nil && *p.MinLength < 0) || (p.MaxLength != nil && *p.MaxLength < 0) ||
			(p.Enum != nil && len(p.Enum) == 0) {
			return nil, bad("Invalid schema for path parameter " + name)
		}
		if p.Pattern != "" {
			re, err := regexp2.Compile(p.Pattern, regexp2.ECMAScript)
			if err != nil {
				return nil, bad("Invalid pattern for path parameter " + name)
			}
			re.MatchTimeout = 100 * time.Millisecond
			route.patterns[name] = re
		}
	}
	return route, nil
}

func (route *readRoute) address(arguments json.RawMessage) (string, error) {
	var args map[string]string
	if len(arguments) > 0 && json.Unmarshal(arguments, &args) != nil {
		return "", bad("Expected string path parameters")
	}
	if len(args) != len(route.op.InputSchema.Properties) {
		return "", bad("Invalid tool arguments")
	}
	for name, p := range route.op.InputSchema.Properties {
		s := args[name]
		if s == "" || s == "." || s == ".." || strings.ContainsAny(s, "/%\\") || strings.IndexFunc(s, unicode.IsControl) >= 0 {
			return "", bad("Expected a single path segment")
		}
		length := utf8.RuneCountInString(s)
		if (p.MinLength != nil && length < *p.MinLength) || (p.MaxLength != nil && length > *p.MaxLength) || (p.Enum != nil && !slices.Contains(p.Enum, s)) {
			return "", bad("Invalid tool arguments")
		}
		if re := route.patterns[name]; re != nil {
			if match, err := re.MatchString(s); err != nil || !match {
				return "", bad("Invalid tool arguments")
			}
		}
	}
	var addr strings.Builder
	addr.WriteString(route.base)
	for _, part := range route.segments[1:] {
		addr.WriteByte('/')
		if strings.HasPrefix(part, "{") {
			addr.WriteString(url.PathEscape(args[part[1:len(part)-1]]))
		} else {
			addr.WriteString(part)
		}
	}
	return addr.String(), nil
}

const maxResponseBytes = 64 << 10

func (route *readRoute) read(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
	addr, err := route.address(args)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, addr, nil)
	if err != nil {
		return nil, bad("Invalid upstream address")
	}
	req.Header.Set("Accept", "application/json")
	resp, err := route.client.Do(req)
	if err != nil {
		return nil, readFailure(ctx)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, &problem{502, fmt.Sprintf("Upstream returned HTTP %d", resp.StatusCode)}
	}
	media, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if media != "application/json" && !strings.HasSuffix(media, "+json") {
		return nil, &problem{502, "Expected an upstream JSON response"}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, readFailure(ctx)
	}
	if len(data) > maxResponseBytes || !json.Valid(data) {
		return nil, &problem{502, "Invalid, empty or oversized upstream JSON"}
	}
	return json.RawMessage(data), nil
}

func readFailure(ctx context.Context) error {
	if ctx.Err() == context.DeadlineExceeded {
		return &problem{504, "Upstream timed out"}
	}
	return &problem{502, "Upstream read failed"}
}
