package controller

import (
	"context"
	"fmt"

	"github.com/darkraise/darkpanel/internal/controller/coreactions"
)

// referrer says what the revocation or the deletion of a host means for the monitors that belong to it or that it checks.
func referrer(ctx context.Context, q coreactions.GroupQuerier, hostID string, deleted bool) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT name, host_id IS ?1, place_id IS ?1 FROM monitors_monitors WHERE ?1 IN (host_id, place_id) ORDER BY name`, hostID)
	if err != nil {
		return nil, fmt.Errorf("read the monitors: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var belong, checked []string
	for rows.Next() {
		var name string
		var mine, here bool
		if err := rows.Scan(&name, &mine, &here); err != nil {
			return nil, fmt.Errorf("read the monitors: %w", err)
		}
		if mine {
			belong = append(belong, name)
		}
		if here {
			checked = append(checked, name)
		}
	}
	// say names the monitors before what one of them does, or several do.
	var out []string
	say := func(names []string, one, several string) {
		switch {
		case len(names) == 1:
			out = append(out, "monitor "+names[0]+" "+one)
		case len(names) > 1:
			out = append(out, "monitors "+enumerate(names, maxNamed)+" "+several)
		}
	}
	until := "until it is enrolled again or another host is chosen"
	if deleted {
		until = "until another host is chosen"
		say(belong, "stays and belongs to no host", "stay and belong to no host")
	}
	say(checked, "is checked from it and is not measured "+until, "are checked from it and are not measured "+until)
	return out, rows.Err()
}
