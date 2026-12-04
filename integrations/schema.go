package integrations

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
)

// A level's schema (IMM-3025). Integration.Schema hands over JSON Schema
// (draft 2020-12) bytes; the core compiles them once at registration into a
// Schema, which knows the secret ("writeOnly") and server-set ("readOnly")
// properties and validates a document. The validator is
// github.com/santhosh-tekuri/jsonschema/v6, already a dependency for the
// structured-output feature, so no new module and no second validator.
//
// A schema must be an object schema with a top-level "properties". Secrets
// are top-level string properties; everything else may be any JSON Schema
// type, including arrays of objects. The core treats a property that
// "properties" does not name as unknown whatever additionalProperties says.

// Schema is one compiled level schema.
type Schema struct {
	raw      json.RawMessage
	props    map[string]propertyKind
	required []string
	compiled *jsonschema.Schema
}

type propertyKind int

const (
	propPublic propertyKind = iota
	propSecret
	propServerSet
)

// CompileSchema compiles one level's schema. It refuses a schema that is not
// an object schema, a secret that is not a string, a property both secret and
// read-only, and a required name that is not a property.
func CompileSchema(raw json.RawMessage) (*Schema, error) {
	var top map[string]any
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, fmt.Errorf("the schema is not a JSON object: %w", err)
	}
	if err := checkFlagPlacement(top, "", true); err != nil {
		return nil, err
	}
	if t, _ := top["type"].(string); t != "object" {
		return nil, errors.New(`the schema must have "type": "object"`)
	}
	props, _ := top["properties"].(map[string]any)
	s := &Schema{raw: append(json.RawMessage(nil), raw...), props: map[string]propertyKind{}}
	for name, v := range props {
		p, _ := v.(map[string]any)
		wo, _ := p["writeOnly"].(bool)
		ro, _ := p["readOnly"].(bool)
		switch {
		case wo && ro:
			return nil, fmt.Errorf("property %q is both writeOnly and readOnly", name)
		case wo:
			if t, _ := p["type"].(string); t != "string" {
				return nil, fmt.Errorf(`secret property %q must have "type": "string"`, name)
			}
			s.props[name] = propSecret
		case ro:
			s.props[name] = propServerSet
		default:
			s.props[name] = propPublic
		}
	}
	if req, ok := top["required"].([]any); ok {
		for _, r := range req {
			n, _ := r.(string)
			if _, known := s.props[n]; !known {
				return nil, fmt.Errorf("required names %q, which is not a property", n)
			}
			s.required = append(s.required, n)
		}
	}
	// A server-set property cannot be required of a request: the server sets
	// it later, so a first save would never satisfy it. Validate a copy that
	// does not require them.
	if len(s.required) > 0 {
		var keep []any
		for _, n := range s.required {
			if s.props[n] != propServerSet {
				keep = append(keep, n)
			}
		}
		top["required"] = keep
	}
	b, err := json.Marshal(top)
	if err != nil {
		return nil, err
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	c.UseLoader(noLoader{}) // no file:// or remote loading: the schema is one in-memory document
	const url = "huddle://integration-level-schema"
	if err := c.AddResource(url, doc); err != nil {
		return nil, err
	}
	if s.compiled, err = c.Compile(url); err != nil {
		return nil, err
	}
	return s, nil
}

// Raw is the schema as the integration wrote it.
func (s *Schema) Raw() json.RawMessage { return s.raw }

// Has reports whether name is a declared property.
func (s *Schema) Has(name string) bool { _, ok := s.props[name]; return ok }

// IsSecret reports whether name is a writeOnly property.
func (s *Schema) IsSecret(name string) bool { return s.props[name] == propSecret }

// IsServerSet reports whether name is a readOnly property.
func (s *Schema) IsServerSet(name string) bool { return s.props[name] == propServerSet }

// IsRequired reports whether the schema requires name of a request (a
// server-set property is never required of one).
func (s *Schema) IsRequired(name string) bool {
	for _, r := range s.required {
		if r == name {
			return s.props[name] != propServerSet
		}
	}
	return false
}

// Names lists the declared properties of one kind, sorted. Kinds are the
// property classes: secret, server-set or public.
func (s *Schema) names(k propertyKind) []string {
	var out []string
	for n, pk := range s.props {
		if pk == k {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// SecretNames lists the secret properties, sorted.
func (s *Schema) SecretNames() []string { return s.names(propSecret) }

// Validate checks a document: the public values and the secret values
// together, by property name. Secrets must be strings.
func (s *Schema) Validate(doc map[string]any) error {
	b, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
	if err != nil {
		return err
	}
	if err := s.compiled.Validate(v); err != nil {
		var ve *jsonschema.ValidationError
		if errors.As(err, &ve) {
			return errors.New(describeValidation(ve))
		}
		return err
	}
	return nil
}

// describeValidation reports where a document failed and which keyword
// failed, never the validator's message text: that text can quote the instance
// (a pattern failure prints the value), and a kept secret is part of the
// document, so a refusal could echo a stored secret to someone who never sent
// it. Each failure is "/path: keyword", with the missing property names for
// "required" (schema names, not values). Property names are the only part of
// the document that appears.
func describeValidation(ve *jsonschema.ValidationError) string {
	var out []string
	var walk func(e *jsonschema.ValidationError)
	walk = func(e *jsonschema.ValidationError) {
		if len(e.Causes) > 0 {
			for _, c := range e.Causes {
				walk(c)
			}
			return
		}
		loc := "/" + strings.Join(e.InstanceLocation, "/")
		kw := "invalid"
		if kp := e.ErrorKind.KeywordPath(); len(kp) > 0 {
			kw = kp[len(kp)-1]
		}
		if r, ok := e.ErrorKind.(*kind.Required); ok {
			kw = "required " + strings.Join(r.Missing, ", ")
		}
		out = append(out, loc+": "+kw)
	}
	walk(ve)
	sort.Strings(out)
	if len(out) == 0 {
		return "the document does not match the schema"
	}
	return strings.Join(out, "; ")
}

// noLoader refuses to load any resource: a level schema is a single document
// held in memory, so nothing it names is ever fetched from disk or the network.
type noLoader struct{}

func (noLoader) Load(url string) (any, error) {
	return nil, fmt.Errorf("loading %q is not allowed: a level schema is self-contained", url)
}

// Keywords whose value is a map of name to schema, a single schema, or a list
// of schemas. Everything else is data (enum, const, default, examples) or a
// plain assertion and carries no sub-schema.
var (
	schemaMapKeywords  = []string{"properties", "patternProperties", "$defs", "definitions", "dependentSchemas"}
	schemaKeywords     = []string{"items", "additionalProperties", "additionalItems", "not", "if", "then", "else", "contains", "propertyNames", "unevaluatedItems", "unevaluatedProperties", "contentSchema"}
	schemaListKeywords = []string{"allOf", "anyOf", "oneOf", "prefixItems"}
	refKeywords        = []string{"$ref", "$dynamicRef", "$recursiveRef"}
)

// checkFlagPlacement refuses a "writeOnly" or "readOnly" anywhere but on a
// direct top-level property, and any reference keyword at all. The core
// treats only a top-level property as secret or server-set; a flag nested in an
// object, an array item, $defs, allOf/anyOf/oneOf or a $ref target would be
// stored and returned as ordinary public JSON while the schema claims it is
// secret. isRoot is true for the schema's own root, whose direct "properties"
// are the only place the flags may sit.
func checkFlagPlacement(m map[string]any, path string, isRoot bool) error {
	for _, k := range refKeywords {
		if _, ok := m[k]; ok {
			return fmt.Errorf("%s: %q is not allowed: a level schema must be self-contained", pathOr(path), k)
		}
	}
	// A direct property's own flags are stripped by checkProperty before it
	// gets here, so a flag seen here is a misplacement.
	for _, k := range []string{"writeOnly", "readOnly"} {
		if _, ok := m[k]; ok {
			return fmt.Errorf("%s: %q is only allowed on a direct top-level property", pathOr(path), k)
		}
	}
	for _, k := range schemaMapKeywords {
		sub, ok := m[k].(map[string]any)
		if !ok {
			continue
		}
		for name, v := range sub {
			child, ok := v.(map[string]any)
			if !ok {
				continue
			}
			childPath := path + "/" + k + "/" + name
			if isRoot && k == "properties" {
				if err := checkProperty(child, childPath); err != nil {
					return err
				}
				continue
			}
			if err := checkFlagPlacement(child, childPath, false); err != nil {
				return err
			}
		}
	}
	for _, k := range schemaKeywords {
		if child, ok := m[k].(map[string]any); ok {
			if err := checkFlagPlacement(child, path+"/"+k, false); err != nil {
				return err
			}
		}
	}
	for _, k := range schemaListKeywords {
		list, _ := m[k].([]any)
		for i, v := range list {
			if child, ok := v.(map[string]any); ok {
				if err := checkFlagPlacement(child, fmt.Sprintf("%s/%s/%d", path, k, i), false); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// checkProperty checks a direct top-level property: its own flags are the
// allowed ones, its sub-schemas are walked with the flags forbidden.
func checkProperty(p map[string]any, path string) error {
	own := map[string]any{}
	for k, v := range p {
		if k != "writeOnly" && k != "readOnly" {
			own[k] = v
		}
	}
	return checkFlagPlacement(own, path, false)
}

func pathOr(p string) string {
	if p == "" {
		return "the schema root"
	}
	return p
}
