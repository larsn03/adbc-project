package store

import (
	"hash/fnv"
	"regexp"
	"strings"
	"sync"
)

// Message templates.
//
// "following: distance 0.6m, clothes 0.86 | people in view 1, ..." and
// "following: distance 0.4m, clothes 0.93 | people in view 1, ..." are the
// same log statement. Grouping on the raw message text therefore reports 60
// different "most common errors" where there is really one. Template() masks
// the volatile parts so that counting is meaningful.
//
// The same normalisation should ideally happen at ingest time (store
// template_hash + template next to message); doing it on read keeps the tool
// usable on a database that was produced by somebody else's logger.

var (
	reUUID   = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	reHexID  = regexp.MustCompile(`\b[0-9a-f]{12,}\b`)
	reQuoted = regexp.MustCompile(`"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'`)
	reClock  = regexp.MustCompile(`\b\d{1,2}:\d{2}(?::\d{2})?(?:\.\d+)?\b`)
	reNaN    = regexp.MustCompile(`(?i)[-+]?\b(?:nan|inf|infinity)\b`)
	// One number must become exactly one placeholder, including dotted
	// versions such as 4.10.0, signs, exponents and a bare ".5".
	reFloat = regexp.MustCompile(`[-+]?(?:\d+(?:\.\d+)*|\.\d+)(?:[eE][-+]?\d+)?`)
	rePath  = regexp.MustCompile(`(?:[\w.-]+/)+[\w.-]+`)
	reWS    = regexp.MustCompile(`\s+`)

	truncRunes = 220
)

// Template returns the normalised, groupable form of a log message.
// It is deterministic and cheap; results are cached by TemplateCache.
func Template(msg string) string {
	s := msg
	// ids first, while they are still intact: replacing numbers before hex ids
	// would turn "c27a945e676f484e" into "c{n}a{n}f{n}e".
	s = reUUID.ReplaceAllString(s, "{uuid}")
	s = reHexID.ReplaceAllString(s, "{id}")
	s = reQuoted.ReplaceAllString(s, `"{str}"`)
	s = rePath.ReplaceAllString(s, "{path}")
	s = reClock.ReplaceAllString(s, "{time}")
	s = reNaN.ReplaceAllString(s, "{n}")
	s = reFloat.ReplaceAllString(s, "{n}")
	s = reWS.ReplaceAllString(s, " ")
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > truncRunes {
		s = string(r[:truncRunes]) + "…"
	}
	return s
}

// TemplateKey is a stable 64 bit hash of (level, component, template) used for
// grouping without shipping long strings around.
func TemplateKey(level int, component, template string) uint64 {
	h := fnv.New64a()
	h.Write([]byte{byte(level >> 8), byte(level), '|'})
	h.Write([]byte(component))
	h.Write([]byte{'|'})
	h.Write([]byte(template))
	return h.Sum64()
}

// TemplateCache memoises Template() per raw message. Log stores repeat the
// same handful of messages millions of times, so this turns the grouping pass
// into essentially a map lookup.
type TemplateCache struct {
	mu sync.RWMutex
	m  map[string]string
}

func NewTemplateCache() *TemplateCache { return &TemplateCache{m: map[string]string{}} }

func (c *TemplateCache) Get(msg string) string {
	c.mu.RLock()
	t, ok := c.m[msg]
	c.mu.RUnlock()
	if ok {
		return t
	}
	t = Template(msg)
	c.mu.Lock()
	c.m[msg] = t
	c.mu.Unlock()
	return t
}
