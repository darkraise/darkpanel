package platform

import (
	"errors"
	"io/fs"
	"os"
	"strings"
)

// localtimeLink names the host's time zone (localtime(5)).
const localtimeLink = "/etc/localtime"

// TimeZone is the name of the host's time zone, such as Europe/Berlin, or ""
// when the host does not say it. It is read each time, because Go loads the
// zone once and names it Local.
func TimeZone() string { return zoneOf(localtimeLink) }

func zoneOf(link string) string {
	target, err := os.Readlink(link)
	if errors.Is(err, fs.ErrNotExist) {
		return "UTC"
	}
	_, zone, _ := strings.Cut(target, "/zoneinfo/")
	return zone
}
