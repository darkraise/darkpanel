package stacks

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v4"
)

// Why a Compose file is refused as a whole: each is the Key of a Violation, as
// is "YAML tag " and the tag.
var (
	errUnreadable = errors.New("unreadable")
	errNotYAML    = errors.New("not valid YAML")
	errKeyType    = errors.New("a key that is no string")
)

// notYAML is errNotYAML with the line that err, of the YAML reader, names,
// which can be the one before the mistake. The
// rest of err may quote a value of the file.
func notYAML(err error) error {
	line := 0
	var parse *yaml.ParserError
	var load *yaml.TypeError
	switch {
	case errors.As(err, &parse):
		line = parse.Line
	case errors.As(err, &load) && len(load.Errors) > 0:
		line = load.Errors[0].Line
	}
	if line < 1 {
		return errNotYAML
	}
	return fmt.Errorf("%w near line %d", errNotYAML, line)
}

// checkedHeader is the first line of every file encodeYAML writes.
const checkedHeader = "# Written by Darkpanel from the commit's file, as the policy for untrusted stacks checked it.\n"

// plainTags are the tags YAML gives a node that carries none.
var plainTags = keySet("!!map", "!!seq", "!!str", "!!int", "!!float", "!!bool", "!!null", "!!timestamp", "!!merge")

// readYAML reads every document of a file, of which each one is checked, and
// answers how many values they hold with their aliases written out. It refuses
// a file of more than room before it writes one out: a small file whose aliases
// name other aliases can stand for a huge one.
func readYAML(data []byte, room int) (docs []any, values int, err error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	for {
		var node yaml.Node
		err := dec.Decode(&node)
		if errors.Is(err, io.EOF) {
			return docs, values, nil
		}
		if err != nil {
			return nil, values, notYAML(err)
		}
		size := extentOf(&node, map[*yaml.Node]*extent{})
		if values += size.values; values > room {
			return nil, values, errTooManyValues
		}
		if size.levels > maxLevels {
			return nil, values, errTooDeep
		}
		if err := checkNode(&node); err != nil {
			return nil, values, err
		}
		var doc any
		if err := node.Decode(&doc); err != nil {
			return nil, values, notYAML(err)
		}
		if doc != nil {
			docs = append(docs, doc)
		}
	}
}

// extent is how many values a node holds with its aliases written out, up to
// one more than maxValues, and how deep they nest.
type extent struct{ values, levels int }

// extentOf measures n. known holds the anchors measured before.
func extentOf(n *yaml.Node, known map[*yaml.Node]*extent) extent {
	if n.Kind == yaml.AliasNode {
		e := known[n.Alias]
		if e == nil {
			// An anchor that stands inside its own value ends here; decoding
			// refuses it.
			e = &extent{}
			known[n.Alias] = e
			*e = extentOf(n.Alias, known)
		}
		return *e
	}
	size := extent{values: 1}
	for _, c := range n.Content {
		e := extentOf(c, known)
		size.values = min(size.values+e.values, maxValues+1)
		size.levels = max(size.levels, e.levels+1)
	}
	return size
}

// checkNode refuses what the decoded value would hide. A tag that is not
// YAML's own can mean something to Compose: it drops a key tagged !reset, and
// the value a merge gives that key counts. A key that is no string it refuses.
func checkNode(n *yaml.Node) error {
	if tag := n.ShortTag(); n.Kind != yaml.DocumentNode && !plainTags[tag] {
		return errors.New("YAML tag " + tag)
	}
	for i, c := range n.Content {
		if err := checkNode(c); err != nil {
			return err
		}
		if tag := c.ShortTag(); n.Kind == yaml.MappingNode && i%2 == 0 && tag != "!!str" && tag != "!!merge" {
			return errKeyType
		}
	}
	return nil
}

// encodeYAML writes docs, as readYAML answers them, so that every YAML
// reader takes the same from it: ASCII alone, each string in double quotes and
// no anchor, alias, merge or tag.
func encodeYAML(docs []any) ([]byte, error) {
	b := bytes.NewBufferString(checkedHeader)
	for i, doc := range docs {
		if i > 0 {
			b.WriteString("---\n")
		}
		if err := encodeValue(b, doc, "\n"); err != nil {
			return nil, err
		}
		b.WriteString("\n")
	}
	return b.Bytes(), nil
}

// encodeValue writes v. nl is a line break and the indentation v stands at.
func encodeValue(b *bytes.Buffer, v any, nl string) error {
	if b.Len() > maxChecked {
		return errTooLarge
	}
	switch x := v.(type) {
	case map[string]any:
		b.WriteString("{")
		for i, k := range slices.Sorted(maps.Keys(x)) {
			if i > 0 {
				b.WriteString(",")
			}
			b.WriteString(nl + "  " + strconv.QuoteToASCII(k) + ": ")
			if err := encodeValue(b, x[k], nl+"  "); err != nil {
				return err
			}
		}
		b.WriteString(nl + "}")
	case []any:
		b.WriteString("[")
		for i, e := range x {
			if i > 0 {
				b.WriteString(",")
			}
			b.WriteString(nl + "  ")
			if err := encodeValue(b, e, nl+"  "); err != nil {
				return err
			}
		}
		b.WriteString(nl + "]")
	case string:
		b.WriteString(strconv.QuoteToASCII(x))
	case float64:
		if math.IsInf(x, 0) || math.IsNaN(x) {
			return errNotYAML
		}
		s := strconv.FormatFloat(x, 'g', -1, 64)
		if !strings.ContainsAny(s, ".e") {
			s += ".0"
		}
		b.WriteString(s)
	case time.Time:
		b.WriteString(x.Format(time.RFC3339Nano))
	case nil:
		b.WriteString("null")
	case bool, int, int64, uint64:
		fmt.Fprint(b, x)
	default:
		return errNotYAML
	}
	return nil
}
