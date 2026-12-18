package gitops

import (
	"context"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/upd"
)

func TestProposeAndRestoreFiles(t *testing.T) {
	eachForge(t, func(t *testing.T, f *store, c *Client) {
		ctx := context.Background()
		f.files["main"]["stacks/files/compose.yaml"] = "services:\n  nextcloud:\n    image: nextcloud:32.0.1-apache\n    env_file: .env\n"
		f.files["main"]["stacks/files/.env"] = "DB_PASSWORD=s3cret\n"

		if rf, err := c.ReadFile(ctx, "alex/homelab", "main", "stacks/files/missing.env"); rf != nil || err != nil {
			t.Fatalf("missing file: %v %v", rf, err)
		}
		comp, err := c.ReadFile(ctx, "alex/homelab", "main", "stacks/files/compose.yaml")
		if err != nil || comp == nil {
			t.Fatal(err)
		}
		env, _ := c.ReadFile(ctx, "alex/homelab", "main", "stacks/files/.env")
		newComp := strings.Replace(string(comp.Content), "32.0.1", "32.0.2", 1)
		newEnv := string(env.Content) + "NEXTCLOUD_UPDATE=1\n"
		ch, err := c.ProposeFiles(ctx, "alex/homelab", "main", "fix-nextcloud-32.0.2-apache",
			[]upd.RepoFile{{Path: comp.Path, Content: []byte(newComp), SHA: comp.SHA}, {Path: env.Path, Content: []byte(newEnv), SHA: env.SHA}},
			"farranest: fix for nextcloud 32.0.2-apache", "Explanation")
		if err != nil || ch.PRNumber == 0 || ch.CommitSHA != "" || ch.BaseSHA == "" || ch.Mode != "pr" {
			t.Fatalf("%+v %v", ch, err)
		}
		if strings.Contains(f.files["main"]["stacks/files/compose.yaml"], "32.0.2") {
			t.Fatal("a proposal must never touch main")
		}
		br := f.files["farranest/fix-nextcloud-32.0.2-apache"]
		if br["stacks/files/.env"] != newEnv || br["stacks/files/compose.yaml"] != newComp {
			t.Fatalf("branch: %v", br)
		}
		if st, _ := c.Status(ctx, ch); st.Merged {
			t.Fatal("not merged")
		}

		// A person merges it; then the fix fails and Farranest restores both files.
		f.files["main"]["stacks/files/compose.yaml"], f.files["main"]["stacks/files/.env"] = newComp, newEnv
		expect := map[string]string{"stacks/files/compose.yaml": sum([]byte(newComp)), "stacks/files/.env": sum([]byte(newEnv))}
		rv, err := c.RestoreFiles(ctx, ch, expect, "Revert: arreglo de nextcloud")
		if err != nil || rv.CommitSHA == "" {
			t.Fatalf("%+v %v", rv, err)
		}
		if f.files["main"]["stacks/files/.env"] != "DB_PASSWORD=s3cret\n" || !strings.Contains(f.files["main"]["stacks/files/compose.yaml"], "32.0.1") {
			t.Fatalf("not restored: %v", f.files["main"])
		}

		// Someone edited a file since: refuse instead of clobbering.
		f.files["main"]["stacks/files/.env"] = newEnv + "OTHER=1\n"
		f.files["main"]["stacks/files/compose.yaml"] = newComp
		if _, err := c.RestoreFiles(ctx, ch, expect, "Revert"); err == nil || !strings.Contains(err.Error(), "changed after the fix") {
			t.Fatalf("must refuse: %v", err)
		}
	})
}
