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
	errNotYAML  = errors.New("not valid YAML")
	errKeyType  = errors.New("a key that is no string")
	errTooLarge = errors.New("larger than 4 MiB with its aliases written out")
)

// maxChecked bounds what encodeYAML writes: a small file whose aliases name
// other aliases can stand for a huge one.
const maxChecked = 4 << 20

// checkedHeader is the first line of every file encodeYAML writes.
const checkedHeader = "# Written by Darkpanel from the commit's file, as the policy for untrusted stacks checked it.\n"

// plainTags are the tags YAML gives a node that carries none.
var plainTags = keySet("!!map", "!!seq", "!!str", "!!int", "!!float", "!!bool", "!!null", "!!timestamp", "!!merge")

// decodeYAML reads every document of a file: each one is checked.
func decodeYAML(data []byte) ([]any, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var docs []any
	for {
		var node yaml.Node
		err := dec.Decode(&node)
		if errors.Is(err, io.EOF) {
			return docs, nil
		}
		if err != nil {
			return nil, errNotYAML
		}
		if err := checkNode(&node); err != nil {
			return nil, err
		}
		var doc any
		if err := node.Decode(&doc); err != nil {
			return nil, errNotYAML
		}
		if doc != nil {
			docs = append(docs, doc)
		}
	}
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

// encodeYAML writes docs, as decodeYAML answers them, so that every YAML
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
