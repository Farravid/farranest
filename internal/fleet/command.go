package fleet

import (
	"context"
	"errors"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

// Commands a person approved, which only an agent whose agent.yml has
// allow.commands runs. internal/httpapi decides whether there is an approval.

var (
	ErrCommandsOff = errors.New("commands_off")
	ErrCommandsOld = errors.New("commands_old")
)

const (
	// commandWait: the agent stops the command first and answers.
	commandWait     = agentproto.CommandTime + 30*time.Second
	commandStopWait = 20 * time.Second
)

// CommandMachine is the machine a command would run on.
type CommandMachine struct {
	Name, Hostname, Fingerprint string
	peer                        Peer
}

// CommandMachine fails when that machine does not run commands now.
func (f *Fleet) CommandMachine(id int64) (CommandMachine, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, err := f.ableLocked(id, canCommand)
	if err != nil {
		return CommandMachine{}, err
	}
	return CommandMachine{Name: m.name, Hostname: m.hostname, Fingerprint: m.fingerprint, peer: m.peer}, nil
}

// RunCommand sends the order to the machine q.Machine names, and to no other
// that took its place meanwhile.
func (f *Fleet) RunCommand(ctx context.Context, id int64, q agentproto.CommandArgs) (agentproto.CommandResult, error) {
	m, err := f.CommandMachine(id)
	if err != nil {
		return agentproto.CommandResult{}, err
	}
	if m.Fingerprint != q.Machine {
		return agentproto.CommandResult{}, ErrMachineChanged
	}
	return ask[agentproto.CommandResult](ctx, m.peer, commandWait, "command.run", q)
}

// StopCommand stops the one with that ID, and all it started.
func (f *Fleet) StopCommand(ctx context.Context, id int64, ref string) error {
	m, err := f.CommandMachine(id)
	if err != nil {
		return err
	}
	_, err = ask[struct{}](ctx, m.peer, commandStopWait, "command.stop", agentproto.CommandArgs{ID: ref})
	// The agent says it stopped it with an answer that holds nothing.
	if errors.Is(err, ErrLookAnswer) {
		return nil
	}
	return err
}
