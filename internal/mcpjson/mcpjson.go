// Package mcpjson edits the .mcp.json file in which a project names its MCP
// servers.
package mcpjson

import (
	"bytes"
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
)

// FileName is the file MCP clients read in a project's root.
const FileName = ".mcp.json"

const (
	serversKey = "mcpServers"
	commandKey = "command"
	argsKey    = "args"
	urlKey     = "url"

	defaultIndent = "  "
)

var (
	errNotObject  = errors.New("not a JSON object")
	errHTTPServer = errors.New("already set up as an HTTP server; remove the entry first")
)

// Server is how an MCP client starts a server on stdio.
type Server struct {
	Command string   `json:"command"`
	Args    []string `json:"args"`
}

type member struct {
	name  string
	value jsontext.Value
}

// object is a JSON object that keeps the order of its members.
type object []member

// Register returns content with server under name, and whether that changes
// anything. Every other setting stays, those of the same entry included.
// Content is the whole file, or nil when there is none.
func Register(content []byte, name string, server Server) ([]byte, bool, error) {
	file, err := parse(content)
	if err != nil {
		return nil, false, err
	}

	servers, err := parse(file.valueOf(serversKey))
	if err != nil {
		return nil, false, fmt.Errorf("%s: %w", serversKey, err)
	}

	entry, err := parse(servers.valueOf(name))
	if err != nil {
		return nil, false, fmt.Errorf("%s.%s: %w", serversKey, name, err)
	}

	if entry.valueOf(urlKey) != nil {
		return nil, false, fmt.Errorf("%s.%s: %w", serversKey, name, errHTTPServer)
	}

	var current Server
	if json.Unmarshal(servers.valueOf(name), &current) == nil && current.equal(server) {
		return content, false, nil
	}

	entry, commandErr := entry.with(commandKey, server.Command)
	entry, argsErr := entry.with(argsKey, server.Args)
	servers, serversErr := servers.with(name, entry)
	file, fileErr := file.with(serversKey, servers)

	updated, err := json.Marshal(file, jsontext.WithIndent(indentOf(content)), jsontext.PreserveRawStrings(true))

	err = errors.Join(commandErr, argsErr, serversErr, fileErr, err)
	if err != nil {
		return nil, false, fmt.Errorf("write the JSON object: %w", err)
	}

	return append(updated, '\n'), true, nil
}

func (s Server) equal(other Server) bool {
	return s.Command == other.Command && slices.Equal(s.Args, other.Args)
}

// indentOf is the white space before the first member of content.
func indentOf(content []byte) string {
	_, rest, _ := bytes.Cut(content, []byte("\n"))
	indent := rest[:len(rest)-len(bytes.TrimLeft(rest, " \t"))]

	return cmp.Or(string(indent), defaultIndent)
}

func parse(raw []byte) (object, error) {
	if raw == nil {
		return nil, nil
	}

	var parsed object

	err := json.Unmarshal(raw, &parsed)
	if err != nil {
		return nil, fmt.Errorf("read the JSON object: %w", err)
	}

	return parsed, nil
}

// UnmarshalJSONFrom reads the members in the order they are written.
func (o *object) UnmarshalJSONFrom(decoder *jsontext.Decoder) error {
	if decoder.PeekKind() != jsontext.KindBeginObject {
		return errNotObject
	}

	_, err := decoder.ReadToken()
	for err == nil && decoder.PeekKind() != jsontext.KindEndObject {
		var next member

		err = json.UnmarshalDecode(decoder, &next.name)
		if err == nil {
			err = json.UnmarshalDecode(decoder, &next.value)
		}

		*o = append(*o, next)
	}

	if err == nil {
		_, err = decoder.ReadToken()
	}

	return err //nolint:wrapcheck // json adds the position to it
}

// MarshalJSONTo writes the members in order.
func (o object) MarshalJSONTo(encoder *jsontext.Encoder) error {
	err := encoder.WriteToken(jsontext.BeginObject)

	for _, each := range o {
		err = errors.Join(err, encoder.WriteToken(jsontext.String(each.name)), encoder.WriteValue(each.value))
	}

	return errors.Join(err, encoder.WriteToken(jsontext.EndObject))
}

func (o object) valueOf(name string) jsontext.Value {
	at := o.index(name)
	if at < 0 {
		return nil
	}

	return o[at].value
}

// with is o with value under name: in the place of the old one, or last.
func (o object) with(name string, value any) (object, error) {
	raw, err := json.Marshal(value, jsontext.PreserveRawStrings(true))
	if err != nil {
		return nil, fmt.Errorf("write %s: %w", name, err)
	}

	updated := slices.Clone(o)

	at := o.index(name)
	if at < 0 {
		return append(updated, member{name: name, value: raw}), nil
	}

	updated[at].value = raw

	return updated, nil
}

func (o object) index(name string) int {
	return slices.IndexFunc(o, func(m member) bool { return m.name == name })
}
