package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// operation is something agents can do: a tool of the MCP server, and a route of
// the HTTP API. Both take and return the same, with the schemas of the Go types.
type operation struct {
	name, method, path, description string

	in, out *jsonschema.Schema
	outName string
	addTool func(*mcp.Server)
	// call takes the arguments as decoded from JSON
	call func(ctx context.Context, token string, args map[string]any) (any, error)
}

// Errors that aren't a conflict with the state of things
type (
	badRequest string
	notFound   string
)

func (e badRequest) Error() string { return string(e) }
func (e notFound) Error() string   { return string(e) }

// op makes an operation of a function that gets the name of the caller's token.
// What is in braces in the route is taken from there instead of the arguments.
func op[In, Out any](name, route, description string, hints mcp.ToolAnnotations, f func(ctx context.Context, token string, in In) (Out, error)) operation {
	in, out := schemaFor[In](), extensible(schemaFor[Out]())
	resolved, err := in.Resolve(nil)
	if err != nil {
		panic(err)
	}
	method, path, _ := strings.Cut(route, " ")
	outName := reflect.TypeFor[Out]().Name()
	return operation{
		name: name, method: method, path: path, description: description,
		in: in, out: out, outName: strings.ToUpper(outName[:1]) + outName[1:],
		addTool: func(s *mcp.Server) {
			mcp.AddTool(s, &mcp.Tool{Name: name, Description: description, Annotations: &hints, OutputSchema: out},
				func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
					token, err := tokenOf(req)
					if err != nil {
						var none Out
						return nil, none, err
					}
					out, err := f(ctx, token, in)
					return nil, out, err
				})
		},
		call: func(ctx context.Context, token string, args map[string]any) (any, error) {
			if err := resolved.Validate(args); err != nil {
				return nil, badRequest(err.Error())
			}
			b, err := json.Marshal(args)
			if err != nil {
				return nil, badRequest(err.Error())
			}
			var in In
			if err := json.Unmarshal(b, &in); err != nil {
				return nil, badRequest(err.Error())
			}
			return f(ctx, token, in)
		},
	}
}

func schemaFor[T any]() *jsonschema.Schema {
	s, err := jsonschema.For[T](nil)
	if err != nil {
		panic(err) // the types are ours
	}
	return s
}

// extensible lets the objects in an answer have more fields than the schema knows. MCP
// clients keep the schemas for as long as they are connected and refuse answers that don't
// match, so every new field would break those that connected before the hub was updated.
func extensible(s *jsonschema.Schema) *jsonschema.Schema {
	if s == nil {
		return nil
	}
	if a := s.AdditionalProperties; a != nil && a.Not != nil {
		s.AdditionalProperties = nil
	}
	extensible(s.AdditionalProperties)
	extensible(s.Items)
	for _, p := range s.Properties {
		extensible(p)
	}
	return s
}

// inPath says whether an argument is part of the path.
func (o operation) inPath(arg string) bool { return strings.Contains(o.path, "{"+arg+"}") }

// hasBody says whether the arguments that aren't in the path are in a JSON body,
// not in the query.
func (o operation) hasBody() bool { return o.method == http.MethodPost }

func (o operation) args(w http.ResponseWriter, r *http.Request) (map[string]any, error) {
	args := map[string]any{}
	if o.hasBody() {
		// An empty body is fine where nothing is required
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&args); err != nil && !errors.Is(err, io.EOF) {
			return nil, badRequest("the body isn't a JSON object: " + err.Error())
		}
		if args == nil {
			return nil, badRequest("the body isn't a JSON object: null")
		}
	} else {
		for name, values := range r.URL.Query() {
			s := o.in.Properties[name]
			if s == nil || o.inPath(name) {
				return nil, badRequest(fmt.Sprintf("unknown parameter %q", name))
			}
			if len(values) != 1 {
				return nil, badRequest(fmt.Sprintf("%s is there more than once", name))
			}
			v, err := parseAs(s.Type, values[0])
			if err != nil {
				return nil, badRequest(fmt.Sprintf("%s has to be a %s", name, s.Type))
			}
			args[name] = v
		}
	}
	for name := range o.in.Properties {
		if o.inPath(name) {
			args[name] = r.PathValue(name)
		}
	}
	return args, nil
}

func parseAs(kind, s string) (any, error) {
	switch kind {
	case "integer":
		return strconv.Atoi(s)
	case "number":
		return strconv.ParseFloat(s, 64)
	case "boolean":
		return strconv.ParseBool(s)
	}
	return s, nil
}

// addAPI serves the operations as a plain HTTP API, for scripts and people, and its
// documentation, which has no secrets and needs no token.
func (h *Hub) addAPI(mux *http.ServeMux, ops []operation) {
	for _, o := range ops {
		mux.HandleFunc(o.method+" "+o.path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			secret, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			token, ok := h.CheckToken(strings.TrimSpace(secret))
			if !ok {
				w.Header().Set("WWW-Authenticate", "Bearer")
				replyJSON(w, http.StatusUnauthorized, apiError{errAuth.Error()})
				return
			}
			args, err := o.args(w, r)
			if err != nil {
				replyJSON(w, http.StatusBadRequest, apiError{err.Error()})
				return
			}
			out, err := o.call(r.Context(), token, args)
			if err != nil {
				replyJSON(w, statusOf(err), apiError{err.Error()})
				return
			}
			replyJSON(w, http.StatusOK, out)
		})
	}
	spec, err := json.MarshalIndent(openAPI(h.cfg.PublicURL, ops), "", "  ")
	if err != nil {
		panic(err)
	}
	page := docsPage(h.cfg.PublicURL, ops)
	mux.HandleFunc("GET /v1/openapi.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(spec)
	})
	mux.HandleFunc("GET /v1/docs", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		_, _ = w.Write(page)
	})
}

type apiError struct {
	Error string `json:"error"`
}

func statusOf(err error) int {
	var bad badRequest
	var missing notFound
	switch {
	case errors.As(err, &bad):
		return http.StatusBadRequest
	case errors.As(err, &missing):
		return http.StatusNotFound
	}
	return http.StatusConflict
}

func replyJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// properties are the names of an object's properties, in the order of the Go type.
func properties(s *jsonschema.Schema) []string {
	names := slices.Clone(s.PropertyOrder)
	for _, name := range slices.Sorted(maps.Keys(s.Properties)) {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return slices.DeleteFunc(names, func(name string) bool { return s.Properties[name] == nil })
}
