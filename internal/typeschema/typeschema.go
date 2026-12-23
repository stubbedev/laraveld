// Package typeschema derives JSON schemas from Go types: names from the json
// tag, descriptions from jsonschema, bounds from minimum and maximum.
package typeschema

import (
	"encoding/json"
	"fmt"
	"iter"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
)

// The JSON types schemas name.
const (
	TypeString  = "string"
	TypeInteger = "integer"
	TypeArray   = "array"
	TypeNull    = "null"
)

// The schema keywords of a number's bounds, which are also the struct tags
// that set them.
const (
	KeywordMinimum = "minimum"
	KeywordMaximum = "maximum"
)

const jsonTag = "json"

// For is the schema of T, in which a type in types has the schema given there.
// No value may be null: an optional one is left out.
func For[T any](types map[reflect.Type]*jsonschema.Schema) (*jsonschema.Schema, error) {
	schema, err := jsonschema.For[T](&jsonschema.ForOptions{IgnoreInvalidTypes: false, TypeSchemas: types})
	if err != nil {
		return nil, fmt.Errorf("infer: %w", err)
	}

	for node := range Walk(schema) {
		forbidNull(node)
	}

	err = applyBounds(schema, reflect.TypeFor[T]())
	if err != nil {
		return nil, err
	}

	return schema, nil
}

func forbidNull(schema *jsonschema.Schema) {
	if !slices.Contains(schema.Types, TypeNull) {
		return
	}

	schema.Types = slices.DeleteFunc(schema.Types, func(name string) bool { return name == TypeNull })
	if len(schema.Types) == 1 {
		schema.Type, schema.Types = schema.Types[0], nil
	}
}

// applyBounds sets the minimum and maximum the struct tags of fields name.
func applyBounds(schema *jsonschema.Schema, fields reflect.Type) error {
	for _, field := range reflect.VisibleFields(fields) {
		property, found := schema.Properties[FieldName(field)]
		if !found {
			continue
		}

		if field.Type.Kind() == reflect.Struct {
			err := applyBounds(property, field.Type)
			if err != nil {
				return err
			}
		}

		for tag, bound := range map[string]**float64{
			KeywordMinimum: &property.Minimum, KeywordMaximum: &property.Maximum,
		} {
			text, tagged := field.Tag.Lookup(tag)
			if !tagged {
				continue
			}

			value, err := strconv.ParseFloat(text, 64)
			if err != nil {
				return fmt.Errorf("%s.%s: %s tag: %w", fields, field.Name, tag, err)
			}

			*bound = &value
		}
	}

	return nil
}

// FieldName is the JSON name of a struct field.
func FieldName(field reflect.StructField) string {
	name, _, _ := strings.Cut(field.Tag.Get(jsonTag), ",")

	return name
}

// String is the schema of any string.
func String() *jsonschema.Schema {
	schema := new(jsonschema.Schema)
	schema.Type = TypeString

	return schema
}

// Enum is the schema of a string that is one of values.
func Enum[T ~string](values []T) *jsonschema.Schema {
	schema := String()

	schema.Enum = make([]any, len(values))
	for i, value := range values {
		schema.Enum[i] = string(value)
	}

	return schema
}

// Value is typed as encoding/json reads it back: maps, slices and scalars.
func Value(typed any) (any, error) {
	raw, err := json.Marshal(typed)
	if err != nil {
		return nil, fmt.Errorf("encode %T: %w", typed, err)
	}

	var value any

	err = json.Unmarshal(raw, &value)
	if err != nil {
		return nil, fmt.Errorf("decode %T: %w", typed, err)
	}

	return value, nil
}

// Walk yields root and every schema nested in it.
func Walk(root *jsonschema.Schema) iter.Seq[*jsonschema.Schema] {
	return func(yield func(*jsonschema.Schema) bool) {
		var visit func(*jsonschema.Schema) bool

		visit = func(node *jsonschema.Schema) bool {
			if node == nil {
				return true
			}

			if !yield(node) {
				return false
			}

			for _, property := range node.Properties {
				if !visit(property) {
					return false
				}
			}

			return visit(node.AdditionalProperties) && visit(node.Items)
		}

		visit(root)
	}
}
