package outside

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/net/publicsuffix"
	"golang.org/x/text/unicode/norm"

	"github.com/farravid/farranest/internal/catalog"
	"github.com/farravid/farranest/internal/redact"
)

// maxSent is what the arguments of a call may weigh. A query is short; more
// than this is somebody else's data leaving the house.
const maxSent = 2000

// maxRounds is how many times a text may be percent-encoded over itself.
const maxRounds = 5

const (
	hiddenMachine = "[machine]"
	hiddenHost    = "[host]"
	hiddenAddress = "[address]"
	hiddenEmail   = "[email]"
	hiddenUser    = "[user]"
)

var (
	localRE  = regexp.MustCompile(`(?i)(?:[\pL\pN_-]+\.)+(?:local|lan|home\.arpa|internal|localhost|localdomain|home|intranet)\b\.?`)
	emailRE  = regexp.MustCompile(`[\pL\pN._%+-]+@[\pL\pN.-]+`)
	userRE   = regexp.MustCompile("([/\\\\](?:home|Users)[/\\\\])[^/\\\\\\s\"'`:;,()<>]+")
	macRE    = regexp.MustCompile(`(?i)[0-9a-f]{1,2}(?::[0-9a-f]{1,2}){5,}`)
	otherMAC = regexp.MustCompile(`(?i)(^|[^\pL\pN])(?:[0-9a-f]{2}(?:-[0-9a-f]{2}){5}|[0-9a-f]{4}\.[0-9a-f]{4}\.[0-9a-f]{4}|[0-9a-f]{12})($|[^\pL\pN])`)
	v4RE     = regexp.MustCompile(`\d+(?:\.\d+){3,}`)
	v6RE     = regexp.MustCompile(`[\pL\pN:.]*:[\pL\pN:.]*:[\pL\pN:.]*`)
	pctRE    = regexp.MustCompile(`%[0-9A-Fa-f]{2}`)
	base64RE = regexp.MustCompile(`[A-Za-z0-9+/_-]{16,}`)
	hexRE    = regexp.MustCompile(`(?i)[0-9a-f]{16,}`)
	hiddenRE = regexp.MustCompile(`\[(?:machine|host|address|email|user)\]|‹[^›]*›`)
)

// filter replaces what would tell an outside server about this house: its
// secrets, addresses, domains and the names of its machines.
type filter struct {
	names   *regexp.Regexp
	domains *regexp.Regexp
}

// visible drops the characters a person does not see, which would show them
// one text and give the model another. It also joins what looks the same.
func visible(s string) string {
	// Twice: joining turns some letters into others that are not seen.
	return strings.Map(seenRune, norm.NFKC.String(strings.Map(seenRune, s)))
}

func seenRune(r rune) rune {
	const emptyBraille = '\u2800'
	if r == '\n' || r == '\t' {
		return r
	}
	if r == emptyBraille || unicode.In(r, unicode.Cc, unicode.Cf, unicode.Co, unicode.Cs, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point) {
		return -1
	}
	return r
}

// anyOf matches the words whole, the longest first.
func anyOf(words []string, before string) *regexp.Regexp {
	slices.SortFunc(words, func(a, b string) int { return len(b) - len(a) })
	words = slices.Compact(words)
	if len(words) == 0 {
		return nil
	}
	for i, w := range words {
		words[i] = regexp.QuoteMeta(w)
	}
	return regexp.MustCompile(`(?i)(^|[^\pL\pN])` + before + `(?:` + strings.Join(words, "|") + `)($|[^\pL\pN])`)
}

func newFilter(names, hosts []string) *filter {
	var words, domains []string
	host := func(h string) {
		h = strings.Trim(strings.ToLower(h), ".")
		if _, err := netip.ParseAddr(h); err == nil || !strings.Contains(h, ".") {
			return
		}
		// The domain and not only the host: its other names are as much of the house.
		if d, err := publicsuffix.EffectiveTLDPlusOne(h); err == nil {
			h = d
		}
		domains = append(domains, h)
	}
	name := func(n string) {
		n = strings.TrimSpace(visible(n))
		// An app's own name ("jellyfin" on its container) says nothing of the house,
		// and a search about it is useless without it.
		if len([]rune(n)) < 2 || catalog.Icons[strings.ToLower(n)] != "" {
			return
		}
		if _, err := netip.ParseAddr(n); err == nil {
			return
		}
		words = append(words, n)
	}
	for _, h := range hosts {
		if u, err := url.Parse(h); err == nil && u.Hostname() != "" {
			h = u.Hostname()
		}
		if strings.ContainsAny(h, "/ ") {
			continue
		}
		if !strings.Contains(h, ".") {
			name(h)
		}
		host(h)
	}
	for _, n := range names {
		name(n)
		if first, _, ok := strings.Cut(n, "."); ok && !strings.Contains(n, " ") {
			name(first)
			host(n)
		}
	}
	return &filter{names: anyOf(words, ""), domains: anyOf(domains, `(?:[\pL\pN_-]+\.)*`)}
}

func swap(re *regexp.Regexp, s, with string) string {
	if re == nil {
		return s
	}
	// Twice: the separator between two names in a row belongs to the first match.
	for range 2 {
		s = re.ReplaceAllString(s, "${1}"+with+"${2}")
	}
	return s
}

// hideV6 also finds the address between words: "ip:fe80::1:error". In
// "std::dead" there is none, because it would start in the middle of a word.
func hideV6(m string) string {
	const longest = 45
	edge := func(i int) bool { return i <= 0 || i >= len(m) || m[i] == ':' || m[i] == '.' }
	var out strings.Builder
	from := 0
	for i := 0; i < len(m); i++ {
		if i > 0 && !edge(i-1) {
			continue
		}
		for j := min(len(m), i+longest); j > i+2; j-- {
			if !edge(j) {
				continue
			}
			if ip, err := netip.ParseAddr(m[i:j]); err == nil && ip.Is6() && !ip.IsUnspecified() {
				out.WriteString(m[from:i] + hiddenAddress)
				from, i = j, j-1
				break
			}
		}
	}
	return out.String() + m[from:]
}

// hideV4 leaves alone a version such as 4.0.10.2544.
func hideV4(m string) string {
	for _, p := range strings.Split(m, ".") {
		if n, err := strconv.Atoi(p); err != nil || n > 255 {
			return m
		}
	}
	return hiddenAddress
}

func (f *filter) text(s string) string {
	s = redact.Text(visible(s))
	s = emailRE.ReplaceAllString(s, hiddenEmail)
	s = userRE.ReplaceAllString(s, "${1}"+hiddenUser)
	s = v6RE.ReplaceAllStringFunc(s, hideV6)
	s = macRE.ReplaceAllString(s, hiddenAddress)
	s = swap(otherMAC, s, hiddenAddress)
	s = v4RE.ReplaceAllStringFunc(s, hideV4)
	s = swap(f.domains, s, hiddenHost)
	s = localRE.ReplaceAllString(s, hiddenHost)
	return swap(f.names, s, hiddenMachine)
}

func printable(b []byte) bool {
	return len(b) >= 8 && !slices.ContainsFunc(b, func(c byte) bool { return (c < 0x20 || c > 0x7e) && c != '\n' && c != '\t' })
}

// encoded: the text carries another one inside, which the filter would not read.
func (f *filter) encoded(s string) bool {
	s = visible(s)
	for d, round := s, 0; pctRE.MatchString(d); round++ {
		if round == maxRounds {
			return true
		}
		d = pctRE.ReplaceAllStringFunc(d, func(p string) string { b, _ := hex.DecodeString(p[1:]); return string(b) })
		if f.text(d) != visible(d) {
			return true
		}
	}
	for _, m := range hexRE.FindAllString(s, -1) {
		if b, err := hex.DecodeString(m[:len(m)&^1]); err == nil && printable(b) {
			return true
		}
	}
	for _, m := range base64RE.FindAllString(s, -1) {
		for _, enc := range []*base64.Encoding{base64.RawStdEncoding, base64.RawURLEncoding} {
			if b, err := enc.DecodeString(m); err == nil && printable(b) {
				return true
			}
		}
	}
	return false
}

// withheld is why a call was not sent. The agent reads it.
type withheld struct{ why string }

func (e *withheld) Error() string { return "Nothing was sent: " + e.why }

// clean returns the arguments as they may leave the house, or why they may not.
func (f *filter) clean(d Definition, args map[string]any) (map[string]any, error) {
	props, _ := d.schema()["properties"].(map[string]any)
	out := map[string]any{}
	for k, v := range args {
		if _, ok := props[k]; !ok {
			return nil, &withheld{fmt.Sprintf("the tool has no argument “%s”", brief(k))}
		}
		c, err := f.value(k, v)
		if err != nil {
			return nil, err
		}
		out[k] = c
	}
	if b, err := json.Marshal(out); err != nil || len(b) > maxSent {
		return nil, &withheld{"it is too long. Ask something short, without pasting logs or files"}
	}
	return out, nil
}

func (f *filter) value(at string, v any) (any, error) {
	switch v := v.(type) {
	case string:
		if f.encoded(v) {
			return nil, &withheld{fmt.Sprintf("“%s” carries encoded text", brief(at))}
		}
		out := f.text(v)
		if out == visible(v) {
			return out, nil
		}
		left := 0
		for _, r := range hiddenRE.ReplaceAllString(out, "") {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				left++
			}
		}
		if left < 3 || !strings.ContainsAny(strings.TrimSpace(v), " \n") && strings.Contains(v, "://") {
			return nil, &withheld{fmt.Sprintf("“%s” says nothing once the names, addresses and secrets of this house are taken out. Ask about the software and the error, not about the machine", brief(at))}
		}
		return out, nil
	case float64:
		// A MAC or an address also fits in a number.
		if v > 1<<31 || v < -(1<<31) {
			return nil, &withheld{fmt.Sprintf("the number in “%s” is too big", brief(at))}
		}
		return v, nil
	case []any:
		out := make([]any, 0, len(v))
		for _, e := range v {
			c, err := f.value(at, e)
			if err != nil {
				return nil, err
			}
			out = append(out, c)
		}
		return out, nil
	case map[string]any:
		out := map[string]any{}
		for k, e := range v {
			if f.encoded(k) || f.text(k) != k {
				return nil, &withheld{fmt.Sprintf("“%s” has a name of this house as a key", brief(at))}
			}
			c, err := f.value(at, e)
			if err != nil {
				return nil, err
			}
			out[k] = c
		}
		return out, nil
	}
	return v, nil // true, false, null
}

func brief(s string) string {
	if r := []rune(visible(s)); len(r) > 60 {
		return string(r[:60]) + "…"
	}
	return visible(s)
}

// filter reads the names of the house on every call: a machine added a minute
// ago is as private as the others.
func (s *Service) filter(ctx context.Context) (*filter, error) {
	names, err := column(ctx, s.DB, `SELECT name FROM machines UNION SELECT hostname FROM machines
		UNION SELECT name FROM devices UNION SELECT mdns FROM devices UNION SELECT netbios FROM devices UNION SELECT dns FROM devices
		UNION SELECT name FROM proxmox_objects UNION SELECT substr(ref,6) FROM proxmox_objects WHERE ref LIKE 'node/%'`)
	if err != nil {
		return nil, err
	}
	hosts, err := column(ctx, s.DB, `SELECT url FROM services UNION SELECT url FROM discovered UNION SELECT check_url FROM discovered`)
	if err != nil {
		return nil, err
	}
	configs, err := column(ctx, s.DB, `SELECT config FROM monitors`)
	if err != nil {
		return nil, err
	}
	for _, c := range configs {
		var v map[string]any
		if json.Unmarshal([]byte(c), &v) != nil {
			return nil, errors.New("a monitor could not be read")
		}
		for _, k := range []string{"target", "dnsServer"} {
			if h, ok := v[k].(string); ok {
				if i := strings.LastIndex(h, ":"); i > 0 && !strings.Contains(h, "://") {
					h = h[:i]
				}
				hosts = append(hosts, h)
			}
		}
	}
	if s.PublicURL != nil {
		hosts = append(hosts, s.PublicURL())
	}
	return newFilter(names, hosts), nil
}

func column(ctx context.Context, db *sql.DB, q string) ([]string, error) {
	rows, err := db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		if v != "" {
			out = append(out, v)
		}
	}
	return out, rows.Err()
}
