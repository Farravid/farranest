package demo

import (
	"os"
	"path/filepath"

	"github.com/farravid/farranest/internal/knowledge"
)

// SeedSkills writes two skills of the person's: one in use and one with a
// mistake in its header. A demo started again keeps what was changed.
func SeedSkills(k *knowledge.Store) error {
	if _, err := os.Stat(k.Dir); err == nil {
		return nil
	}
	if _, err := k.Save(photosSkill); err != nil {
		return err
	}
	dir := filepath.Join(k.Dir, "movie-night")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(brokenSkill), 0o640)
}

const photosSkill = `---
name: photos-slow
description: "Photos are slow to load or thumbnails are missing in Immich."
---

1. Look at the open incidents and at the machine immich-server runs on: its memory and its disk.
2. Look at the log of immich-machine-learning. While it indexes new photos, everything else is slow, and it ends on its own.
3. If the log of immich-server says that the database does not answer, the cause is immich-postgres: look at that one.

Tell me which of the three it is, and restart nothing during a backup (03:00 to 04:00).
`

const brokenSkill = `---
name: movie-night
---

Before 23:00, don't restart jellyfin: we are watching something.
`
