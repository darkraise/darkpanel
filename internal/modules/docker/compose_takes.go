package docker

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/netip"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/docker/compose"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// takenLines name what the containers of service have now, of ports, mounts and
// limits, and the files, which declare given, do not give a new one. It names what
// Docker shows of a container, and of the files only a path or a limit that takes
// the place of one.
func takenLines(service string, given compose.Given, cs []dockerapi.ContainerJSON) []core.DiffLine {
	var gone, changed []string
	add := func(to *[]string, format string, a ...any) {
		if text := fmt.Sprintf(format, a...); !slices.Contains(*to, text) {
			*to = append(*to, text)
		}
	}
	for _, c := range cs {
		for _, key := range slices.Sorted(maps.Keys(c.HostConfig.PortBindings)) {
			for _, b := range c.HostConfig.PortBindings[key] {
				if slices.ContainsFunc(given.Ports, func(p compose.Port) bool { return publishes(p, key, b) }) {
					continue
				}
				at := b.HostPort
				if at == "" || at == "0" {
					at = "of Docker's choice"
				}
				if !everyAddress(b.HostIP) {
					at += " on " + b.HostIP
				}
				add(&gone, "published port %s (%s)", at, key)
			}
		}
		for _, m := range c.Mounts {
			has := m.Source
			if m.Type == "volume" {
				has = m.Name
			}
			declared, ok := given.Mounts[path.Clean(m.Destination)]
			// Compose carries over what is mounted at a volume path of the image.
			if _, its := c.Config.Volumes[m.Destination]; its && !ok {
				continue
			}
			switch {
			case m.Type != "bind" && m.Type != "volume":
			case m.Type == "volume" && len(m.Name) == 64:
				if !ok && !given.Inherits {
					add(&gone, "the unnamed volume at %s with its data", m.Destination)
				}
			case !ok && !given.Inherits:
				add(&gone, "mount of %s at %s", has, m.Destination)
			case ok && declared != "" && path.Clean(declared) != path.Clean(has):
				add(&changed, "%s is mounted from %s, not from %s", m.Destination, declared, has)
			}
		}
		limit := func(what string, has, gets float64, text func(float64) string) {
			switch {
			case has <= 0 || has == gets:
			case gets == 0:
				add(&gone, "%s of %s", what, text(has))
			default:
				add(&changed, "%s is %s, not %s", what, text(gets), text(has))
			}
		}
		plain := func(n float64) string { return strconv.FormatFloat(n, 'f', -1, 64) }
		limit("memory limit", float64(c.HostConfig.Memory), float64(given.Memory), func(n float64) string { return sizeText(int64(n)) })
		// Compose rounds a CPU limit on its way to Docker.
		limit("CPU limit", round(float64(c.HostConfig.NanoCpus)/1e9), round(given.CPUs), plain)
		if c.HostConfig.PidsLimit != nil {
			limit("process limit", float64(*c.HostConfig.PidsLimit), float64(given.Pids), plain)
		}
	}
	var lines []core.DiffLine
	if len(gone) > 0 {
		lines = append(lines, core.DiffLine{Op: "-", Text: "service " + service + " loses what the project's files do not declare: " + strings.Join(gone, ", ")})
	}
	if len(changed) > 0 {
		lines = append(lines, core.DiffLine{Op: "-", Text: "service " + service + " gets others: " + strings.Join(changed, "; ")})
	}
	return lines
}

func round(cpus float64) float64 { return float64(int64(cpus*1000+0.5)) / 1000 }

func everyAddress(ip string) bool {
	addr, err := netip.ParseAddr(ip)
	return ip == "" || err == nil && addr.IsUnspecified()
}

// publishes reports whether p, which the files declare, is the binding b of a
// container's port key.
func publishes(p compose.Port, key string, b dockerapi.PortBinding) bool {
	if p.Target+"/"+p.Protocol != key || p.HostIP != b.HostIP && (!everyAddress(p.HostIP) || !everyAddress(b.HostIP)) {
		return false
	}
	// Docker keeps a range that it chooses from as it was given.
	if p.Published == b.HostPort {
		return true
	}
	from, to, ranged := strings.Cut(p.Published, "-")
	if !ranged {
		return p.Published == "" && b.HostPort == "0"
	}
	first, err1 := strconv.Atoi(from)
	last, err2 := strconv.Atoi(to)
	at, err3 := strconv.Atoi(b.HostPort)
	return err1 == nil && err2 == nil && err3 == nil && first <= at && at <= last
}

// lostNetworks name the networks that the containers of service are on now and that
// the files, which declare given, do not have: somebody connected them by hand, or
// the files had them before.
func (k dk) lostNetworks(ctx context.Context, service string, given compose.Given, cs []dockerapi.ContainerJSON) ([]core.DiffLine, error) {
	var names []string
	for _, c := range cs {
		for name, e := range c.NetworkSettings.Networks {
			if name == "host" || name == "none" || slices.Contains(given.Networks, name) {
				continue
			}
			// The container may have it by the ID.
			if e != nil && e.NetworkID != "" {
				n, err := k.d.docker.InspectNetwork(ctx, e.NetworkID)
				if err != nil && !dockerapi.IsNotFound(err) {
					return nil, validationEngineError("network", "", err)
				}
				name = cmp.Or(n.Name, name)
			}
			if !slices.Contains(given.Networks, name) {
				names = append(names, name)
			}
		}
	}
	slices.Sort(names)
	var lines []core.DiffLine
	for _, name := range slices.Compact(names) {
		lines = append(lines, core.DiffLine{Op: "-", Text: "service " + service + " loses network " + name +
			", which the project's files do not declare; add it to them to keep it"})
	}
	return lines, nil
}
