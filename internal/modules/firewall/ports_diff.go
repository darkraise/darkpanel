package firewall

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/firewall/exposure"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
)

// maxPortLines is how many ports a plan names.
const maxPortLines = 20

// portLines names the ports of the host that close or open for others with p, for a
// change that turns UFW or the Docker integration on or off or sets the
// integration's sources. The rules of single ports speak for themselves.
func (f fw) portLines(ctx context.Context, env core.Env, p prepared) ([]core.DiffLine, error) {
	if p.tg.tr != fwstate.TransEnable && p.tg.tr != fwstate.TransDisable && p.c.flag == nil && p.c.sources == nil {
		return nil, nil
	}
	docker, err := readDockerConfig(ctx, env.DB)
	if err != nil {
		return nil, fmt.Errorf("firewall: read the Docker configuration: %w", err)
	}
	before := exposureInput{cfg: p.cfg0, cur: p.cur}
	if _, err := f.exposureNet(&before); err != nil {
		return nil, fmt.Errorf("firewall: %w", err)
	}
	if before.sockets, err = f.d.sockets(); err != nil {
		return nil, fmt.Errorf("firewall: read the sockets: %w", err)
	}
	before.st = f.exposureDocker(ctx, env, docker)
	after := before
	after.cfg, after.cur = p.tg.final, p.tg.pred
	rows, onNFT := exposureRows(after), dockerOnNFT(p.cur)
	out := portChanges(exposureRows(before), rows, onNFT)
	if p.tg.tr == fwstate.TransEnable && !onNFT && !docker.Enabled {
		out = append(out, unfiltered(rows)...)
	}
	return out, nil
}

// reach is who gets in to the ports of one name over one family, before and after.
type reach struct {
	seen                bool // the port listens there
	was, now            int
	wasPublic, isPublic int
	fewer, more         bool
}

// change is what a plan says of r, "" when nothing changes.
func (r reach) change() string {
	switch {
	case r.was > 0 && r.now == 0:
		return "closes"
	case r.wasPublic < 2 && r.isPublic == 2:
		return "opens to everyone"
	case r.was == 0 && r.now > 0:
		return "opens"
	case r.wasPublic > 0 && r.isPublic == 0:
		return "closes for the internet"
	case r.wasPublic == 0 && r.isPublic > 0:
		return "opens to the internet"
	case r.fewer:
		return "stays open to fewer addresses"
	case r.more:
		return "opens to more addresses"
	}
	return ""
}

// stays is what is left to say of a family in which nothing changes.
func (r reach) stays() string {
	switch {
	case r.isPublic == 2:
		return ", stays open to everyone"
	case r.now > 0:
		return ", stays open"
	}
	return ""
}

// portChanges compares the rows of the same ports before and after a change, those
// of the same program or container on several addresses as one, and names the family
// where the two differ. ownWords leaves out the published ports, of which the plan
// speaks already where Docker uses nftables.
func portChanges(before, after []ExposureRow, ownWords bool) []core.DiffLine {
	type port struct {
		name   string
		v4, v6 reach
	}
	var ports []port
	for i, b := range before {
		if publishedRow(b) && ownWords {
			continue
		}
		text := portName(b)
		at := slices.IndexFunc(ports, func(p port) bool { return p.name == text })
		if at < 0 {
			at, ports = len(ports), append(ports, port{name: text})
		}
		r := &ports[at].v4
		if b.Family == string(fwstate.V6) {
			r = &ports[at].v6
		}
		r.seen = true
		for j, c := range b.Classes {
			was, known := openness(c)
			if c.Class == "localhost" || !known {
				continue
			}
			now, known := openness(after[i].Classes[j])
			if !known {
				now = was
			}
			r.was, r.now = max(r.was, was), max(r.now, now)
			if c.Class == "internet" {
				r.wasPublic, r.isPublic = max(r.wasPublic, was), max(r.isPublic, now)
			}
			r.fewer, r.more = r.fewer || now < was, r.more || now > was
		}
	}
	var out []core.DiffLine
	for _, p := range ports {
		over4, over6 := p.v4.change(), p.v6.change()
		text := over4
		switch {
		case over4 == over6 || !p.v6.seen:
		case !p.v4.seen:
			text = over6
		case over6 == "":
			text = over4 + beside(" over IPv4", p.v6.stays(), " over IPv6")
		case over4 == "":
			text = over6 + beside(" over IPv6", p.v4.stays(), " over IPv4")
		default:
			text = over4 + " over IPv4 and " + over6 + " over IPv6"
		}
		if text != "" {
			out = append(out, core.DiffLine{Op: " ", Text: "port " + p.name + " " + text})
		}
	}
	if n := len(out) - maxPortLines; n > 0 {
		out = append(out[:maxPortLines], core.DiffLine{Op: " ", Text: fmt.Sprintf("and %d more ports close or open", n)})
	}
	return out
}

// beside names the family of a change and what stays in the other one, unless
// nobody gets in there anyway.
func beside(over, stays, other string) string {
	if stays == "" {
		return ""
	}
	return over + stays + other
}

func publishedRow(r ExposureRow) bool { return r.Container != nil || r.Process == xvDockerProxy }

// portName names a row's port with the program or container behind it.
func portName(r ExposureRow) string {
	name := r.Process
	if r.Container != nil {
		name = r.Container.Name
	}
	text := strconv.Itoa(int(r.Port)) + "/" + r.Proto
	if name != "" {
		text += " (" + name + ")"
	}
	return text
}

// unfiltered says of the published ports among rows, which are those after UFW is
// turned on, that Docker lets everybody in past it.
func unfiltered(rows []ExposureRow) []core.DiffLine {
	var names []string
	for _, r := range rows {
		public := slices.ContainsFunc(r.Classes, func(v exposure.Verdict) bool { return v.Class == "internet" && v.Verdict == "open" })
		if name := portName(r); publishedRow(r) && public && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	if n := len(names) - maxPortLines; n > 0 {
		names = append(names[:maxPortLines], fmt.Sprintf("and %d more", n))
	}
	return []core.DiffLine{{Op: " ", Text: "UFW does not filter the ports that Docker publishes, so these stay open to everyone: " + strings.Join(names, ", ") + ". Turn on the Docker integration to filter them"}}
}

// openness orders the verdicts by how much gets in; known is false for one that
// could not be reached.
func openness(v exposure.Verdict) (level int, known bool) {
	switch v.Verdict {
	case "open":
		return 2, true
	case "partial":
		return 1, true
	case "closed", "filtered":
		return 0, true
	}
	return 0, false
}
