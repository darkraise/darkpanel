package lifecycle

import (
	"encoding/json"
	"fmt"
	"strings"
)

// objectKeys are the members of an input that name what an action is about, the
// first of them that an input has. OBJECT of web/src/lib/audited.ts is the same list.
var objectKeys = []string{"username", "name", "container", "containerId", "project", "stack", "slug", "unit", "service",
	"hostname", "domain", "network", "database", "image", "destinationName", "repo", "jail", "package", "moduleId", "volume",
	"registry", "tunnel", "device", "node", "destination", "user", "object", "names", "domains", "path", "id"}

const maxListed = 3

// objectOf is what a change with this redacted input is about, "" when no member
// of the input says so. A list is told by its first members.
func objectOf(input json.RawMessage) string {
	var in map[string]any
	if json.Unmarshal(input, &in) != nil {
		return ""
	}
	for _, key := range objectKeys {
		switch v := in[key].(type) {
		case string:
			if v != "" {
				return v
			}
		case float64:
			return fmt.Sprint(int64(v))
		case []any:
			var all []string
			for _, m := range v {
				if s, ok := m.(string); ok {
					all = append(all, s)
				}
			}
			if more := len(all) - maxListed; more > 0 {
				return fmt.Sprintf("%s and %d more", strings.Join(all[:maxListed], ", "), more)
			} else if len(all) > 0 {
				return strings.Join(all, ", ")
			}
		}
	}
	return ""
}
