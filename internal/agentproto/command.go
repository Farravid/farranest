package agentproto

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// FeatureCommands: the agent answers the command.* commands. FeatureCommandsOff:
// it could, but allow.commands is not true in its agent.yml.
const (
	FeatureCommands    = "commands"
	FeatureCommandsOff = "commands.off"
)

const (
	// CommandLife is how long an approval is good for.
	CommandLife = 15 * time.Minute
	// CommandTime is the longest a command may run.
	CommandTime = 5 * time.Minute
	// CommandOutput is what is kept of what it prints: its start and its end.
	CommandOutput = 64 << 10
	// CommandMax is the longest command there may be: a person has to read it
	// whole before saying yes.
	CommandMax = 4000
	// CommandWhyMax is the longest reason, in characters: more would push the
	// command out of view.
	CommandWhyMax = 500
	// CommandUser runs every approved command.
	CommandUser = "root"
)

// CommandArgs is one command a person approved, for command.run.
type CommandArgs struct {
	// ID is random and good for one run: the agent writes it down first.
	ID      string `json:"id"`
	Command string `json:"command"`
	// Machine is the fingerprint of the machine it was approved for.
	Machine string `json:"machine"`
	// SHA256 is the CommandDigest the person approved.
	SHA256  string    `json:"sha256"`
	Expires time.Time `json:"expires"`
}

// CommandResult is how a command ended. Printed comes from outside: it is not
// trusted.
type CommandResult struct {
	Exit    int    `json:"exit"` // -1: it did not exit by itself
	Printed string `json:"output"`
	// Dropped is how many bytes of the output were not kept.
	Dropped int64 `json:"dropped,omitempty"`
	// Ended is "" for one that ended by itself, "timeout" or "stopped".
	Ended string `json:"ended,omitempty"`
}

// CommandDigest is what an approval covers: this text on this machine. The
// fingerprint has no line breaks, so nothing can pass from one to the other.
func CommandDigest(machine, command string) string {
	sum := sha256.Sum256([]byte("farranest command 1\n" + machine + "\n" + command))
	return hex.EncodeToString(sum[:])
}

// CheckCommand refuses a text nobody could read whole, or that would not reach
// the shell as it was read.
func CheckCommand(s string) error {
	switch {
	case strings.TrimSpace(s) == "":
		return errors.New("the command is empty")
	case len(s) > CommandMax:
		return fmt.Errorf("the command is too long: %d bytes at most", CommandMax)
	case !utf8.ValidString(s):
		return errors.New("the command is not valid text")
	case strings.ContainsRune(s, 0):
		return errors.New("the command has a null character")
	}
	return nil
}

var (
	manySpaces = regexp.MustCompile(` {9,}`)
	manyLines  = regexp.MustCompile(`\n(?: *\n){3,}`)
)

// lookAlikes are Latin signs that pass for one of the shell, a quote or a space.
const lookAlikes = "¦¨¯´·¸«»¬×÷ŉŀĿſ"

// plainRune says whether a person reads r as what it is: ASCII, and the letters
// with accents of European languages. Past them come letters like ǀ and ǃ.
func plainRune(r rune) bool {
	if r < 0x80 {
		return unicode.IsPrint(r)
	}
	if r < 0x180 {
		return unicode.IsPrint(r) && !strings.ContainsRune(lookAlikes, r)
	}
	return strings.ContainsRune("ȘșȚțƠơƯư", r)
}

// ShownName is ShownCommand for a name, which has only one line.
func ShownName(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i], _ = ShownCommand(l)
	}
	return strings.Join(lines, "⟨U+000A⟩")
}

// ShownCommand is the text of a command for a person to read, and whether it
// had anything to write another way. Only Latin letters, signs and line breaks
// stay as they are: a letter of another alphabet can look like one of these,
// and control and direction characters change what is seen. Long gaps, which
// push the rest out of sight, are counted.
func ShownCommand(s string) (shown string, odd bool) {
	var b strings.Builder
	for _, r := range s {
		if r == '\n' || plainRune(r) {
			b.WriteRune(r)
			continue
		}
		odd = true
		fmt.Fprintf(&b, "⟨U+%04X⟩", r)
	}
	// Lines first: one made only of spaces is an empty one.
	out := manyLines.ReplaceAllStringFunc(b.String(), func(m string) string {
		odd = true
		return fmt.Sprintf("\n⟨%d empty lines⟩\n", strings.Count(m, "\n")-1)
	})
	out = manySpaces.ReplaceAllStringFunc(out, func(m string) string {
		odd = true
		return fmt.Sprintf(" ⟨%d spaces⟩ ", len(m))
	})
	return out, odd
}

// CommandLost is the start of the agent's error when it started a command and
// lost it: it may have done something.
const CommandLost = "the command was started, but how it ended is not known"

// CommandNotRunning is the agent's error when it has no such command to stop.
const CommandNotRunning = "that command is not running"

// CommandEnd is how an approved command ended, for the person who approved it.
type CommandEnd struct {
	State    string `json:"state"`
	ExitCode *int   `json:"exitCode"`
	Seconds  int    `json:"seconds"`
	// Output is nil when it is no longer in memory: it is written nowhere.
	Output  *string `json:"output"`
	Dropped int64   `json:"dropped"`
	// Cut: Output is missing a part that was left out for the model.
	Cut bool `json:"cut,omitempty"`
}
