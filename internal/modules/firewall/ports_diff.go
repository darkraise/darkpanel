package firewall

import (
	"context"
	"fmt"
	"slices"
	"strconv"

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
	return portChanges(exposureRows(before), exposureRows(after), dockerOnNFT(p.cur)), nil
}

// portChanges compares the rows of the same ports before and after a change, those
// of the same program or container on several addresses as one. ownWords leaves out
// the published ports, of which the plan speaks already where Docker uses nftables.
func portChanges(before, after []ExposureRow, ownWords bool) []core.DiffLine {
	type reach struct {
		name                string
		was, now            int
		wasPublic, isPublic int
		fewer, more         bool
	}
	var ports []reach
	for i, b := range before {
		name, published := b.Process, b.Container != nil || b.Process == xvDockerProxy
		if b.Container != nil {
			name = b.Container.Name
		}
		if published && ownWords {
			continue
		}
		text := strconv.Itoa(int(b.Port)) + "/" + b.Proto
		if name != "" {
			text += " (" + name + ")"
		}
		at := slices.IndexFunc(ports, func(r reach) bool { return r.name == text })
		if at < 0 {
			at, ports = len(ports), append(ports, reach{name: text})
		}
		r := &ports[at]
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
	for _, r := range ports {
		text := "port " + r.name
		switch {
		case r.was > 0 && r.now == 0:
			text += " closes"
		case r.was == 0 && r.now > 0:
			text += " opens"
		case r.wasPublic > 0 && r.isPublic == 0:
			text += " closes for the internet"
		case r.wasPublic == 0 && r.isPublic > 0:
			text += " opens to the internet"
		case r.fewer:
			text += " stays open to fewer addresses"
		case r.more:
			text += " opens to more addresses"
		default:
			continue
		}
		out = append(out, core.DiffLine{Op: " ", Text: text})
	}
	if n := len(out) - maxPortLines; n > 0 {
		out = append(out[:maxPortLines], core.DiffLine{Op: " ", Text: fmt.Sprintf("and %d more ports close or open", n)})
	}
	return out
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
