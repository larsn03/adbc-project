package store

import (
	"path/filepath"
	"strings"
	"testing"
)

// testDB is the sample shipped with the project; -db can point anywhere, but
// the tests need the fixture so they stay runnable on CI.
func testDB(t *testing.T) *Store {
	t.Helper()
	st, err := Open(Options{Path: filepath.Join("..", "..", "assets", "robo.db"), ReadOnly: true})
	if err != nil {
		t.Skipf("sample database not available: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestTemplateNormalization(t *testing.T) {
	cases := []struct{ in, want string }{
		{
			"following: distance 0.6m, clothes 0.86 | people in view 1, faces known 0",
			"following: distance {n}m, clothes {n} | people in view {n}, faces known {n}",
		},
		{
			"following: distance 0.4m, clothes 0.93 | people in view 1, faces known 0",
			"following: distance {n}m, clothes {n} | people in view {n}, faces known {n}",
		},
		{
			"status: position -0.00916787, 0.0057932, 0.058498, temperature 79, mode PASSIVE, progress 0, errorCode 1001",
			"status: position {n}, {n}, {n}, temperature {n}, mode PASSIVE, progress {n}, errorCode {n}",
		},
		{
			"face detection failed: OpenCV(4.10.0) ./modules/dnn/src/net_impl.cpp:279: error: (-204:Requested object was not found) Layer with requested id=-1 not found in function 'getLayerData'",
			`face detection failed: OpenCV({n}) {path}:{n}: error: ({n}:Requested object was not found) Layer with requested id={n} not found in function "{str}"`,
		},
		{"error in standup", "error in standup"},
		{"lost for 8s, expected at 0.7m, -nan deg", "lost for {n}s, expected at {n}m, {n} deg"},
		{"session c27a945e676f484e at 07:41:20", "session {id} at {time}"},
	}
	for _, c := range cases {
		if got := Template(c.in); got != c.want {
			t.Errorf("Template(%q)\n got %q\nwant %q", c.in, got, c.want)
		}
	}
}

func TestLevelMap(t *testing.T) {
	m := DefaultLevelMap()
	if got := m.Name(3); got != "error" {
		t.Errorf("Name(3) = %q", got)
	}
	if got := m.Name(42); got != "level-42" {
		t.Errorf("unknown level should keep a label, got %q", got)
	}
	if m.Severity(1) >= m.Severity(3) {
		t.Error("info must sort below error")
	}
	custom, err := ParseLevelMap(`{"0":"trace","7":"oops"}`)
	if err != nil || custom.Name(7) != "oops" {
		t.Errorf("ParseLevelMap override failed: %v %v", err, custom)
	}
	if _, err := ParseLevelMap(`not json`); err == nil {
		t.Error("expected error for malformed mapping")
	}
}

func TestSummaryOnSample(t *testing.T) {
	st := testDB(t)
	sum, err := st.Summary(Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Total != 678 {
		t.Errorf("Total = %d, want 678", sum.Total)
	}
	if sum.TopError == nil || sum.TopError.Count != 485 {
		t.Errorf("most common error = %+v, want 485 hits", sum.TopError)
	}
	if sum.TopError != nil && sum.TopError.Count*100/sum.Total != 71 {
		t.Errorf("share of the dominant error looks wrong: %.3f", sum.TopError.Share)
	}
	if len(sum.Sessions) != 5 {
		t.Errorf("Sessions = %d, want 5", len(sum.Sessions))
	}
	// levels must come back in severity order, not by count
	if len(sum.Levels) != 3 || sum.Levels[0].Name != "info" {
		t.Errorf("Levels not severity ordered: %+v", sum.Levels)
	}
}

func TestTemplatesGroupVariants(t *testing.T) {
	st := testDB(t)
	tmpl, err := st.Templates(Filter{Levels: []int{1}}, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(tmpl) == 0 {
		t.Fatal("no templates")
	}
	// "following: distance X, clothes Y ..." exists in ~33 raw variants; the
	// point of the feature is that they collapse into one row.
	var found *TemplateStat
	for i := range tmpl {
		if strings.HasPrefix(tmpl[i].Template, "following: distance") {
			found = &tmpl[i]
		}
	}
	if found == nil {
		t.Fatalf("the 'following: distance …' family did not collapse into one template (%d rows)", len(tmpl))
	}
	if found.Variants < 5 {
		t.Errorf("Variants = %d, expected many raw messages to merge", found.Variants)
	}
	if found.Count < 20 {
		t.Errorf("merged count = %d, expected the variants to add up", found.Count)
	}
}

func TestTimelineAutoBucket(t *testing.T) {
	st := testDB(t)
	tl, err := st.Timeline(Filter{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(tl.Buckets) == 0 {
		t.Fatal("no buckets")
	}
	if len(tl.Buckets) > 1500 {
		t.Errorf("auto bucketing produced %d columns", len(tl.Buckets))
	}
	var total int64
	for _, b := range tl.Buckets {
		total += b.Total
	}
	if total != 678 {
		t.Errorf("timeline accounts for %d events, want 678", total)
	}
}

func TestFiltersReduceTheResult(t *testing.T) {
	st := testDB(t)
	all, err := st.Logs(Filter{}, 10, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	errs, err := st.Logs(Filter{Levels: []int{3}}, 10, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if errs.Total >= all.Total || errs.Total == 0 {
		t.Errorf("level filter useless: %d vs %d", errs.Total, all.Total)
	}
	for _, r := range errs.Rows {
		if r.Level != 3 || r.LevelName != "error" {
			t.Errorf("filter leaked %d/%s", r.Level, r.LevelName)
		}
	}
	search, err := st.Logs(Filter{Query: "ball%"}, 100, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	// The LIKE wildcard has to be escaped: "ball%" must look for a literal
	// percent sign, which does not occur in the sample data.
	if search.Total != 0 {
		t.Errorf("LIKE escaping broken: 'ball%%' matched %d rows", search.Total)
	}
	text, err := st.Logs(Filter{Query: "ball"}, 1000, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if text.Total == 0 {
		t.Error("text search found nothing for 'ball'")
	}
}

func TestMetricsExtractsFields(t *testing.T) {
	st := testDB(t)
	m, err := st.Metrics(Filter{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Numeric["temperature"]; !ok {
		t.Error("temperature series missing from fields payload")
	}
	if _, ok := m.Categorical["mode"]; !ok {
		t.Error("mode breakdown missing")
	}
	if _, ok := m.Distribution["errorCode"]; !ok {
		t.Error("errorCode histogram missing (integral field should get a distribution)")
	}
	if len(m.Position) == 0 {
		t.Error("position trace missing")
	}
}

func TestAutoBucketLadder(t *testing.T) {
	if got := AutoBucket(0, 60_000, 120); got != 500 {
		t.Errorf("1 minute at 120 columns = %d ms", got)
	}
	// one day into ~120 columns: 15 min gives 96 columns, which beats the
	// 720 s the naive division asks for because 720 s is not on the ladder.
	if got := AutoBucket(0, 24*3600_000, 120); got != 900_000 {
		t.Errorf("1 day at 120 columns = %d ms", got)
	}
	if got := AutoBucket(0, 0, 120); got <= 0 {
		t.Errorf("degenerate range must still yield a bucket, got %d", got)
	}
}
