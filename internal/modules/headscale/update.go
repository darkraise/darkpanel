package headscale

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/modules/headscale/hsapi"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

const (
	updateTime = 20 * time.Minute
	// backTime is what putting the server back as it was may take after a change that failed, also when that ran out of
	// time itself.
	backTime = 5 * time.Minute

	// maxCopy is how much data an update copies, and tarSpare what an archive has beside the files in it.
	maxCopy  = 64 << 20
	tarSpare = 1 << 20
	// copiesDir holds the data of the server as it was before the last update, one file for each change that made one.
	copiesDir   = "/var/lib/darkpanel/agent/headscale-copies"
	copyName    = `[0-9A-Za-z-]{1,64}\.tar`
	copyPattern = `^` + copyName + `$`

	imageResource = ID + ".image:"
)

// copyFile is what a copy is called, or the temporary file that is left of one whose write was killed.
var copyFile = lazyregexp.New(`^(?:(` + copyName + `)|\.(` + copyName + `)\.darkpanel-[0-9a-f]{16})$`)

func (m module) serverUpdate() core.ActionDef {
	return core.DefineTask[wire.UpdateInput, wire.Updated](core.ActionSpec{
		Name:    ID + ".server.update",
		Summary: "Update the Headscale server of this host to the release that this version of Darkpanel runs. Its data is copied first.",
		Version: 1, Class: core.ClassCompensable, Side: core.SideAgent, LockKeys: []string{lockKey}, MinScope: core.ScopeAdmin, AdminRecord: true,
		ApplyTimeout: updateTime,
	}, updateHandler{m: m})
}

// updateHandler has the server run another image. A server's record names the image that it ran before until the new one
// has shown that it lost nothing, and headscale_updates says how far the change has got.
type updateHandler struct{ m module }

// before is a server that can be updated.
type before struct {
	r            *row
	size         int64 // of its data
	nodes, users int   // that it knows
}

func imageState(image string) core.StateDoc { return doc(map[string]any{"image": image}) }

func (h updateHandler) prepare(ctx context.Context, env core.Env) (before, error) {
	r, _, err := h.m.open(ctx, env)
	if err != nil {
		return before{}, err
	}
	b := before{r: r}
	if b.nodes, b.users, err = h.count(ctx, env); err != nil || r.Image == Image {
		return b, err
	}
	major, minor := minorOf(releaseOf(r.Image))
	if toMajor, toMinor := minorOf(releaseOf(Image)); major != toMajor || minor != toMinor {
		return b, refuse(errcode.InvalidInput, "the server runs Headscale %s, and this release of Darkpanel has no way from there to %s", releaseOf(r.Image), releaseOf(Image))
	}
	// The volume is made anew when an update fails, which nobody else on it would let happen.
	if err := h.m.soleUser(ctx); err != nil {
		return b, err
	}
	v, err := h.m.volume(ctx)
	if err != nil {
		return b, err
	}
	if b.size, err = dataSize(v); err != nil {
		return b, errcode.Wrap(errcode.Unavailable, err, "the size of the server's data cannot be read")
	}
	if b.size > maxCopy {
		return b, refuse(errcode.InvalidInput, "the server's data takes %s, and an update copies at most %s of it", megabytes(b.size), megabytes(maxCopy))
	}
	return b, nil
}

func megabytes(n int64) string { return fmt.Sprintf("%.1f MB", float64(n)/(1<<20)) }

// dataSize is how much the files of the server's data directory take. The server deletes some of them at any time, and
// a link counts as itself.
func dataSize(v *dockerapi.Volume) (size int64, err error) {
	err = filepath.WalkDir(filepath.Join(v.Mountpoint, dataDir), func(_ string, d fs.DirEntry, err error) error {
		var info fs.FileInfo
		if err == nil {
			info, err = d.Info()
		}
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		size += info.Size()
		return nil
	})
	return size, err
}

// count is how many devices and users the server knows. A device that signed in with an ephemeral key does not count,
// since the server removes it by itself.
func (h updateHandler) count(ctx context.Context, env core.Env) (nodes, users int, err error) {
	r, err := h.m.deployed(ctx, env)
	if err != nil {
		return 0, 0, err
	}
	api, err := h.m.client(env, r)
	if err != nil {
		return 0, 0, err
	}
	_, people, devices, err := newestOf(ctx, api)
	if err != nil {
		return 0, 0, h.m.answer(ctx, env, r, err)
	}
	return len(slices.DeleteFunc(devices, func(n hsapi.Node) bool { return n.Ephemeral })), len(people), nil
}

func (h updateHandler) Plan(ctx context.Context, env core.Env, _ wire.UpdateInput) (core.PlanOutcome, error) {
	b, err := h.prepare(ctx, env)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	out := core.PlanOutcome{StateHash: stateHash(b.r.ChangeID, b.r.Image, Image)}
	if b.r.Image == Image {
		return out, nil
	}
	out.Diff = []core.DiffLine{
		line("-", "Headscale %s", releaseOf(b.r.Image)),
		line("+", "Headscale %s, the image %s", releaseOf(Image), Image),
		line(" ", "%s of data are copied while the server is stopped; devices that are connected keep their connections, and nothing can join or change", megabytes(b.size)),
		line(" ", "when the new release does not start, or knows fewer than the %s and %s of now, the old one runs again with the copy",
			quantity(b.nodes, "device"), quantity(b.users, "user")),
	}
	return out, nil
}

func (h updateHandler) Task(ctx context.Context, env core.Env, _ wire.UpdateInput) (wire.Updated, error) {
	b, err := h.prepare(ctx, env)
	if err != nil {
		h.m.explain(ctx, env, err, "the server did not answer within 20 minutes")
		return wire.Updated{}, err
	}
	r := b.r
	out := wire.Updated{From: releaseOf(r.Image), To: releaseOf(Image)}
	if r.Image == Image {
		return out, lifecycle.KeepUndoWindow(ctx, env.DB, env.ChangeID)
	}
	after := imageState(Image)
	seq, err := env.Effects.Intend(ctx, core.Effect{Kind: core.EffectModify, Resource: imageResource + r.Domain, Local: true, InverseLocal: true,
		Before: imageState(r.Image), After: &after}, nil)
	if err != nil {
		return wire.Updated{}, err
	}
	u := &update{changeID: env.ChangeID, from: r.Image, to: Image, phase: updateRecorded}
	if err := saveUpdate(ctx, env.DB, env.Clock.Now(), u, nil); err != nil {
		return wire.Updated{}, err
	}
	if err := h.replace(ctx, env, r, u); err != nil {
		h.m.explain(ctx, env, err, "the update was not through within 20 minutes")
		back, cancel := context.WithTimeout(context.WithoutCancel(ctx), backTime)
		defer cancel()
		if berr := h.back(back, env, u); berr != nil {
			env.Log.Warn("headscale: the release before the update does not run again yet", "error", berr)
		}
		return wire.Updated{}, err
	}
	h.tidy(ctx, env, u)
	return out, env.Effects.Made(ctx, seq, imageResource+r.Domain, after)
}

// replace has the server of r run the image that u brings. All that may take long is done before the server stops.
func (h updateHandler) replace(ctx context.Context, env core.Env, r *row, u *update) error {
	reach := func(phase string, r *row) error {
		u.phase = phase
		return saveUpdate(ctx, env.DB, env.Clock.Now(), u, r)
	}
	if err := h.m.ensureImage(ctx, env, u.to); err != nil {
		return err
	}
	v, err := h.m.volume(ctx)
	if err != nil {
		return err
	}
	next := *r
	next.Image = u.to
	files, err := h.m.config(ctx, env, &next, v)
	if err != nil {
		return err
	}
	// From here on no other change of the server begins, so that nobody is missed who was deleted meanwhile.
	r.Phase = wire.PhaseUpdating
	if err := reach(updateRecorded, r); err != nil {
		return err
	}
	if u.nodes, u.users, err = h.count(ctx, env); err != nil {
		return err
	}
	if err := reach(updateStopped, nil); err != nil {
		return err
	}
	if _, err := h.m.d.docker.StopContainer(ctx, containerName, stopGrace); err != nil {
		return dockerError("stop the container "+containerName, err)
	}
	if u.copy, u.sum, err = h.copyData(ctx, env); err != nil {
		return err
	}
	if err := reach(updateCopied, nil); err != nil {
		return err
	}
	if err := h.m.remake(ctx, env, &next, files, nil); err != nil {
		return err
	}
	if err := reach(updateStarting, nil); err != nil {
		return err
	}
	if err := h.m.begin(ctx, &next); err != nil {
		return err
	}
	if err := h.keepsAll(ctx, env, u); err != nil {
		return err
	}
	next.Phase, next.Failure = wire.PhaseReady, ""
	return reach(updateDone, &next)
}

// keepsAll refuses a new release that is another one than it should be, or lost somebody.
func (h updateHandler) keepsAll(ctx context.Context, env core.Env, u *update) error {
	r, err := h.m.deployed(ctx, env)
	if err != nil {
		return err
	}
	api, err := h.m.client(env, r)
	if err != nil {
		return err
	}
	id, err := api.Identity(ctx)
	if err != nil {
		return h.m.answer(ctx, env, r, err)
	}
	if id.Version != releaseOf(u.to) {
		return refuse(errcode.HeadscaleNotReady, "the new container runs Headscale %s and not %s", id.Version, releaseOf(u.to))
	}
	nodes, users, err := h.count(ctx, env)
	if err != nil {
		return err
	}
	if nodes < u.nodes || users < u.users {
		return refuse(errcode.HeadscaleNotReady, "Headscale %s knows %s and %s, and %s knew %s and %s", releaseOf(u.to), quantity(nodes, "device"), quantity(users, "user"),
			releaseOf(u.from), quantity(u.nodes, "device"), quantity(u.users, "user"))
	}
	return nil
}

// copyData writes the data of the stopped server to a file of this host. It returns the file's name and its checksum once
// the file can be read back and has what the server needs to go on.
func (h updateHandler) copyData(ctx context.Context, env core.Env) (name, sum string, err error) {
	from, err := h.m.d.docker.CopyFromContainer(ctx, containerName, path.Join(volumePath, dataDir))
	if err != nil {
		return "", "", dockerError("copy the server's data", err)
	}
	defer func() { _ = from.Close() }()
	data, err := io.ReadAll(io.LimitReader(from, maxCopy+tarSpare+1))
	if err != nil {
		return "", "", dockerError("copy the server's data", err)
	}
	if len(data) > maxCopy+tarSpare {
		return "", "", refuse(errcode.InvalidInput, "the server's data has grown over %s, the most that an update copies", megabytes(maxCopy))
	}
	if err := whole(data); err != nil {
		return "", "", err
	}
	name = env.ChangeID + ".tar"
	if err := env.Files.WriteManaged(ctx, ID, h.m.d.copies, name, data, 0o600, 0, 0); err != nil {
		return "", "", errcode.Wrap(errcode.Unavailable, err, "the copy of the server's data cannot be written")
	}
	written := sha256.Sum256(data)
	sum = hex.EncodeToString(written[:])
	if _, err := h.readCopy(name, sum); err != nil {
		return "", "", err
	}
	return name, sum, nil
}

// whole checks that an archive of the data directory can be put back: it can be read to its end, has the two files without
// which every device would have to sign in again, and has nothing that Docker might refuse to unpack. The server can have
// put anything there, as can whoever wrote a backup that was restored.
func whole(archive []byte) error {
	missing := []string{dataDir + "db.sqlite", dataDir + "noise_private.key"}
	for r := tar.NewReader(bytes.NewReader(archive)); ; {
		f, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return errcode.Wrap(errcode.Unavailable, err, "Docker did not copy all of the server's data")
		}
		if plain := f.Typeflag == tar.TypeReg || f.Typeflag == tar.TypeDir; !plain || !strings.HasPrefix(f.Name, dataDir) || !fs.ValidPath(strings.TrimSuffix(f.Name, "/")) {
			return refuse(errcode.InvalidInput, "the server's data has %q, which is no file or directory of its own and could not be put back; delete it from the volume %s first",
				hsapi.Line(f.Name), volumeName)
		}
		missing = slices.DeleteFunc(missing, func(name string) bool { return name == f.Name && f.Size > 0 })
	}
	if len(missing) > 0 {
		return refuse(errcode.Unavailable, "Docker did not copy all of the server's data: the copy lacks %s", strings.Join(missing, " and "))
	}
	return nil
}

func (h updateHandler) readCopy(name, sum string) ([]byte, error) {
	data, err := platform.ReadRegularFileBeneath(h.m.d.copies, name, maxCopy+tarSpare)
	if err == nil {
		if read := sha256.Sum256(data); hex.EncodeToString(read[:]) == sum {
			return data, nil
		}
		err = errors.New("headscale: it has another checksum")
	}
	return nil, errcode.Wrap(errcode.Unavailable, err, "the copy of the server's data, "+filepath.Join(h.m.d.copies, name)+", cannot be read back")
}

// copies are the names of the files with the data from before an update, also of those of which a killed write left only
// its temporary file. Whatever writes or deletes one of them deletes that too.
func (m module) copies() ([]string, error) {
	entries, err := os.ReadDir(m.d.copies)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, errcode.Wrap(errcode.Unavailable, err, "the copies of the server's data cannot be listed")
	}
	names := []string{}
	for _, e := range entries {
		if f := copyFile.FindStringSubmatch(e.Name()); f != nil {
			names = append(names, f[1]+f[2])
		}
	}
	return sorted(names), nil
}

// dropCopies deletes them but for keep. Past one that stays it goes on, and fails then.
func (m module) dropCopies(ctx context.Context, env core.Env, keep string) error {
	names, err := m.copies()
	errs := []error{err}
	for _, name := range names {
		if name == keep {
			continue
		}
		if err := env.Files.RemoveManaged(ctx, ID, m.d.copies, name); err != nil {
			errs = append(errs, errcode.Wrap(errcode.Unavailable, err, "the copy of the server's data, "+filepath.Join(m.d.copies, name)+", cannot be deleted"))
		}
	}
	return errors.Join(errs...)
}

func (h updateHandler) Verify(ctx context.Context, env core.Env, _ wire.UpdateInput, _ wire.Updated) error {
	r, api, err := h.m.open(ctx, env)
	if err != nil {
		return err
	}
	if r.Image != Image {
		return fmt.Errorf("headscale: the server runs %s, not %s", r.Image, Image)
	}
	return h.m.answer(ctx, env, r, api.Check(ctx))
}
