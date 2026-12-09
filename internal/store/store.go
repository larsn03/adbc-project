// Package store reads the robo.db log database and turns it into the
// aggregates the dashboard needs. Everything is read-only: the tool never
// writes to the operator's log file.
package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	_ "modernc.org/sqlite"
)

// Store wraps the connection pool plus the level mapping and the template cache.
type Store struct {
	db       *sql.DB
	levels   LevelMap
	tmpl     *TemplateCache
	path     string
	readOnly bool
}

// Options for opening the database.
type Options struct {
	Path     string
	ReadOnly bool
	Levels   LevelMap
}

// Open connects to the SQLite file.
//
// robo.db is in WAL mode and its -wal sibling currently holds almost the whole
// table, so the driver must be allowed to read (and, in read-write mode,
// checkpoint) the sidecar files: always copy db + -wal + -shm together, or
// point the tool at the live directory.
func Open(o Options) (*Store, error) {
	if o.Path == "" {
		return nil, errors.New("store: no database path given")
	}
	abs, err := filepath.Abs(o.Path)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(abs); err != nil {
		return nil, fmt.Errorf("database %s: %w", abs, err)
	}
	levels := o.Levels
	if levels == nil {
		levels = DefaultLevelMap()
	}

	// A "file:" URI is deliberate: only in that form does SQLite honour mode=ro,
	// and url.URL takes care of escaping spaces in the path. The underscore
	// parameters are consumed by the modernc driver itself.
	// https://www.sqlite.org/uri.html
	opts := url.Values{}
	opts.Add("_pragma", "busy_timeout(5000)")
	opts.Add("_pragma", "query_only(1)")
	if o.ReadOnly {
		opts.Set("mode", "ro")
	}
	dsn := (&url.URL{Scheme: "file", Path: abs, RawQuery: opts.Encode()}).String()

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", abs, err)
	}
	// SQLite serialises writers anyway; a single connection keeps the WAL
	// reader snapshot consistent and avoids SQLITE_BUSY bursts.
	db.SetMaxOpenConns(1)

	s := &Store{db: db, levels: levels, tmpl: NewTemplateCache(), path: abs, readOnly: o.ReadOnly}
	if err := s.ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("open %s: %w", abs, err)
	}
	return s, nil
}

func (s *Store) ping() error {
	var n int
	return s.db.QueryRow(`select count(*) from logs`).Scan(&n)
}

// Close releases the connection pool.
func (s *Store) Close() error { return s.db.Close() }

// Path reports the database file in use.
func (s *Store) Path() string { return s.path }

// Levels returns the configured level mapping.
func (s *Store) Levels() LevelMap { return s.levels }

// ---------------------------------------------------------------------------
// types returned to the browser
// ---------------------------------------------------------------------------

// Count is a labelled quantity, used for level, component, device and
// categorical field breakdowns.
type Count struct {
	Key   string  `json:"key"`
	Name  string  `json:"name,omitempty"`
	Level *int    `json:"level,omitempty"`
	Count int64   `json:"count"`
	Share float64 `json:"share"`
	Extra string  `json:"extra,omitempty"`
}

// SessionStat summarises one logging session (one boot of the dog).
type SessionStat struct {
	SessionID    string           `json:"sessionId"`
	DeviceID     string           `json:"deviceId"`
	FromMs       int64            `json:"fromMs"`
	ToMs         int64            `json:"toMs"`
	DurationS    float64          `json:"durationS"`
	Total        int64            `json:"total"`
	ByLevel      map[string]int64 `json:"byLevel"`
	Errors       int64            `json:"errors"`
	ErrorRate    float64          `json:"errorRate"`
	TopError     string           `json:"topError,omitempty"`
	FirstMessage string           `json:"firstMessage,omitempty"`
}

// TemplateStat is the answer to "which log line occurs most often".
type TemplateStat struct {
	Key       string  `json:"key"`
	Template  string  `json:"template"`
	Level     int     `json:"level"`
	LevelName string  `json:"levelName"`
	Component string  `json:"component"`
	Count     int64   `json:"count"`
	Share     float64 `json:"share"`
	Variants  int     `json:"variants"`
	FirstMs   int64   `json:"firstMs"`
	LastMs    int64   `json:"lastMs"`
	Example   string  `json:"example"`
	Sessions  int     `json:"sessions"`
}

// TimelineBucket is one column of the stacked timeline chart.
type TimelineBucket struct {
	T      int64            `json:"t"`
	Total  int64            `json:"total"`
	Levels map[string]int64 `json:"levels"`
}

// Timeline is a bucketed event histogram.
type Timeline struct {
	BucketMs int64            `json:"bucketMs"`
	FromMs   int64            `json:"fromMs"`
	ToMs     int64            `json:"toMs"`
	Buckets  []TimelineBucket `json:"buckets"`
}

// Row is a single log record.
type Row struct {
	ID        int64  `json:"id"`
	DeviceID  string `json:"deviceId"`
	SessionID string `json:"sessionId"`
	WallMs    int64  `json:"wallMs"`
	MonoNs    int64  `json:"monoNs"`
	Level     int    `json:"level"`
	LevelName string `json:"levelName"`
	Component string `json:"component"`
	Message   string `json:"message"`
	Fields    string `json:"fields"`
	Pushed    bool   `json:"pushed"`
	Template  string `json:"template,omitempty"`
}

// Page wraps a filtered log listing.
type Page struct {
	Total  int   `json:"total"`
	Limit  int   `json:"limit"`
	Offset int   `json:"offset"`
	Rows   []Row `json:"rows"`
}

// Summary is the first thing the dashboard asks for.
type Summary struct {
	Path         string        `json:"path"`
	Total        int64         `json:"total"`
	FromMs       int64         `json:"fromMs"`
	ToMs         int64         `json:"toMs"`
	Devices      []Count       `json:"devices"`
	Levels       []Count       `json:"levels"`
	LevelOrder   []int         `json:"levelOrder"`
	Components   []Count       `json:"components"`
	Matrix       []Count       `json:"componentLevel"`
	Sessions     []SessionStat `json:"sessions"`
	Unpushed     int64         `json:"unpushed"`
	DistinctMsgs int           `json:"distinctMessages"`
	DistinctTmpl int           `json:"distinctTemplates"`
	Top          *TemplateStat `json:"topTemplate,omitempty"`
	TopError     *TemplateStat `json:"topError,omitempty"`
	Errors       int64         `json:"errors"`
	Warnings     int64         `json:"warnings"`
	ErrorRate    float64       `json:"errorRate"`
	EventsPerMin float64       `json:"eventsPerMin"`
}

// ---------------------------------------------------------------------------
// filtering
// ---------------------------------------------------------------------------

// Filter is the shared cross-filter used by every endpoint. The dashboard
// keeps exactly one copy of it and re-runs all queries when it changes.
type Filter struct {
	Levels     []int
	Components []string
	Sessions   []string
	Devices    []string
	Query      string
	FromMs     *int64
	ToMs       *int64
}

// ParseFilter reads URL query values.
//
//	level=3&level=2&component=Control,Main&session=abc&q=ball&from=...&to=...
func ParseFilter(q url.Values) Filter {
	var f Filter
	for _, v := range q["level"] {
		for _, p := range strings.Split(v, ",") {
			if p == "" {
				continue
			}
			if n, err := strconv.Atoi(strings.TrimSpace(p)); err == nil {
				f.Levels = append(f.Levels, n)
			}
		}
	}
	f.Components = splitList(q["component"])
	f.Sessions = splitList(q["session"])
	f.Devices = splitList(q["device"])
	f.Query = strings.TrimSpace(q.Get("q"))
	f.FromMs = parseIntPtr(q.Get("from"))
	f.ToMs = parseIntPtr(q.Get("to"))
	return f
}

func splitList(vals []string) []string {
	out := []string{} // never nil: JSON must be [] not null
	for _, v := range vals {
		for _, p := range strings.Split(v, ",") {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

func parseIntPtr(s string) *int64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return nil
	}
	return &n
}

// Where renders the filter as a SQL predicate plus arguments.
func (f Filter) Where() (string, []any) {
	var sb strings.Builder
	var args []any
	sb.WriteString(" WHERE 1=1")
	if len(f.Levels) > 0 {
		sb.WriteString(" AND level IN (" + placeholders(len(f.Levels)) + ")")
		for _, l := range f.Levels {
			args = append(args, l)
		}
	}
	for _, sel := range []struct {
		col  string
		list []string
	}{{"component", f.Components}, {"session_id", f.Sessions}, {"device_id", f.Devices}} {
		if len(sel.list) > 0 {
			sb.WriteString(" AND " + sel.col + " IN (" + placeholders(len(sel.list)) + ")")
			for _, v := range sel.list {
				args = append(args, v)
			}
		}
	}
	if f.Query != "" {
		// message LIKE, but also match on the structured fields payload.
		sb.WriteString(` AND (message LIKE ? ESCAPE '\' OR fields LIKE ? ESCAPE '\')`)
		like := "%" + escapeLike(f.Query) + "%"
		args = append(args, like, like)
	}
	if f.FromMs != nil {
		sb.WriteString(" AND wall_ms >= ?")
		args = append(args, *f.FromMs)
	}
	if f.ToMs != nil {
		sb.WriteString(" AND wall_ms <= ?")
		args = append(args, *f.ToMs)
	}
	return sb.String(), args
}

func placeholders(n int) string { return strings.TrimSuffix(strings.Repeat("?,", n), ",") }

func escapeLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return s
}

// ---------------------------------------------------------------------------
// queries
// ---------------------------------------------------------------------------

// Summary aggregates everything the KPI strip and the small charts need.
func (s *Store) Summary(f Filter) (*Summary, error) {
	where, args := f.Where()
	out := &Summary{Path: s.path, Levels: []Count{}, Components: []Count{}, Matrix: []Count{}, Sessions: []SessionStat{}, Devices: []Count{}}

	var total sql.NullInt64
	if err := s.db.QueryRow(`select count(*) from logs`+where, args...).Scan(&total); err != nil {
		return nil, err
	}
	out.Total = total.Int64

	var fromMs, toMs, unpushed, distinct, errs, warns sql.NullInt64
	if err := s.db.QueryRow(`select min(wall_ms), max(wall_ms),
			count(distinct message),
			sum(case when pushed = 0 then 1 else 0 end),
			sum(case when level >= 3 then 1 else 0 end),
			sum(case when level = 2 then 1 else 0 end)
		from logs`+where, args...).
		Scan(&fromMs, &toMs, &distinct, &unpushed, &errs, &warns); err != nil {
		return nil, err
	}
	out.FromMs, out.ToMs = fromMs.Int64, toMs.Int64
	out.DistinctMsgs = int(distinct.Int64)
	out.Errors, out.Warnings = errs.Int64, warns.Int64
	out.Unpushed = unpushed.Int64
	if out.Total > 0 {
		out.ErrorRate = float64(out.Errors) / float64(out.Total)
	}
	if span := float64(out.ToMs-out.FromMs) / 60000.0; span > 0 {
		out.EventsPerMin = float64(out.Total) / span
	}

	rows, err := s.db.Query(`select device_id, count(*) c from logs`+where+` group by device_id order by c desc`, args...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var k string
		var c int64
		if err := rows.Scan(&k, &c); err != nil {
			rows.Close()
			return nil, err
		}
		out.Devices = append(out.Devices, Count{Key: k, Count: c, Share: share(c, out.Total)})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// level breakdown
	var present []int
	rows, err = s.db.Query(`select level, count(*) c from logs`+where+` group by level order by c desc`, args...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var l int
		var c int64
		if err := rows.Scan(&l, &c); err != nil {
			rows.Close()
			return nil, err
		}
		present = append(present, l)
		out.Levels = append(out.Levels, Count{Key: strconv.Itoa(l), Name: s.levels.Name(l), Level: &l, Count: c, Share: share(c, out.Total)})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Return the levels in severity order so the chart legend and the colour
	// scale are stable no matter how the counts happen to sort.
	out.LevelOrder = s.levels.Order(present)
	rank := map[int]int{}
	for i, l := range out.LevelOrder {
		rank[l] = i
	}
	sort.SliceStable(out.Levels, func(i, j int) bool {
		li, lj := *out.Levels[i].Level, *out.Levels[j].Level
		if rank[li] != rank[lj] {
			return rank[li] < rank[lj]
		}
		return out.Levels[i].Count > out.Levels[j].Count
	})

	// component x level matrix (heatmap + stacked component bars)
	type compAgg struct {
		name   string
		total  int64
		levels map[string]int64
	}
	compRow := map[string]*compAgg{}
	rows, err = s.db.Query(`select component, level, count(*) c from logs`+where+` group by component, level`, args...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var comp string
		var l, c int64
		if err := rows.Scan(&comp, &l, &c); err != nil {
			rows.Close()
			return nil, err
		}
		ca, ok := compRow[comp]
		if !ok {
			ca = &compAgg{name: comp, levels: map[string]int64{}}
			compRow[comp] = ca
		}
		ca.total += c
		ca.levels[strconv.FormatInt(l, 10)] = c
		lv := int(l)
		out.Matrix = append(out.Matrix, Count{Key: comp, Name: s.levels.Name(lv), Level: &lv, Count: c, Share: share(c, out.Total)})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, ca := range compRow {
		b, _ := json.Marshal(ca.levels)
		out.Components = append(out.Components, Count{Key: ca.name, Count: ca.total, Share: share(ca.total, out.Total), Extra: string(b)})
	}
	sort.Slice(out.Components, func(i, j int) bool { return out.Components[i].Count > out.Components[j].Count })

	// sessions
	sessions, err := s.Sessions(f)
	if err != nil {
		return nil, err
	}
	out.Sessions = sessions

	// top messages overall and top error specifically
	tmpl, err := s.Templates(f, 200)
	if err != nil {
		return nil, err
	}
	if len(tmpl) > 0 {
		t := tmpl[0]
		out.Top = &t
		for _, t2 := range tmpl {
			if s.levels.Severity(t2.Level) >= 30 {
				e := t2
				out.TopError = &e
				break
			}
		}
	}
	out.DistinctTmpl = len(tmpl)
	return out, nil
}

// joinArgs concatenates without the aliasing surprises of chained append().
func joinArgs(groups ...[]any) []any {
	var n int
	for _, g := range groups {
		n += len(g)
	}
	out := make([]any, 0, n)
	for _, g := range groups {
		out = append(out, g...)
	}
	return out
}

func share(c, total int64) float64 {
	if total == 0 {
		return 0
	}
	return float64(c) / float64(total)
}

// Sessions returns one row per session_id, oldest first.
func (s *Store) Sessions(f Filter) ([]SessionStat, error) {
	where, args := f.Where()
	// level >= 3 counts as "error" here; the exact split is available in
	// ByLevel and is what the charts colour with.
	q := `select session_id,
			min(device_id), count(*) c, min(wall_ms), max(wall_ms),
			sum(case when level >= 3 then 1 else 0 end)
		from logs` + where + ` group by session_id order by min(wall_ms)`
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []SessionStat{} // never nil: the dashboard reads .length
	for rows.Next() {
		var st SessionStat
		var lvl sql.NullInt64
		if err := rows.Scan(&st.SessionID, &st.DeviceID, &st.Total, &st.FromMs, &st.ToMs, &lvl); err != nil {
			return nil, err
		}
		st.Errors = lvl.Int64
		st.DurationS = float64(st.ToMs-st.FromMs) / 1000.0
		if st.Total > 0 {
			st.ErrorRate = float64(st.Errors) / float64(st.Total)
		}
		st.ByLevel = map[string]int64{}
		out = append(out, st)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return out, nil
	}
	// The `where` clause already restricts the session set, so these follow-up
	// aggregations only need the plain filter arguments again.
	lrows, err := s.db.Query(`select session_id, level, count(*) c from logs`+
		where+` group by session_id, level`, args...)
	if err != nil {
		return nil, err
	}
	for lrows.Next() {
		var sid string
		var l, c int64
		if err := lrows.Scan(&sid, &l, &c); err != nil {
			lrows.Close()
			return nil, err
		}
		for i := range out {
			if out[i].SessionID == sid {
				out[i].ByLevel[strconv.FormatInt(l, 10)] = c
			}
		}
	}
	lrows.Close()
	if err := lrows.Err(); err != nil {
		return nil, err
	}

	// Worst (highest severity, then most frequent) message per session.
	top := map[string]struct {
		msg string
		lvl int
		c   int64
	}{}
	trows, err := s.db.Query(`select session_id, level, message, count(*) c
		from logs`+where+`
		group by session_id, level, message`, args...)
	if err != nil {
		return nil, err
	}
	for trows.Next() {
		var sid, msg string
		var l, c int64
		if err := trows.Scan(&sid, &l, &msg, &c); err != nil {
			trows.Close()
			return nil, err
		}
		if s.levels.Severity(int(l)) < 30 {
			continue
		}
		cur, ok := top[sid]
		if !ok || s.levels.Severity(int(l)) > s.levels.Severity(cur.lvl) ||
			(s.levels.Severity(int(l)) == s.levels.Severity(cur.lvl) && c > cur.c) {
			top[sid] = struct {
				msg string
				lvl int
				c   int64
			}{msg: firstLine(msg), lvl: int(l), c: c}
		}
	}
	trows.Close()
	if err := trows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		if t, ok := top[out[i].SessionID]; ok {
			out[i].TopError = t.msg
		}
	}

	// first message of each session, to give the row a human label
	frows, err := s.db.Query(`select session_id, component, message from logs`+
		where+` and id in (select min(id) from logs`+where+` group by session_id)`,
		joinArgs(args, args))
	if err == nil {
		for frows.Next() {
			var sid, comp, msg string
			if err := frows.Scan(&sid, &comp, &msg); err == nil {
				for i := range out {
					if out[i].SessionID == sid {
						out[i].FirstMessage = comp + ": " + firstLine(msg)
					}
				}
			}
		}
		frows.Close()
	}
	return out, nil
}

// Timeline buckets the filtered events by wall clock.
//
// bucket == 0 means "pick automatically so the chart gets ~120 columns".
func (s *Store) Timeline(f Filter, bucketMs int64) (*Timeline, error) {
	where, args := f.Where()
	var fromMs, toMs sql.NullInt64
	if err := s.db.QueryRow(`select min(wall_ms), max(wall_ms) from logs`+where, args...).Scan(&fromMs, &toMs); err != nil {
		return nil, err
	}
	out := &Timeline{FromMs: fromMs.Int64, ToMs: toMs.Int64}
	if !fromMs.Valid {
		return out, nil
	}
	if bucketMs <= 0 {
		bucketMs = AutoBucket(out.FromMs, out.ToMs, 120)
	}
	out.BucketMs = bucketMs

	rows, err := s.db.Query(`select (wall_ms / ?) * ? as b, level, count(*) c
		from logs`+where+` group by b, level order by b`,
		append([]any{bucketMs, bucketMs}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	seen := map[int64]*TimelineBucket{}
	var order []int64
	for rows.Next() {
		var b, l, c int64
		if err := rows.Scan(&b, &l, &c); err != nil {
			return nil, err
		}
		bk, ok := seen[b]
		if !ok {
			bk = &TimelineBucket{T: b, Levels: map[string]int64{}}
			seen[b] = bk
			order = append(order, b)
		}
		bk.Levels[strconv.FormatInt(l, 10)] += c
		bk.Total += c
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Fill empty buckets so the stacked bars keep a uniform width; skip the
	// fill for very long ranges where that would build millions of columns.
	const maxFill = 1500
	if n := (out.ToMs-out.FromMs)/bucketMs + 1; n <= maxFill && n >= 1 {
		for t := out.FromMs - (out.FromMs % bucketMs); t <= out.ToMs; t += bucketMs {
			if _, ok := seen[t]; !ok {
				seen[t] = &TimelineBucket{T: t, Levels: map[string]int64{}}
				order = append(order, t)
			}
		}
	}
	sort.Slice(order, func(i, j int) bool { return order[i] < order[j] })
	for _, t := range order {
		out.Buckets = append(out.Buckets, *seen[t])
	}
	return out, nil
}

// AutoBucket picks a bucket width from a ladder so that the range fits into
// about target columns.
func AutoBucket(fromMs, toMs int64, target int) int64 {
	if toMs <= fromMs {
		return 1000
	}
	if target < 1 {
		target = 120
	}
	span := toMs - fromMs
	want := span / int64(target)
	ladder := []int64{
		100, 250, 500, 1000, 2000, 5000, 10000, 15000, 30000,
		60_000, 120_000, 300_000, 600_000, 900_000, 1_800_000,
		3_600_000, 7_200_000, 10_800_000, 21_600_000, 43_200_000,
		86_400_000, 7 * 86_400_000, 30 * 86_400_000,
	}
	for _, b := range ladder {
		if b >= want {
			return b
		}
	}
	return ladder[len(ladder)-1]
}

// Templates groups the filtered events by normalised message text.
// This is what answers "which was the most common error".
func (s *Store) Templates(f Filter, limit int) ([]TemplateStat, error) {
	if limit <= 0 {
		limit = 20
	}
	where, args := f.Where()
	// Distinct (level, component, message) combinations are what we group on;
	// cap the fetch so a hostile filter cannot blow up memory.
	rows, err := s.db.Query(`select level, component, message, count(*) c,
			min(wall_ms), max(wall_ms), count(distinct session_id)
		from logs`+where+` group by level, component, message
		order by c desc limit 50000`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type agg struct {
		st   TemplateStat
		seen map[string]bool
		best int64
	}
	byKey := map[uint64]*agg{}
	var order []uint64
	var grand int64
	for rows.Next() {
		var l, c, first, last, sess int64
		var comp, msg string
		if err := rows.Scan(&l, &comp, &msg, &c, &first, &last, &sess); err != nil {
			return nil, err
		}
		grand += c
		tmpl := s.tmpl.Get(msg)
		key := TemplateKey(int(l), comp, tmpl)
		a, ok := byKey[key]
		if !ok {
			a = &agg{st: TemplateStat{
				Key:       strconv.FormatUint(key, 16),
				Template:  tmpl,
				Level:     int(l),
				LevelName: s.levels.Name(int(l)),
				Component: comp,
				FirstMs:   first,
				LastMs:    last,
			}, seen: map[string]bool{}}
			byKey[key] = a
			order = append(order, key)
		}
		a.st.Count += c
		a.st.Variants++
		if first < a.st.FirstMs {
			a.st.FirstMs = first
		}
		if last > a.st.LastMs {
			a.st.LastMs = last
		}
		a.seen[fmt.Sprint(sess)] = true
		// keep the most frequent concrete instance as the example
		if c > a.best {
			a.best = c
			a.st.Example = firstLine(msg)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := make([]TemplateStat, 0, len(order))
	for _, k := range order {
		a := byKey[k]
		a.st.Share = share(a.st.Count, grand)
		a.st.Sessions = len(a.seen)
		out = append(out, a.st)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Template < out[j].Template
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// Logs returns one page of the filtered log listing, newest first.
func (s *Store) Logs(f Filter, limit, offset int, asc bool) (*Page, error) {
	if limit <= 0 || limit > 2000 {
		limit = 200
	}
	if offset < 0 {
		offset = 0
	}
	where, args := f.Where()
	var total int
	if err := s.db.QueryRow(`select count(*) from logs`+where, args...).Scan(&total); err != nil {
		return nil, err
	}
	dir := "desc"
	if asc {
		dir = "asc"
	}
	rows, err := s.db.Query(`select id, device_id, session_id, wall_ms, mono_ns, level,
			component, message, fields, pushed
		from logs`+where+` order by wall_ms `+dir+`, id `+dir+` limit ? offset ?`,
		append(args, limit, offset)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	p := &Page{Total: total, Limit: limit, Offset: offset, Rows: []Row{}} // never nil
	for rows.Next() {
		var r Row
		var pushed int
		if err := rows.Scan(&r.ID, &r.DeviceID, &r.SessionID, &r.WallMs, &r.MonoNs, &r.Level,
			&r.Component, &r.Message, &r.Fields, &pushed); err != nil {
			return nil, err
		}
		r.Pushed = pushed != 0
		r.LevelName = s.levels.Name(r.Level)
		r.Template = s.tmpl.Get(r.Message)
		p.Rows = append(p.Rows, r)
	}
	return p, rows.Err()
}

// MetricPoint is one sample of a numeric field.
type MetricPoint struct {
	T       int64   `json:"t"`
	ID      int64   `json:"id"`
	Session string  `json:"session"`
	Value   float64 `json:"v"`
}

// PosPoint is a pose extracted from a "position x, y, z" field.
type PosPoint struct {
	T       int64   `json:"t"`
	Session string  `json:"session"`
	X       float64 `json:"x"`
	Y       float64 `json:"y"`
	Z       float64 `json:"z"`
}

// Distribution returns value histograms for numeric fields that only take a
// handful of integral values, i.e. things that are really codes or modes
// (errorCode, progress) rather than measurements (temperature).
func Distribution(series map[string][]MetricPoint) map[string][]Count {
	out := map[string][]Count{}
	for key, pts := range series {
		if len(pts) == 0 || len(pts) > 5000 {
			continue
		}
		hist := map[string]int64{}
		for _, p := range pts {
			if p.Value != math.Trunc(p.Value) || math.Abs(p.Value) > 1e9 {
				hist = nil
				break
			}
			hist[strconv.FormatInt(int64(p.Value), 10)]++
		}
		if len(hist) < 2 || len(hist) > 30 {
			continue
		}
		var total int64
		for _, c := range hist {
			total += c
		}
		list := make([]Count, 0, len(hist))
		for name, c := range hist {
			list = append(list, Count{Key: name, Count: c, Share: share(c, total)})
		}
		sort.Slice(list, func(i, j int) bool { return list[i].Count > list[j].Count })
		out[key] = list
	}
	return out
}

// Metrics exposes the numeric / categorical values hidden in the fields JSON
// blob (errorCode, temperature, mode, progress, position). It is derived
// generically so that new fields show up without a code change.
type Metrics struct {
	Numeric      map[string][]MetricPoint `json:"numeric"`
	Categorical  map[string][]Count       `json:"categorical"`
	Distribution map[string][]Count       `json:"distribution"`
	Position     []PosPoint               `json:"position"`
	Samples      int                      `json:"samples"`
}

// Metrics scans the filtered rows' fields payload.
func (s *Store) Metrics(f Filter, limit int) (*Metrics, error) {
	if limit <= 0 || limit > 50000 {
		limit = 20000
	}
	where, args := f.Where()
	rows, err := s.db.Query(`select id, session_id, wall_ms, fields from logs`+
		where+` and fields is not null and fields <> '{}' order by wall_ms limit ?`,
		append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	m := &Metrics{Numeric: map[string][]MetricPoint{}, Categorical: map[string][]Count{}, Position: []PosPoint{}}
	cat := map[string]map[string]int64{}
	for rows.Next() {
		var id, t int64
		var sid, raw string
		if err := rows.Scan(&id, &sid, &t, &raw); err != nil {
			return nil, err
		}
		var fields map[string]string
		if err := json.Unmarshal([]byte(raw), &fields); err != nil {
			continue
		}
		m.Samples++
		for k, v := range fields {
			v = strings.TrimSpace(v)
			if k == "position" {
				if p, ok := parseVec3(v); ok {
					m.Position = append(m.Position, PosPoint{T: t, Session: sid, X: p[0], Y: p[1], Z: p[2]})
				}
				continue
			}
			if f, err := strconv.ParseFloat(v, 64); err == nil {
				if math.IsNaN(f) || math.IsInf(f, 0) {
					continue
				}
				m.Numeric[k] = append(m.Numeric[k], MetricPoint{T: t, ID: id, Session: sid, Value: f})
				continue
			}
			if cat[k] == nil {
				cat[k] = map[string]int64{}
			}
			cat[k][v]++
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	m.Categorical = map[string][]Count{}
	for k, vals := range cat {
		var total int64
		for _, c := range vals {
			total += c
		}
		list := make([]Count, 0, len(vals))
		for name, c := range vals {
			list = append(list, Count{Key: name, Count: c, Share: share(c, total)})
		}
		sort.Slice(list, func(i, j int) bool { return list[i].Count > list[j].Count })
		m.Categorical[k] = list
	}
	m.Distribution = Distribution(m.Numeric)
	return m, nil
}

func parseVec3(v string) ([3]float64, bool) {
	parts := strings.Split(v, ",")
	if len(parts) < 2 {
		return [3]float64{}, false
	}
	var out [3]float64
	for i := 0; i < 3 && i < len(parts); i++ {
		f, err := strconv.ParseFloat(strings.TrimSpace(parts[i]), 64)
		if err != nil || math.IsNaN(f) {
			if i < 2 {
				return [3]float64{}, false
			}
			break
		}
		out[i] = f
	}
	return out, true
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	r := []rune(s)
	if len(r) > 300 {
		return string(r[:300]) + "…"
	}
	return s
}
