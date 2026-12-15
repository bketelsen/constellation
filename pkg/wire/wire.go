// Package wire decodes wire input: the one way in for every message from a
// runner, a sidecar or a plugin and for every project spec that is applied.
//
// The generated types in pkg/schema do not check every rule of the schemas,
// so plain json.Unmarshal accepts messages that a contract forbids. Each
// Contract here applies the number and duplicate-key rules of pkg/jsonint,
// validates against the schema, and only then decodes.
package wire

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"reflect"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/bketelsen/constellation/pkg/jsonint"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/plugin"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
	"github.com/bketelsen/constellation/pkg/schema/snapshot"
	"github.com/bketelsen/constellation/schema"
)

// Contract is one schema in schema/ with its generated types in pkg/schema.
type Contract struct {
	name string
	// defs names the definition of each Go type whose name is not its own
	// definition: "" is the schema's root.
	defs map[reflect.Type]string
}

// The contracts, each the only decoder of its wire input.
var (
	Events  = Contract{"events", map[reflect.Type]string{reflect.TypeFor[events.Event](): ""}}
	Sidecar = Contract{"sidecar", map[reflect.Type]string{
		reflect.TypeFor[sidecar.Message](): "", reflect.TypeFor[events.Body](): "EventParams"}}
	Project = Contract{"project", map[reflect.Type]string{reflect.TypeFor[project.ProjectSpec](): ""}}
	Plugin  = Contract{"plugin", map[reflect.Type]string{
		reflect.TypeFor[plugin.Message](): "", reflect.TypeFor[events.Event](): "EventParams"}}
	Runner   = Contract{"runner", map[reflect.Type]string{reflect.TypeFor[runner.Message](): ""}}
	Snapshot = Contract{"snapshot", map[reflect.Type]string{reflect.TypeFor[snapshot.Snapshot](): ""}}
	API      = Contract{"api", map[reflect.Type]string{reflect.TypeFor[api.ProjectVersion](): ""}}
)

// Decode validates data as the contract's definition of the type v points to,
// such as *sidecar.Message or *sidecar.Response, and decodes it into v. On an
// error v is unchanged.
//
// Params, result and data stay raw JSON in those types: decode them with another
// call, into the payload's type. Params and result belong to the contract of
// their message, for example Sidecar for the params of a sidecar.Message, into
// sidecar.ParamsTypes[string(msg.Method)](). The data of an event belongs to
// Events, whichever contract carried the event: decode it with Events, into
// events.DataTypes[string(body.Type)](). schema/README.md lists every raw field.
func (c Contract) Decode(data []byte, v any) error {
	ptr := reflect.ValueOf(v)
	if ptr.Kind() != reflect.Pointer || ptr.IsNil() {
		return fmt.Errorf("wire: cannot decode into %T", v)
	}
	typ := ptr.Type().Elem()
	def, ok := c.defs[typ]
	if !ok {
		if def = typ.Name(); typ.PkgPath() != typesPath+c.name {
			return fmt.Errorf("wire: %s is not a type of the %s contract", typ, c.name)
		}
	}
	fresh := reflect.New(typ)
	if err := c.decode(data, def, fresh.Interface()); err != nil {
		return fmt.Errorf("wire: %s as %s: %w", c.name, typ, err)
	}
	ptr.Elem().Set(fresh.Elem())
	return nil
}

const typesPath = "github.com/bketelsen/constellation/pkg/schema/"

func (c Contract) decode(data []byte, def string, v any) (err error) {
	sch, err := c.compile(def)
	if err != nil {
		return err
	}
	// The number rule comes first: the validator panics on an exponent beyond
	// 10^6, so 1e9999999 must be refused and 0e9999999 read as 0 before it. Only
	// a number of a million digits can still reach it with such an exponent.
	// Canonical also refuses duplicate object keys anywhere in the document.
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("validator: %v", r)
		}
	}()
	if data, err = jsonint.Canonical(data); err != nil {
		return err
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		return err
	}
	if err := sch.Validate(doc); err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

// compiled keeps each compiled schema, which is safe for concurrent use. The
// compiler is not, so compiling guards both.
var (
	compiling sync.Mutex
	compiled  = map[string]*jsonschema.Schema{}
)

func (c Contract) compile(def string) (*jsonschema.Schema, error) {
	loc := schema.Base + c.name + ".schema.json"
	if def != "" {
		loc += "#/$defs/" + def
	}
	compiling.Lock()
	defer compiling.Unlock()
	if sch := compiled[loc]; sch != nil {
		return sch, nil
	}
	compiler, err := embedded()
	if err != nil {
		return nil, err
	}
	sch, err := compiler.Compile(loc)
	if err != nil {
		return nil, err
	}
	if len(sch.Properties) > 0 && sch.AdditionalProperties == nil && sch.UnevaluatedProperties == nil {
		// For example sidecar.PromptCall: the root closes it and checks the rest.
		return nil, fmt.Errorf("%s is only a part of a message; decode the whole message", def)
	}
	compiled[loc] = sch
	return sch, nil
}

// embedded returns a compiler that holds every embedded schema, so compiling
// reads no file and no network.
var embedded = sync.OnceValues(func() (*jsonschema.Compiler, error) {
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	names, err := fs.Glob(schema.Files, "*.schema.json")
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		raw, err := schema.Files.ReadFile(name)
		if err != nil {
			return nil, err
		}
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		if err := c.AddResource(schema.Base+name, doc); err != nil {
			return nil, err
		}
	}
	return c, nil
})
