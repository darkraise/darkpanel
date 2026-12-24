package backups

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/modules/databases"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
)

// inplaceRecord is what the module recorded of a restore in place.
type inplaceRecord struct {
	kind, snapshot, target, pre, outcome, xid, rights string
	paths                                             []string
	superuser                                         bool
}

// loadInplace is the record of the restore in place that change id made, nil
// for none.
func loadInplace(ctx context.Context, q querier, id string) (*inplaceRecord, error) {
	var r inplaceRecord
	var paths string
	err := q.QueryRowContext(ctx, `SELECT kind, snapshot, target, path, pre_restore_snapshot, outcome, load_xid, rights, superuser
		FROM backups_restores WHERE id = ? AND kind != '`+restoreKindCopy+`'`, id).
		Scan(&r.kind, &r.snapshot, &r.target, &paths, &r.pre, &r.outcome, &r.xid, &r.rights, &r.superuser)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err == nil {
		err = json.Unmarshal([]byte(paths), &r.paths)
	}
	if err != nil {
		return nil, fmt.Errorf("backups: read restore %s: %w", id, err)
	}
	return &r, nil
}

// Recover says how a restore ended that did not succeed, in place of its
// task's error. When the task was cut off, it first ends what that left under
// way. Nothing is left to repair then, so it always answers failed.
func (h restoreInplace) Recover(ctx context.Context, env core.Env) (core.RecoveryOutcome, error) {
	return core.RecoveryOutcome{State: core.RecoveryFailed, Reason: h.recovered(ctx, env)}, nil
}

func (h restoreInplace) recovered(ctx context.Context, env core.Env) string {
	failed, cut, err := lifecycle.TaskFailure(ctx, env.DB, env.ChangeID)
	switch {
	case err != nil:
		return "it could not be read how the restore ended: " + err.Error()
	case failed == nil:
		// The task succeeded, and Verify did not agree.
		if err := h.Verify(ctx, env, RestoreInplaceInput{}, RestoredInplace{}); err != nil {
			return strings.TrimPrefix(err.Error(), ID+": ")
		}
		return "the restore ended well; only its check failed at first, and it passes now"
	case !cut:
		return failed.Message
	}
	text := h.cutOff(ctx, env, failed.Message)
	if err := putBackStopped(ctx, env); err != nil {
		// Everybody who reads the host reads this text.
		slog.Error("backups: start the containers that a restore stopped", "restore", env.ChangeID, "error", err)
		text += "; " + "the containers that it stopped did not start again: " + engine.ForEveryone(err)
	}
	return text
}

// cutOff ends what the restore of env's change left under way when its task
// ended as why says, and tells what is left of its target.
func (h restoreInplace) cutOff(ctx context.Context, env core.Env, why string) (text string) {
	r, err := loadInplace(ctx, env.DB.Read(), env.ChangeID)
	switch {
	case err != nil:
		return why + ", and " + strings.TrimPrefix(err.Error(), ID+": ")
	case r == nil:
		return why + "; nothing was restored"
	case r.outcome == RunSucceeded:
		return "the restore had ended well when its task was cut off"
	}
	defer func() {
		if err := env.DB.Write(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE backups_restores SET outcome = ?, rights = ? WHERE id = ?`, RunFailed, r.rights, env.ChangeID)
			return err
		}); err != nil {
			env.Log.Warn("backups: record the outcome of a restore that was cut off", "restore", env.ChangeID, "error", err)
		}
	}()
	target := r.target
	switch r.kind {
	case restoreKindDatabase:
		name, db, _ := strings.Cut(r.target, "/")
		if inst, err := databases.LoadInstance(ctx, env.DB, env.Sealer, name); err == nil && inst.Engine == databases.EnginePostgres {
			return h.cutOffLoad(ctx, env, r, inst, db)
		}
	case restoreKindFiles:
		if target = strings.Join(r.paths, ", "); target == "" {
			target = "what snapshot " + shortID(r.snapshot) + " holds"
		}
	}
	return "the restore was cut off: " + mayBePartly(target, r.pre)
}

// putBackStopped starts the containers again that the restore of env's change
// stopped.
func putBackStopped(ctx context.Context, env core.Env) error {
	tree, err := openStateTree()
	if err != nil {
		return err
	}
	file := stopStateFile(env.ChangeID)
	st, ok, err := readStopState(tree, file)
	if err != nil || !ok {
		return err
	}
	docker := newDocker()
	defer docker.Close()
	gone, err := putBackNow(ctx, RunDeps{DB: env.DB, Docker: docker, Clock: env.Clock}, tree, file, st)
	if err == nil && len(gone) > 0 {
		err = fmt.Errorf("container %s no longer exists", strings.Join(gone, ", "))
	}
	return err
}

// cutOffLoad ends the load of r into database db, which goes on without its
// client, asks PostgreSQL what became of it, gives the database's users their
// rights back, and removes the users who loaded. The rights of r are then the
// ones that the next restore has to give back.
func (h restoreInplace) cutOffLoad(ctx context.Context, env core.Env, r *inplaceRecord, inst databases.Instance, db string) string {
	docker := newDocker()
	defer docker.Close()
	tidy := tidyUp{clock: env.Clock, api: instanceExecer(docker), inst: inst, loader: databases.LoaderName(env.ChangeID), secrets: []string{inst.SuperPassword}}
	state := tidy.end(ctx, r.xid)
	var noRights error
	switch {
	case r.pre == "", r.rights == "":
		// A new database, whose rights are those of the dump, or nobody is owed any.
	case state == "aborted" && !r.superuser:
		r.rights = ""
	default:
		if noRights = tidy.giveBack(ctx, db, r.rights, nil); noRights == nil {
			r.rights = ""
			forgetRights(ctx, env, r.target)
		}
	}
	// The restore can also have made users of earlier restores again, and no
	// other one runs on this host.
	loaders := []string{tidy.loader}
	facts := func(db string) (f databases.LoadFacts, err error) {
		err = tidy.try(ctx, func(ctx context.Context) error {
			f, err = databases.ReadLoadFacts(ctx, tidy.api, inst, db, db)
			return err
		})
		return f, err
	}
	if f, err := facts("postgres"); err == nil {
		loaders = append(loaders, slices.DeleteFunc(f.Left, func(l string) bool { return l == tidy.loader })...)
	}
	code, stays, cause := tidy.remove(ctx, loaders)

	name, begun := "database "+db, r.outcome != restoreRunning
	var text string
	switch {
	case r.outcome == restoreLoaded, begun && r.pre != "" && state == "committed":
		text = "the restore was cut off after the load had ended: " + name + " holds the whole dump, but its materialized views may be empty"
	case r.pre == "":
		dropped := tidy.drop(ctx, db)
		f, err := facts(db)
		switch {
		case dropped:
			text = "the restore was cut off: " + name + ", which it made, was removed again, because nothing was in it"
		case err != nil:
			text = "the restore was cut off: " + name + ", if it made that yet, holds a part of the dump; drop it before you use that name again"
		case f.Owner == "":
			text = "the restore was cut off before it made " + name + "; nothing was restored"
		default:
			text = "the restore was cut off: " + name + ", which it made, holds a part of the dump; drop it before you use that name again"
		}
	case !begun:
		text = "the restore was cut off before its load began: " + name + " is as it was before"
	case state == "aborted":
		text = "the restore was cut off and its load was rolled back: " + name + " is as it was before"
	default:
		text = "the restore was cut off, and it is not known whether the load ended: " + name + " is either as it was before or holds the whole dump"
	}
	if noRights != nil {
		code, cause := failure(noRights, tidy.secrets)
		text += "; " + noRightsBack
		if !errcode.Code(code).AdminDetail() {
			text += ": " + cause
		}
		text += giveAgain
	}
	if r.superuser && begun {
		text += "; statements of the dump ran as the superuser and may have changed something outside it"
	}
	if stays != "" {
		if code.AdminDetail() {
			// Everybody who reads the host reads this text.
			cause = ""
		}
		text += "; " + loaderStays(stays, cause)
	}
	if r.pre != "" {
		text += "; " + wayBack(r.pre)
	}
	return text
}
