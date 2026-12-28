package fleet

import (
	"context"
	"errors"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

// Changes of an app's files, which only an agent whose agent.yml has
// allow.edit makes. internal/appedit decides when, and puts them back.

var (
	ErrEditOff = errors.New("edit_off")
	ErrEditOld = errors.New("edit_old")
)

const (
	// editWait covers what docker compose takes to read a project twice.
	editWait = 75 * time.Second
	// editUpWait: stopping an app and starting it again.
	editUpWait = 6 * time.Minute
)

// Machine.Edit has the values of Machine.Checks. disabled: allow.edit is not
// true in its agent.yml, or it has no compose.roots.

func edit[T any](ctx context.Context, f *Fleet, id int64, wait time.Duration, name string, args any) (T, error) {
	return askMachine[T](ctx, f, id, canEdit, wait, name, args)
}

func (f *Fleet) editFile(ctx context.Context, name, ref string, q agentproto.EditArgs) (agentproto.EditPreview, error) {
	t, err := f.resolve(ref)
	if err != nil {
		return agentproto.EditPreview{}, err
	}
	q.Container = t.name
	out, err := edit[agentproto.EditPreview](ctx, f, t.mid, editWait, name, q)
	if out.Diff == nil {
		out.Diff = []agentproto.DiffLine{}
	}
	if out.Keys == nil {
		out.Keys = []string{}
	}
	if out.Why == nil {
		out.Why = []string{}
	}
	return out, err
}

// EditPreview says what a change of one of the app's files would do.
func (f *Fleet) EditPreview(ctx context.Context, ref string, q agentproto.EditArgs) (agentproto.EditPreview, error) {
	return f.editFile(ctx, "edit.preview", ref, q)
}

// EditApply writes the change, with the copy kept by the agent under q.ID. The
// app does not take it until EditUp.
func (f *Fleet) EditApply(ctx context.Context, ref string, q agentproto.EditArgs) (agentproto.EditPreview, error) {
	return f.editFile(ctx, "edit.apply", ref, q)
}

// EditUp has the app take its files as they are now.
func (f *Fleet) EditUp(ctx context.Context, machine int64, id string) error {
	_, err := edit[struct{}](ctx, f, machine, editUpWait, "edit.up", agentproto.EditIDArgs{ID: id})
	return err
}

// EditRestore puts the file back as it was before the change.
func (f *Fleet) EditRestore(ctx context.Context, machine int64, id string) error {
	_, err := edit[agentproto.EditRestored](ctx, f, machine, editWait, "edit.restore", agentproto.EditIDArgs{ID: id})
	return err
}

// EditEnd tells the machine that the change needs no more looking after.
func (f *Fleet) EditEnd(ctx context.Context, machine int64, id string) error {
	_, err := edit[struct{}](ctx, f, machine, editWait, "edit.end", agentproto.EditIDArgs{ID: id})
	return err
}
