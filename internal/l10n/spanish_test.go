package l10n

import (
	"go/scanner"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// A line may keep Spanish when it says why with a "spanish:ok" comment
// (identifiers already stored in databases or on machines).
//
// Spanish lives in the catalog (es_*.go) and the web's es.ts. Everything
// else the hub, the agent and their scripts say is English.
var spanishAllowed = []string{
	"internal/l10n/es_",          // the Spanish catalog
	"internal/l10n/l10n_test.go", // catalog fixtures
	"internal/l10n/spanish_test.go",
	"internal/oui/oui.csv.gz", // vendor names from the IEEE registry
	"src/",                    // the web has its own i18n (src/i18n/es.ts)
	"website/",                // docs site, checked by its own build
	"CHANGELOG.md",            // history, written by release-please
	"public/",
	"package-lock.json",
	"internal/exam/cases/", // release notes, quoted as published
	// Migrations already applied keep their text: their checksum is recorded.
	"internal/store/migrations/0001_base.sql",
	"internal/store/testdata/legacy/",
	// Scripts from before the move to English, as installations have them saved.
	"internal/fleet/testdata/plans-2b61b86/",
}

var (
	accentRe = regexp.MustCompile(`[áéíóúñÁÉÍÓÚÑ¿¡]`)
	// Words that alone give Spanish away (no accent to catch them).
	strongRe = regexp.MustCompile(`(?i)\b(fusionado|fallaron|fallo|disco|discos|contenedor(es)?|servicios?|copias?|fotos|archivos|comprobaci[oó]n(es)?|avisos?|propuestas?|archivar|archivado|m[aá]quinas?|desconocidos?|reinicia[rd]?o?|guardad[oa]s?|borrad[oa]s?|actualizaci[oó]n(es)?|multimedia|dom[oó]tica|vigilados?|ninguno|ninguna|sin monitores|restauraciones|piloto|tarea|tareas)\b`)
	wordRe   = regexp.MustCompile(`(?i)\b(el|la|los|las|del|que|una|unos|por|para|con|sin|ya|hay|está|están|pero|cuando|este|esta|esto|sus|se|al|lo|nada|todo|tiene|puede|falta|si|no hay|desde|hasta)\b`)
)

// identRe: a lowercase ASCII token such as "pilot" or "updates/risk"
// is an identifier (ids, enum values stored in databases), never a message:
// the catalog refuses single lowercase words.
var identRe = regexp.MustCompile("^[\"`][a-z0-9_:/.-]*[\"`]$")

func spanish(s string) bool {
	if identRe.MatchString(s) {
		return false
	}
	if accentRe.MatchString(s) || strongRe.MatchString(s) {
		return true
	}
	seen := map[string]bool{}
	for _, m := range wordRe.FindAllString(s, -1) {
		seen[strings.ToLower(m)] = true
	}
	return len(seen) >= 2
}

// A font or an image inside an SVG is not text, and its letters can spell words.
var embedded = regexp.MustCompile(`base64,[A-Za-z0-9+/=]+`)

func TestNoSpanishOutsideCatalog(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("git", "-C", root, "ls-files").Output()
	if err != nil {
		t.Skip("not a git checkout:", err)
	}
	found := 0
	report := func(path string, line int, text string) {
		found++
		if found <= 100000 {
			t.Errorf("%s:%d: Spanish text: %s", path, line, strings.TrimSpace(text))
		}
	}
files:
	for _, path := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		for _, p := range spanishAllowed {
			if strings.HasPrefix(path, p) {
				continue files
			}
		}
		b, err := os.ReadFile(filepath.Join(root, path))
		if err != nil || strings.ContainsRune(string(b[:min(len(b), 8000)]), 0) {
			continue
		}
		if !strings.HasSuffix(path, ".go") {
			for i, l := range strings.Split(string(b), "\n") {
				if spanish(embedded.ReplaceAllString(l, "")) && !strings.Contains(l, "spanish:ok") {
					report(path, i+1, l)
				}
			}
			continue
		}
		fset := token.NewFileSet()
		f := fset.AddFile(path, -1, len(b))
		var s scanner.Scanner
		s.Init(f, b, nil, scanner.ScanComments)
		lines := strings.Split(string(b), "\n")
		for {
			pos, tok, lit := s.Scan()
			if tok == token.EOF {
				break
			}
			line := fset.Position(pos).Line
			if (tok == token.STRING || tok == token.COMMENT || tok == token.CHAR) && spanish(lit) && !strings.Contains(lines[line-1], "spanish:ok") {
				report(path, line, lit)
			}
		}
	}
	if found > 0 {
		t.Logf("%d Spanish texts outside the catalog", found)
	}
}

// The catalog goes English → Spanish: a key that reads as Spanish is an entry
// written the wrong way round, and the English text the code emits stays
// untranslated.
func TestCatalogKeysAreEnglish(t *testing.T) {
	quotedIdent := regexp.MustCompile(`"[a-z0-9_:/.-]*"`) // runbook ids such as "reiniciar"
	for k := range es {
		if spanish(quotedIdent.ReplaceAllString(k, "")) {
			t.Errorf("catalog key looks Spanish (entry the wrong way round?): %q", k)
		}
	}
}
