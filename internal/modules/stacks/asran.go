package stacks

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/update"
)

// mount is what a container writes to at one of its paths: the directory of a
// bind, or the volume of that name.
type mount struct {
	Type   string `json:"type"`
	Source string `json:"source"`
}

// writableMounts are the directories and volumes that the containers of rec write
// to, by service and path. A volume without a name is left out: Compose hands it
// from one container of a service to the next.
func writableMounts(rec update.Record) map[string]map[string]mount {
	out := map[string]map[string]mount{}
	for service, ms := range rec.Mounts {
		for _, m := range ms {
			at := mount{Type: m.Type, Source: m.Name}
			switch {
			case !m.RW || m.Unnamed():
				continue
			case m.Type == "bind":
				at.Source = path.Clean(m.Source)
			case m.Type != "volume":
				continue
			}
			if out[service] == nil {
				out[service] = map[string]mount{}
			}
			out[service][path.Clean(m.Destination)] = at
		}
	}
	return out
}

// asRecorded is now, which an Observe read for e, with the mounts of the state
// that an undo of e puts back when it is that state otherwise. The mounts are for
// the undo: the engine, which compares whole states, is to find no difference in
// them, nor in an effect that has none.
func (now deployState) asRecorded(e core.Effect) core.StateDoc {
	to := e.Before
	if e.UndoTo != nil {
		to = *e.UndoTo
	}
	var back deployState
	if e.State != core.EffectMade && json.Unmarshal(to.State, &back) == nil {
		mounts := back.Mounts
		back.Mounts = nil
		if bytes.Equal(back.doc().State, now.doc().State) {
			now.Mounts = mounts
		}
	}
	return now.doc()
}

// Compose reads $$ in a file as a $, and writes it so in a configuration.
var (
	dollars = strings.NewReplacer("$$", "$")
	doubled = strings.NewReplacer("$", "$$")
)

// asItRan is a Compose file that makes the services of cfg, the configuration of
// st, what was has: on the images they ran, by the names these had, on the
// directories and volumes they wrote to, and without a container where there was
// none. It is nil when cfg says all that. What cfg says differs when an env value
// changed since, or an undo before this one failed, and Compose would start an old
// image on the data of a newer one. It refuses what cannot be put back, and what
// the untrusted stack policy does not allow.
func asItRan(st stackCtx, cfg []byte, was deployState) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(cfg))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("stacks: read the configuration of %s: %w", st.name, err)
	}
	declared, _ := asMap(doc["volumes"])
	svcs, _ := asMap(doc["services"])
	other, volumes := map[string]any{}, map[string]any{}
	rebound := false
	for _, name := range slices.Sorted(maps.Keys(svcs)) {
		s, _ := asMap(svcs[name])
		ran, ok := was.Images.Services[name]
		if !ok {
			// What a provider runs is no container. Compose refuses a scale that is
			// not the number of replicas.
			if s["provider"] == nil {
				other[name] = map[string]any{"scale": 0, "deploy": map[string]any{"replicas": 0}}
			}
			continue
		}
		o := map[string]any{}
		if image, _ := s["image"].(string); cmp.Or(image, st.name+"-"+name) != ran.Ref {
			o["image"] = cmp.Or(ran.Ref, ran.ID)
		}
		moved, err := movedMounts(st, name, s["volumes"], declared, was.Mounts[name], volumes)
		if err != nil {
			return nil, err
		}
		if len(moved) > 0 {
			o["volumes"], rebound = moved, true
		}
		if len(o) > 0 {
			other[name] = o
		}
	}
	if len(other) == 0 {
		return nil, nil
	}
	if rebound && !st.trusted {
		// The containers may be from a time when the stack was trusted.
		now, err := json.Marshal(doc)
		if err != nil {
			return nil, fmt.Errorf("stacks: write the configuration of %s: %w", st.name, err)
		}
		if vs := st.checkResolved(now, st.dir, st.dataDir); len(vs) > 0 {
			return nil, restricted(vs)
		}
		if err := dataDirs(st, now, false); err != nil {
			return nil, err
		}
	}
	return json.Marshal(map[string]any{"services": other, "volumes": volumes})
}

// movedMounts are the entries of list, the volumes of service, that lead elsewhere
// than ran, by path, each as it was. It changes them in list too, and adds the
// volumes that they name to volumes; declared are the configuration's own.
func movedMounts(st stackCtx, service string, list any, declared map[string]any, ran map[string]mount, volumes map[string]any) ([]any, error) {
	var moved []any
	left, more := maps.Clone(ran), false
	entries, _ := list.([]any)
	for _, v := range entries {
		e, ok := asMap(v)
		if !ok || e["read_only"] == true {
			continue
		}
		kind, _ := e["type"].(string)
		source, _ := e["source"].(string)
		target, _ := e["target"].(string)
		target = path.Clean(dollars.Replace(target))
		switch {
		case kind == "volume" && source != "":
			d, _ := asMap(declared[source])
			name, _ := d["name"].(string)
			source = cmp.Or(name, source)
		case kind == "bind":
			source = path.Clean(dollars.Replace(source))
		default:
			continue
		}
		was, ok := ran[target]
		delete(left, target)
		if !ok {
			more = true
			continue
		}
		if was == (mount{kind, source}) {
			continue
		}
		back := maps.Clone(e)
		back["type"], back["source"] = was.Type, doubled.Replace(was.Source)
		if was.Type != kind {
			delete(back, kind)
		}
		if was.Type == "volume" {
			if !st.trusted && !strings.HasPrefix(was.Source, st.name+"_") {
				return nil, refuse(errcode.StacksRestricted, "service %s ran on a volume that is not one of stack %s, which an untrusted "+
					"stack may not use", cut(service), st.name)
			}
			key := reservedPrefix + "-" + was.Source
			back["source"], volumes[key] = key, map[string]any{"name": was.Source, "external": true}
		} else if _, err := os.Lstat(was.Source); errors.Is(err, fs.ErrNotExist) {
			// Docker would make an empty one.
			return nil, refuse(errcode.StacksUndoRefused, "service %s ran on a directory of the host that is gone, and an env value or a "+
				"setting that changed since names another one; deploy the commit you want instead", cut(service))
		}
		e["type"], e["source"] = was.Type, was.Source
		moved = append(moved, back)
	}
	if more && len(left) > 0 {
		return nil, refuse(errcode.StacksUndoRefused, "service %s would not find its data where the container had it, because an env value or "+
			"a setting that changed since moved the path; put the old one back and deploy the commit you want instead", cut(service))
	}
	return moved, nil
}

// onOtherData are the services that cfg, the configuration of st, starts on another
// directory or volume than their containers in runs write to.
func onOtherData(st stackCtx, cfg []byte, runs update.Record) ([]string, error) {
	var doc struct {
		Services map[string]struct {
			Volumes any `json:"volumes"`
		} `json:"services"`
		Volumes map[string]any `json:"volumes"`
	}
	if err := json.Unmarshal(cfg, &doc); err != nil {
		return nil, fmt.Errorf("stacks: read the volumes of %s: %w", st.name, err)
	}
	var names []string
	ran := writableMounts(runs)
	for _, name := range slices.Sorted(maps.Keys(doc.Services)) {
		// What cannot be put back is elsewhere too.
		if moved, err := movedMounts(st, name, doc.Services[name].Volumes, doc.Volumes, ran[name], map[string]any{}); err != nil || len(moved) > 0 {
			names = append(names, name)
		}
	}
	return names, nil
}

// otherDataLines are the plan's lines about services that onOtherData names. They
// name no path, which can hold an env value.
func otherDataLines(names []string) []core.DiffLine {
	var lines []core.DiffLine
	for _, name := range names {
		lines = append(lines, core.DiffLine{Op: "-", Text: "service " + cut(name) + " gets another directory or volume in the place of one that it writes to now; " +
			"the data stays where it is"})
	}
	return firstLines(lines, "lines about data")
}
