package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"regexp"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

type object = map[string]any

func fields(v any) object { o, _ := v.(map[string]any); return o }
func str(v any) string    { s, _ := v.(string); return s }

var openAPIVersion = regexp.MustCompile(`^3\.[01]\.[0-9]+$`)
var successCode = regexp.MustCompile(`^2([0-9]{2}|XX)$`)

// Decode a single document. YAML commonly uses unquoted numeric response codes.
func document(data []byte) (object, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil || len(doc.Content) != 1 {
		return nil, bad("Invalid OpenAPI YAML or JSON")
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, bad("Expected one document")
	}
	var raw any
	if err := doc.Decode(&raw); err != nil {
		return nil, bad("Invalid or duplicate YAML key")
	}
	val, err := normalize(raw)
	if err != nil {
		return nil, err
	}
	return fields(val), nil
}

func normalize(v any) (any, error) {
	switch value := v.(type) {
	case map[any]any:
		out := object{}
		for k, v := range value {
			var name string
			switch key := k.(type) {
			case string:
				name = key
			case int:
				name = strconv.Itoa(key)
			default:
				return nil, bad("Expected string mapping keys")
			}
			if _, dup := out[name]; dup {
				return nil, bad("Duplicate mapping key")
			}
			out[name] = v
		}
		return normalize(out)
	case map[string]any:
		for k, v := range value {
			n, err := normalize(v)
			if err != nil {
				return nil, err
			}
			value[k] = n
		}
	case []any:
		for i, v := range value {
			n, err := normalize(v)
			if err != nil {
				return nil, err
			}
			value[i] = n
		}
	}
	return v, nil
}

func resolve(doc object, v any) (object, error) {
	seen := map[string]bool{}
	for {
		node := fields(v)
		value, ok := node["$ref"]
		if !ok {
			return node, nil
		}
		ref := str(value)
		if len(node) != 1 || !strings.HasPrefix(ref, "#/") || seen[ref] {
			return nil, bad("Expected a local, acyclic reference without sibling fields")
		}
		seen[ref] = true
		v = doc
		for _, part := range strings.Split(ref[2:], "/") {
			key := strings.NewReplacer("~1", "/", "~0", "~").Replace(part)
			if arr, ok := v.([]any); ok {
				i, err := strconv.Atoi(key)
				if err != nil || i < 0 || i >= len(arr) {
					return nil, bad("Unresolved local reference")
				}
				v = arr[i]
			} else {
				v = fields(v)[key]
			}
			if v == nil {
				return nil, bad("Unresolved local reference")
			}
		}
	}
}

func selectOperation(data []byte, id string) (operation, error) {
	var selected operation
	doc, err := document(data)
	if err != nil {
		return selected, err
	}
	info := fields(doc["info"])
	_, title := info["title"].(string)
	_, version := info["version"].(string)
	if !openAPIVersion.MatchString(str(doc["openapi"])) || !title || !version || fields(doc["paths"]) == nil || !toolName.MatchString(id) {
		return selected, bad("Expected an OpenAPI 3.0 or 3.1 document and a valid operationId")
	}
	for path, v := range fields(doc["paths"]) {
		if !strings.HasPrefix(path, "/") {
			continue
		}
		item, err := resolve(doc, v)
		if err != nil {
			return selected, err
		}
		for _, method := range []string{"get", "post", "put", "patch", "delete", "head", "options", "trace"} {
			op := fields(item[method])
			if str(op["operationId"]) != id {
				continue
			}
			if selected.Name != "" {
				return selected, bad("Duplicate operationId")
			}
			if method != "get" {
				return selected, bad("Only GET operations can be imported")
			}
			selected, err = importGET(doc, item, op, path, id)
			if err != nil {
				return selected, err
			}
		}
	}
	if selected.Name == "" {
		return selected, bad("Unknown operationId")
	}
	return selected, nil
}

func importGET(doc, item, op object, path, name string) (operation, error) {
	var result operation
	if _, ok := op["requestBody"]; ok {
		return result, bad("GET request bodies are unsupported")
	}
	security, ok := op["security"]
	if !ok {
		security, ok = doc["security"]
	}
	if ok {
		entries, valid := security.([]any)
		if !valid {
			return result, bad("Invalid OpenAPI security requirements")
		}
		anonymous := len(entries) == 0
		for _, entry := range entries {
			if fields(entry) == nil {
				return result, bad("Invalid OpenAPI security requirement")
			}
			if len(fields(entry)) == 0 {
				anonymous = true
			}
		}
		if !anonymous {
			return result, bad("Selected upstream must allow an unauthenticated GET")
		}
	}
	names, err := pathVariables(path)
	if err != nil {
		return result, err
	}
	props := map[string]parameter{}
	for _, level := range []object{item, op} {
		entries, ok := level["parameters"]
		if !ok {
			continue
		}
		list, ok := entries.([]any)
		if !ok {
			return result, bad("Expected an array of parameters")
		}
		seen := map[string]bool{}
		for _, entry := range list {
			p, err := resolve(doc, entry)
			if err != nil {
				return result, err
			}
			key := str(p["name"])
			if str(p["in"]) != "path" || p["required"] != true || seen[key] || (p["style"] != nil && p["style"] != "simple") {
				return result, bad("Expected distinct, required simple path parameters")
			}
			seen[key] = true
			s, err := resolve(doc, p["schema"])
			if err != nil {
				return result, err
			}
			prop, err := importParameter(s)
			if err != nil {
				return result, err
			}
			if desc, ok := p["description"].(string); ok {
				prop.Description = desc
			}
			props[key] = prop
		}
	}
	returnsJSON := false
	for code, res := range fields(op["responses"]) {
		if !successCode.MatchString(code) {
			continue
		}
		obj, err := resolve(doc, res)
		if err != nil {
			return result, err
		}
		if fields(fields(obj["content"])["application/json"]) != nil {
			returnsJSON = true
		}
	}
	if !returnsJSON {
		return result, bad("A successful application/json response is required")
	}
	desc, ok := op["description"].(string)
	if !ok {
		desc, ok = op["summary"].(string)
		if !ok {
			desc = name
		}
	}
	return operation{name, desc, path, inputSchema{"object", props, names, false}}, nil
}

func importParameter(schema object) (parameter, error) {
	var dest parameter
	clean := object{}
	for key, v := range schema {
		switch key {
		case "type", "title", "description", "pattern", "enum", "minLength", "maxLength":
			if v == nil {
				return dest, bad("Invalid string schema")
			}
			clean[key] = v
		case "example", "examples", "default", "deprecated":
		default:
			return dest, bad("Unsupported string schema field: " + key)
		}
	}
	data, err := json.Marshal(clean)
	if err != nil || json.Unmarshal(data, &dest) != nil || dest.Type != "string" {
		return dest, bad("Invalid string parameter schema")
	}
	return dest, nil
}
