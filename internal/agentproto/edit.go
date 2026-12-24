package agentproto

import "strings"

// FeatureEdit: the agent answers the edit.* commands. FeatureEditOff: it
// could, but allow.edit is not true in its agent.yml.
const (
	FeatureEdit    = "edit"
	FeatureEditOff = "edit.off"
)

// EditArgs changes one text of one file of an app. Old and New are written on
// the file as look.file gives it, with its secrets hidden.
type EditArgs struct {
	// ID names the change and the copy of what was there. Not in edit.preview.
	ID        string `json:"id,omitempty"`
	Container string `json:"container"`
	Path      string `json:"path"` // one that look.files lists
	Old       string `json:"old"`  // in the file exactly once
	New       string `json:"new"`
	// Version is that of the LookFile the change was thought on. Empty in
	// edit.preview: the file as it is now.
	Version string `json:"version,omitempty"`
	// Approved: a person has seen the diff of this version. Without it,
	// edit.apply only does what EditPreview.Free allows.
	Approved bool `json:"approved,omitempty"`
	// State is the EditPreview.State of what that person saw. Another one now
	// and nothing is written.
	State string `json:"state,omitempty"`
}

// EditPreview is what a change would do. Nothing is written.
type EditPreview struct {
	Path    string `json:"path"`
	Kind    string `json:"kind"`    // compose | env | config
	Service string `json:"service"` // of the compose project; empty for a container without one
	Version string `json:"version"`
	// Diff is made of the file with its secrets hidden.
	Diff []DiffLine `json:"diff"`
	// Keys are the settings whose value changes once Compose has read all its
	// files: "services.web.mem_limit". Never the values.
	Keys []string `json:"keys"`
	// Free: every change is in the short list of what cannot open, expose or
	// lose anything. Else Why says what a person has to look at.
	Free bool     `json:"free"`
	Why  []string `json:"why"`
	// State sums up the change, what Docker Compose makes of the project with
	// and without it and the files it reads: if any of it changes, so does
	// this. It tells nothing by itself.
	State string `json:"state"`
}

// Says is what a person who decides has to read before the diff.
func (p EditPreview) Says() []string {
	if len(p.Keys) == 0 {
		return p.Why
	}
	return append([]string{"it changes " + strings.Join(p.Keys, ", ")}, p.Why...)
}

// DiffLine is one line of a file diff: " " context, "-" removed, "+" added.
type DiffLine struct {
	Op   string `json:"op"`
	Text string `json:"text"`
}

// EditIDArgs names a change made with edit.apply.
type EditIDArgs struct {
	ID string `json:"id"`
}

// EditRestored says whether there was anything to put back.
type EditRestored struct {
	Changed bool `json:"changed"`
}

// NoEdit starts the error for an id the agent keeps nothing of: it never wrote it.
const NoEdit = "there is no change with id"

// NotBack starts the error of a change that failed once written and whose file
// could not be put back.
const NotBack = "the file is changed and could not be put back"

// DiffText is a diff as text: "- " removed, "+ " added, "  " kept.
func DiffText(d []DiffLine) string {
	var b strings.Builder
	for _, l := range d {
		b.WriteString(l.Op + " " + l.Text + "\n")
	}
	return b.String()
}
