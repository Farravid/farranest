// Command gen rebuilds internal/oui/oui.csv.gz from the IEEE registries
// (MA-L, MA-M, MA-S). Run with `go generate ./internal/oui`. It is the only
// code in Farranest that downloads the OUI data; the scanner never queries outside.
package main

import (
	"compress/gzip"
	"encoding/csv"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"
)

var sources = []string{
	"https://standards-oui.ieee.org/oui/oui.csv",
	"https://standards-oui.ieee.org/oui28/mam.csv",
	"https://standards-oui.ieee.org/oui36/oui36.csv",
}

func main() {
	out := "oui.csv.gz"
	if len(os.Args) > 1 {
		out = os.Args[1]
	}
	// Local CSVs can be passed with OUI_FILES=a.csv,b.csv,c.csv (offline rebuild).
	var readers []io.Reader
	if f := os.Getenv("OUI_FILES"); f != "" {
		for _, p := range strings.Split(f, ",") {
			fh, err := os.Open(p)
			if err != nil {
				fail(err)
			}
			defer fh.Close()
			readers = append(readers, fh)
		}
	} else {
		c := &http.Client{Timeout: 2 * time.Minute}
		for _, u := range sources {
			resp, err := c.Get(u)
			if err != nil {
				fail(err)
			}
			if resp.StatusCode != 200 {
				fail(fmt.Errorf("%s: %s", u, resp.Status))
			}
			defer resp.Body.Close()
			readers = append(readers, resp.Body)
		}
	}
	lines := map[string]string{}
	for _, r := range readers {
		cr := csv.NewReader(r)
		cr.FieldsPerRecord = -1
		cr.LazyQuotes = true
		head := true
		for {
			rec, err := cr.Read()
			if err == io.EOF {
				break
			}
			if err != nil {
				fail(err)
			}
			if head {
				head = false
				continue
			}
			if len(rec) < 3 {
				continue
			}
			prefix := strings.ToUpper(strings.TrimSpace(rec[1]))
			if n := len(prefix); n != 6 && n != 7 && n != 9 {
				continue
			}
			vendor := strings.Join(strings.Fields(rec[2]), " ")
			if vendor == "" || strings.ContainsAny(vendor, "\t\n") {
				continue
			}
			lines[prefix] = vendor
		}
	}
	keys := make([]string, 0, len(lines))
	for k := range lines {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	f, err := os.Create(out)
	if err != nil {
		fail(err)
	}
	zw, _ := gzip.NewWriterLevel(f, gzip.BestCompression)
	zw.Header.ModTime = time.Time{} // reproducible output
	for _, k := range keys {
		fmt.Fprintf(zw, "%s\t%s\n", k, lines[k])
	}
	if err := zw.Close(); err != nil {
		fail(err)
	}
	f.Close()
	fmt.Printf("%d prefixes → %s\n", len(keys), out)
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "oui gen:", err)
	os.Exit(1)
}
