// Package i18n is the translation table shared by the Go side and the page.
//
// frontend/lang/<code>.json maps keys to strings with {placeholders}; a key
// with a "count" placeholder also has a "<key>_plural" form for languages that
// need one. The page receives the whole active table at load time.
package i18n

import (
	"encoding/json"
	"io/fs"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Fallback is the language every other table falls back to.
const Fallback = "en"

// Available lists the languages the switcher offers, in display order.
var Available = []Language{{"en", "English"}, {"th", "ไทย"}}

// Language is one entry of the switcher.
type Language struct {
	Code  string
	Label string
}

var (
	mu       sync.RWMutex
	code     = Fallback
	active   map[string]string
	fallback map[string]string
	tables   = map[string]map[string]string{}
)

// Load reads <code>.json for every available language from fsys.
func Load(fsys fs.FS) error {
	mu.Lock()
	defer mu.Unlock()
	for _, lang := range Available {
		table := map[string]string{}
		raw, err := fs.ReadFile(fsys, lang.Code+".json")
		if err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &table); err != nil {
			return err
		}
		tables[lang.Code] = table
	}
	fallback = tables[Fallback]
	active = tables[code]
	return nil
}

// Supports reports whether code is one of the shipped languages.
func Supports(c string) bool {
	for _, lang := range Available {
		if lang.Code == c {
			return true
		}
	}
	return false
}

// Set switches the active language; an unknown code selects the fallback.
func Set(c string) {
	mu.Lock()
	defer mu.Unlock()
	if !Supports(c) {
		c = Fallback
	}
	code = c
	active = tables[c]
}

// Code is the active language.
func Code() string {
	mu.RLock()
	defer mu.RUnlock()
	return code
}

// Detect picks a language from the desktop session's locale variables.
func Detect() string {
	for _, name := range []string{"LC_ALL", "LC_MESSAGES", "LANG", "LANGUAGE"} {
		value := strings.ToLower(os.Getenv(name))
		if value == "" || value == "c" || value == "posix" {
			continue
		}
		c := value
		if i := strings.IndexAny(c, "_.@:-"); i >= 0 {
			c = c[:i]
		}
		if Supports(c) {
			return c
		}
	}
	return Fallback
}

// T translates key with {placeholder} substitution. A "count" placeholder that
// is not 1 picks "<key>_plural" from the same table the wording came from.
func T(key string, vars ...map[string]any) string {
	mu.RLock()
	own, fb := active, fallback
	mu.RUnlock()
	return translate(own, fb, key, vars...)
}

// TIn is T for a specific language, used by jobs queued in another language.
func TIn(lang, key string, vars ...map[string]any) string {
	mu.RLock()
	own, fb := tables[lang], fallback
	mu.RUnlock()
	if own == nil {
		own = fb
	}
	return translate(own, fb, key, vars...)
}

func translate(own, fb map[string]string, key string, vars ...map[string]any) string {
	text, isOwn := own[key]
	if !isOwn {
		var ok bool
		if text, ok = fb[key]; !ok {
			text = key
		}
	}
	var v map[string]any
	if len(vars) > 0 {
		v = vars[0]
	}
	if v == nil {
		return text
	}
	if count, ok := v["count"]; ok && toInt(count) != 1 {
		table := fb
		if isOwn {
			table = own
		}
		if plural, ok := table[key+"_plural"]; ok {
			text = plural
		}
	}
	for name, value := range v {
		text = strings.ReplaceAll(text, "{"+name+"}", toString(value))
	}
	return text
}

// All is the whole table for the active language, for the browser - with
// fallback plurals dropped for keys the language translates itself, so t() in
// the page makes the same choice T() does here.
func All() map[string]string {
	mu.RLock()
	defer mu.RUnlock()
	all := map[string]string{}
	for k, v := range fallback {
		all[k] = v
	}
	for k, v := range active {
		all[k] = v
	}
	if code != Fallback {
		for k := range active {
			if _, ok := active[k+"_plural"]; !ok {
				delete(all, k+"_plural")
			}
		}
	}
	return all
}

// Languages is the switcher table as the page expects it: {code: label}.
func Languages() map[string]string {
	out := map[string]string{}
	for _, lang := range Available {
		out[lang.Code] = lang.Label
	}
	return out
}

// Keys lists every key of the fallback table, sorted - used by tests.
func Keys() []string {
	mu.RLock()
	defer mu.RUnlock()
	keys := make([]string, 0, len(fallback))
	for k := range fallback {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func toInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case string:
		i, _ := strconv.Atoi(n)
		return i
	}
	return 0
}

func toString(v any) string {
	switch s := v.(type) {
	case string:
		return s
	case int:
		return strconv.Itoa(s)
	case int64:
		return strconv.FormatInt(s, 10)
	case float64:
		return strconv.FormatFloat(s, 'f', -1, 64)
	case error:
		return s.Error()
	}
	b, _ := json.Marshal(v)
	return string(b)
}
