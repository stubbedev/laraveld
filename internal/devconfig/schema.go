package devconfig

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/stubbedev/laraveld/internal/typeschema"
	"github.com/stubbedev/laraveld/version"
)

const (
	// SchemaFile is where the generated schema is checked in, relative to
	// the repository root.
	SchemaFile = "schemas/laraveld.schema.json"
	// SchemaURL is where editors find the schema of laraveld.yaml, through
	// Modeline.
	SchemaURL = "https://raw.githubusercontent.com/stubbedev/laraveld/master/" + SchemaFile
	// Modeline is the first line of a laraveld.yaml that points
	// yaml-language-server, and the editors built on it, at SchemaURL.
	Modeline = "# yaml-language-server: $schema=" + SchemaURL

	schemaDraft       = "https://json-schema.org/draft/2020-12/schema"
	schemaKey         = "$schema"
	schemaIndent      = "  "
	formatCommand     = version.Name + "-command"
	formatDuration    = "go-duration"
	formatSeconds     = "go-duration-seconds"
	keywordType       = "type"
	keywordEnum       = "enum"
	keywordMinItems   = "minItems"
	descriptionTag    = "jsonschema"
	commandMinItems   = 1
	schemaTitle       = FileName
	schemaDescription = "Optional per-project settings of laraveld; every key has a default."
)

type compiledSchema struct {
	root     *jsonschema.Schema
	group    *jsonschema.Schema
	resolved map[*jsonschema.Schema]*jsonschema.Resolved
	encoded  []byte
}

//nolint:gochecknoglobals // the schema is derived from the types once per process
var compiled = sync.OnceValues(compileSchema)

// SchemaJSON returns the JSON schema of laraveld.yaml, generated from Config.
func SchemaJSON() ([]byte, error) {
	schema, err := compiled()
	if err != nil {
		return nil, err
	}

	return slices.Clone(schema.encoded), nil
}

func compileSchema() (*compiledSchema, error) {
	types := leafSchemas()

	group, err := generate[Group](types, DefaultGroup())
	if err != nil {
		return nil, fmt.Errorf("generate queue group schema: %w", err)
	}

	types[reflect.TypeFor[Group]()] = group

	root, err := rootSchema(types)
	if err != nil {
		return nil, err
	}

	resolved := map[*jsonschema.Schema]*jsonschema.Resolved{}

	for _, tree := range []*jsonschema.Schema{root, group} {
		for node := range typeschema.Walk(tree) {
			resolved[node], err = node.Resolve(nil)
			if err != nil {
				return nil, fmt.Errorf("resolve laraveld.yaml schema: %w", err)
			}
		}
	}

	encoded, err := json.MarshalIndent(root, "", schemaIndent)
	if err != nil {
		return nil, fmt.Errorf("encode laraveld.yaml schema: %w", err)
	}

	return &compiledSchema{root: root, group: group, resolved: resolved, encoded: append(encoded, '\n')}, nil
}

func rootSchema(types map[reflect.Type]*jsonschema.Schema) (*jsonschema.Schema, error) {
	root, err := generate[Config](types, Defaults())
	if err != nil {
		return nil, fmt.Errorf("generate laraveld.yaml schema: %w", err)
	}

	root.Schema = schemaDraft
	root.ID = SchemaURL
	root.Title = schemaTitle
	root.Description = schemaDescription
	schemaProperty := typeschema.String()
	schemaProperty.Description = "The schema of this file."
	root.Properties[schemaKey] = schemaProperty
	root.PropertyOrder = slices.Insert(root.PropertyOrder, 0, schemaKey)

	return root, nil
}

func generate[T any](types map[reflect.Type]*jsonschema.Schema, defaults T) (*jsonschema.Schema, error) {
	schema, err := typeschema.For[T](types)
	if err != nil {
		return nil, fmt.Errorf("derive the schema: %w", err)
	}

	err = applyDefaults(schema, defaults)
	if err != nil {
		return nil, err
	}

	return schema, nil
}

func leafSchemas() map[reflect.Type]*jsonschema.Schema {
	duration := typeschema.String()
	duration.Format = formatDuration

	seconds := typeschema.String()
	seconds.Format = formatSeconds

	command := new(jsonschema.Schema)
	command.Types = []string{typeschema.TypeString, typeschema.TypeArray}
	command.Format = formatCommand
	command.Items = typeschema.String()
	command.MinItems = new(commandMinItems)

	port := new(jsonschema.Schema)
	port.Type = typeschema.TypeInteger
	port.Minimum = new(float64(1))
	port.Maximum = new(float64(MaxPort))

	return map[reflect.Type]*jsonschema.Schema{
		reflect.TypeFor[Server]():   typeschema.Enum(Servers()),
		reflect.TypeFor[OnChange](): typeschema.Enum(OnChanges()),
		reflect.TypeFor[Duration](): duration,
		reflect.TypeFor[Seconds]():  seconds,
		reflect.TypeFor[Command]():  command,
		reflect.TypeFor[Port]():     port,
	}
}

func stringFormats() map[string]func(string) error {
	return map[string]func(string) error{
		formatCommand: func(text string) error {
			_, err := ParseCommand(text)

			return err
		},
		formatDuration: func(text string) error {
			_, err := parseDuration(text)

			return err
		},
		formatSeconds: func(text string) error {
			_, err := parseSeconds(text)

			return err
		},
	}
}

func applyDefaults(schema *jsonschema.Schema, defaults any) error {
	value, err := typeschema.Value(defaults)
	if err != nil {
		return fmt.Errorf("defaults: %w", err)
	}

	return annotateDefaults(schema, value)
}

func annotateDefaults(schema *jsonschema.Schema, defaults any) error {
	object, ok := defaults.(map[string]any)
	if !ok {
		return nil
	}

	for name, property := range schema.Properties {
		value, found := object[name]
		if !found {
			continue
		}

		schema.Required = slices.DeleteFunc(schema.Required, func(r string) bool { return r == name })

		err := annotateDefault(property, value)
		if err != nil {
			return fmt.Errorf("default of %q: %w", name, err)
		}
	}

	return nil
}

func annotateDefault(property *jsonschema.Schema, value any) error {
	switch value.(type) {
	case nil:
		return nil
	case map[string]any:
		return annotateDefaults(property, value)
	default:
		raw, err := json.Marshal(value)
		if err != nil {
			return fmt.Errorf("encode %v: %w", value, err)
		}

		property.Default = raw

		return nil
	}
}
