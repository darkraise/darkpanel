package schema

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// Validator is the production core.Validator: it checks an input against the
// action's input schema, compiled once per action version.
type Validator struct {
	mu      sync.Mutex
	schemas map[core.ActionRef]*jsonschema.Schema
	types   typeNames // ValidateType's keys of bare types in schemas
}

// NewValidator returns an empty validator; schemas compile on first use.
func NewValidator() *Validator {
	return &Validator{schemas: map[core.ActionRef]*jsonschema.Schema{}}
}

// ValidateInput checks raw against def's input schema. A refusal is an
// *errcode.Error with code request.invalid_input and one field error per
// failing value; no message quotes a submitted value, which may be a secret.
func (v *Validator) ValidateInput(def core.ActionDef, raw json.RawMessage) error {
	sch, err := v.compiled(def)
	if err != nil {
		return errcode.Wrap(errcode.Internal, err, "")
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return invalid(errcode.FieldError{Path: "", Message: "input is empty"})
	}
	// UnmarshalJSON refuses trailing data; its error text can quote input
	// bytes, so it is not reported.
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return invalid(errcode.FieldError{Path: "", Message: "input is not a single JSON value"})
	}
	err = sch.Validate(doc)
	var verr *jsonschema.ValidationError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &verr):
		return invalid(leaves(sch, verr, nil)...)
	default:
		return errcode.Wrap(errcode.Internal, err, "")
	}
}

func invalid(fields ...errcode.FieldError) error {
	return &errcode.Error{Code: errcode.InvalidInput, Detail: "input does not match the action's schema", Fields: fields}
}

func (v *Validator) compiled(def core.ActionDef) (*jsonschema.Schema, error) {
	ref := def.Ref()
	v.mu.Lock()
	sch, ok := v.schemas[ref]
	v.mu.Unlock()
	if ok {
		return sch, nil
	}
	raw, err := Input(def.InputType)
	if err != nil {
		return nil, err
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("schema: %s: %w", ref, err)
	}
	url := "urn:darkpanel:input:" + ref.String()
	c := jsonschema.NewCompiler()
	// Under draft 2020-12 "format" is only an annotation unless asserted.
	c.AssertFormat()
	for _, f := range addressFormats {
		c.RegisterFormat(f)
	}
	if err := c.AddResource(url, doc); err != nil {
		return nil, fmt.Errorf("schema: %s: %w", ref, err)
	}
	sch, err = c.Compile(url)
	if err != nil {
		return nil, fmt.Errorf("schema: compile %s: %w", ref, err)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.schemas[ref] = sch
	return sch, nil
}

// addressFormats check the formats addressSchema emits.
var addressFormats = []*jsonschema.Format{
	{Name: formatAddr, Validate: stringFormat(func(s string) error { _, err := netip.ParseAddr(s); return err })},
	{Name: formatAddrPort, Validate: stringFormat(func(s string) error { _, err := netip.ParseAddrPort(s); return err })},
	{Name: formatPrefix, Validate: stringFormat(func(s string) error { _, err := netip.ParsePrefix(s); return err })},
}

// stringFormat applies parse to a string value. Any other value passes, as
// JSON Schema formats do; the type keyword refuses it.
func stringFormat(parse func(string) error) func(any) error {
	return func(v any) error {
		s, ok := v.(string)
		if !ok {
			return nil
		}
		return parse(s)
	}
}

// leaves turns the failing leaves of a validation error tree of sch into field
// errors.
func leaves(sch *jsonschema.Schema, e *jsonschema.ValidationError, out []errcode.FieldError) []errcode.FieldError {
	if len(e.Causes) > 0 {
		for _, c := range e.Causes {
			out = leaves(sch, c, out)
		}
		return out
	}
	at := pointer(e.InstanceLocation)
	switch k := e.ErrorKind.(type) {
	case *kind.Required:
		for _, name := range k.Missing {
			out = append(out, errcode.FieldError{Path: at + "/" + escape(name), Message: "required"})
		}
	case *kind.AdditionalProperties:
		for _, name := range k.Properties {
			out = append(out, errcode.FieldError{Path: at + "/" + escape(name), Message: "unknown property"})
		}
	case *kind.Type:
		out = append(out, errcode.FieldError{Path: at, Message: fmt.Sprintf("got %s, want %s", k.Got, strings.Join(k.Want, " or "))})
	default:
		out = append(out, errcode.FieldError{Path: at, Message: constraint(k, described(sch, e.InstanceLocation))})
	}
	return out
}

// maxPattern is the longest pattern a message shows; a longer one says nothing
// to a reader.
const maxPattern = 80

// described is the description that sch has for the value at tokens, or "".
func described(sch *jsonschema.Schema, tokens []string) string {
	for _, tok := range tokens {
		for sch != nil && sch.Ref != nil {
			sch = sch.Ref
		}
		if sch == nil {
			return ""
		}
		if p := sch.Properties[tok]; p != nil {
			sch = p
		} else {
			sch = sch.Items2020
		}
	}
	if sch == nil {
		return ""
	}
	return sch.Description
}

// constraint says what the schema, which has description for the value, asks of
// one that fails k. The library's own messages quote the value, so none of them
// is used.
func constraint(k jsonschema.ErrorKind, description string) string {
	switch k := k.(type) {
	case *kind.Pattern:
		if words, ok := patternWords(k.Want); ok {
			return words
		}
		if len(k.Want) <= maxPattern {
			return "must match the pattern " + k.Want
		}
		if description != "" {
			return "does not have the right form: " + description
		}
	case *kind.MinLength:
		if k.Want == 1 {
			return "must not be empty"
		}
		return fmt.Sprintf("must have at least %d characters", k.Want)
	case *kind.MaxLength:
		return fmt.Sprintf("must have at most %d characters", k.Want)
	case *kind.Minimum:
		return "must be at least " + k.Want.RatString()
	case *kind.Maximum:
		return "must be at most " + k.Want.RatString()
	case *kind.MinItems:
		return fmt.Sprintf("must have at least %d items", k.Want)
	case *kind.MaxItems:
		return fmt.Sprintf("must have at most %d items", k.Want)
	case *kind.Format:
		if words, ok := formatWords[k.Want]; ok {
			return words
		}
		return "must have the format " + k.Want
	case *kind.Enum:
		want := make([]string, len(k.Want))
		for i, v := range k.Want {
			want[i] = fmt.Sprint(v)
		}
		return "must be one of " + strings.Join(want, ", ")
	}
	return fmt.Sprintf("value fails the %q constraint", strings.Join(k.KeywordPath(), "/"))
}

// pointer renders an instance location as a JSON pointer ("" for the root).
func pointer(tokens []string) string {
	var sb strings.Builder
	for _, tok := range tokens {
		sb.WriteString("/" + escape(tok))
	}
	return sb.String()
}

func escape(tok string) string {
	return strings.ReplaceAll(strings.ReplaceAll(tok, "~", "~0"), "/", "~1")
}
