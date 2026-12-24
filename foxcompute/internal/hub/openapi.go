package hub

import (
	"bytes"
	_ "embed"
	"html/template"
	"slices"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
)

const apiDescription = `The machines you can run work on over SSH, claims for parts of them, and servers to rent. ` +
	`It does the same as the MCP server at /mcp, whose tools have the names of the operations here; answers use these names, too, to say what to do next.

It takes a token from the admin page as "Authorization: Bearer TOKEN". ` +
	`What only people may do, like approving servers, isn't in here: it needs the login of the admin page.

Calls that wait take up to 50 seconds. When one answers before what it waits for has happened, call it again.`

type object = map[string]any

// openAPI describes the operations as an OpenAPI 3.1 document, whose schemas are JSON Schema.
func openAPI(url string, ops []operation) object {
	schemas := object{"Error": schemaFor[apiError]()}
	paths := map[string]object{}
	for _, o := range ops {
		answer := func(description, schema string) object {
			return object{"description": description, "content": object{
				"application/json": object{"schema": object{"$ref": "#/components/schemas/" + schema}},
			}}
		}
		schemas[o.outName] = o.out
		call := object{
			"operationId": o.name,
			"description": o.description,
			"tags":        []string{o.group()},
			"responses": object{
				"200": answer("Done", o.outName),
				"400": answer("The arguments are wrong", "Error"),
				"401": answer("The token is missing or wrong", "Error"),
				"404": answer("There is no such thing, or it isn't this token's", "Error"),
				"409": answer("It can't be done, or not now", "Error"),
			},
		}
		body := *o.in
		body.Properties, body.PropertyOrder, body.Required = map[string]*jsonschema.Schema{}, nil, nil
		params := []object{}
		for _, name := range properties(o.in) {
			s, required := o.in.Properties[name], slices.Contains(o.in.Required, name)
			if o.hasBody() && !o.inPath(name) {
				body.Properties[name] = s
				body.PropertyOrder = append(body.PropertyOrder, name)
				if required {
					body.Required = append(body.Required, name)
				}
				continue
			}
			p := object{"name": name, "in": "query", "required": required, "schema": object{"type": s.Type}}
			if o.inPath(name) {
				p["in"] = "path"
			}
			if s.Description != "" {
				p["description"] = s.Description
			}
			params = append(params, p)
		}
		if len(params) > 0 {
			call["parameters"] = params
		}
		if o.hasBody() {
			call["requestBody"] = object{
				"required": len(body.Required) > 0,
				"content":  object{"application/json": object{"schema": &body}},
			}
		}
		if paths[o.path] == nil {
			paths[o.path] = object{}
		}
		paths[o.path][strings.ToLower(o.method)] = call
	}
	return object{
		"openapi":  "3.1.0",
		"info":     object{"title": "foxcompute", "version": "1", "description": apiDescription},
		"servers":  []object{{"url": url}},
		"security": []object{{"token": []string{}}},
		"paths":    paths,
		"components": object{
			"schemas":         schemas,
			"securitySchemes": object{"token": object{"type": "http", "scheme": "bearer"}},
		},
	}
}

// group is the first part of the path after the version.
func (o operation) group() string { return strings.Split(o.path, "/")[2] }

//go:embed docs.html
var docsTemplate string

// docField is a line in the tables of the page: an argument, or a part of an answer.
type docField struct {
	Name, In, Type, Description string
	Required                    bool
}

type docOperation struct {
	Name, Method, Path, Description string
	Arguments, Answer               []docField
}

// docsPage is the documentation for people, without any script.
func docsPage(url string, ops []operation) []byte {
	var list []docOperation
	for _, o := range ops {
		d := docOperation{Name: o.name, Method: o.method, Path: o.path, Description: o.description, Answer: docFields(o.out, "")}
		for _, f := range docFields(o.in, "") {
			switch {
			case o.inPath(f.Name):
				f.In = "path"
			case o.hasBody():
				f.In = "body"
			default:
				f.In = "query"
			}
			d.Arguments = append(d.Arguments, f)
		}
		list = append(list, d)
	}
	var b bytes.Buffer
	err := template.Must(template.New("docs").Parse(docsTemplate)).Execute(&b, map[string]any{
		"URL": url, "Paragraphs": strings.Split(apiDescription, "\n\n"), "Operations": list,
	})
	if err != nil {
		panic(err)
	}
	return b.Bytes()
}

// docFields flattens an object: what is in others becomes a.b, and in lists a[].b.
func docFields(s *jsonschema.Schema, prefix string) (out []docField) {
	for _, name := range properties(s) {
		p := s.Properties[name]
		f := docField{Name: prefix + name, Type: typeOf(p), Description: p.Description, Required: slices.Contains(s.Required, name)}
		out = append(out, f)
		if p.Items != nil {
			out = append(out, docFields(p.Items, f.Name+"[].")...)
		}
		out = append(out, docFields(p, f.Name+".")...)
	}
	return out
}

func typeOf(s *jsonschema.Schema) string {
	kind := s.Type
	for _, t := range s.Types {
		if t != "null" {
			kind = t
		}
	}
	if kind == "array" && s.Items != nil {
		return "list of " + typeOf(s.Items)
	}
	return kind
}
