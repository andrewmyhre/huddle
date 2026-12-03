package server

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// TestSessionCursorRoundTrip: the cursor carries the last row's
// updated_at to the microsecond and its id, and decodes back to both.
func TestSessionCursorRoundTrip(t *testing.T) {
	t.Parallel()
	id := mustUUID(t, "0f0e0d0c-0b0a-4090-8080-706050403020")
	at := time.Date(2026, 11, 14, 9, 30, 0, 123456000, time.UTC)
	c := encodeSessionCursor(at, id)
	gotAt, gotID, err := decodeSessionCursor(c)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !gotAt.Equal(at) || gotID != id {
		t.Errorf("decoded (%v, %v), want (%v, %v)", gotAt, uuidString(gotID), at, uuidString(id))
	}
}

// TestSessionCursorRejects: anything this list did not write is an
// error, so a hand-made or truncated cursor is a 422, not a silent first page.
func TestSessionCursorRejects(t *testing.T) {
	t.Parallel()
	good := "2026-11-14T09:30:00Z|0f0e0d0c-0b0a-4090-8080-706050403020"
	for name, raw := range map[string]string{
		"not base64":   "!!!",
		"no separator": base64.RawURLEncoding.EncodeToString([]byte("2026-11-14T09:30:00Z")),
		"bad time":     base64.RawURLEncoding.EncodeToString([]byte("yesterday|0f0e0d0c-0b0a-4090-8080-706050403020")),
		"bad uuid":     base64.RawURLEncoding.EncodeToString([]byte("2026-11-14T09:30:00Z|not-a-uuid")),
		"empty uuid":   base64.RawURLEncoding.EncodeToString([]byte("2026-11-14T09:30:00Z|")),
	} {
		if _, _, err := decodeSessionCursor(raw); err == nil {
			t.Errorf("%s: decoded %q, want an error", name, raw)
		}
	}
	if _, _, err := decodeSessionCursor(base64.RawURLEncoding.EncodeToString([]byte(good))); err != nil {
		t.Errorf("control: a cursor it wrote failed to decode: %v", err)
	}
}

// seedSession puts a session straight into the fake store with
// the given id, status and updated_at, so a test controls the sort order.
func (rig *convAPIRig) seedSession(t *testing.T, id, status string, at time.Time) {
	t.Helper()
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	rig.db.convs[mustUUID(t, id)] = sqlc.Session{
		ID: mustUUID(t, id), ProjectID: mustUUID(t, rig.project), CreatedBy: "user:robin",
		Title: id, HarnessKind: "claude", ProviderID: mustUUID(t, rig.provider), ProviderName: "Claude",
		Model: "claude-test", Status: status, CreatedAt: pgtype.Timestamptz{Time: at, Valid: true},
		UpdatedAt: pgtype.Timestamptz{Time: at, Valid: true}, Generation: 1,
	}
}

// listPage fetches one page of the project's list, returning its rows' ids
// and the next cursor ("" when none).
func (rig *convAPIRig) listPage(t *testing.T, query url.Values) ([]string, string, *httptest.ResponseRecorder) {
	t.Helper()
	rec := rig.do(t, http.MethodGet, convPath(ConversationsPath, rig.project, "")+"?"+query.Encode(), "")
	if rec.Code != http.StatusOK {
		return nil, "", rec
	}
	var out ListConversationsOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, c := range out.Body.Sessions {
		ids = append(ids, c.ID)
	}
	next := ""
	if out.Body.NextCursor != nil {
		next = *out.Body.NextCursor
	}
	return ids, next, rec
}

// TestSessionListPagesByCursor: pages of two over five rows give every
// row once, newest first, and only the pages before the last carry a cursor.
// Two rows share an updated_at, so the id tie-break is what keeps them
// apart across the page boundary.
func TestSessionListPagesByCursor(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	base := time.Date(2026, 11, 14, 9, 0, 0, 0, time.UTC)
	ids := []string{
		"00000000-0000-4000-8000-000000000001",
		"00000000-0000-4000-8000-000000000002",
		"00000000-0000-4000-8000-000000000003",
		"00000000-0000-4000-8000-000000000004",
		"00000000-0000-4000-8000-000000000005",
	}
	// 4 and 5 tie at base+3h and the tie breaks on id, so 4 is listed first.
	rig.seedSession(t, ids[0], "idle", base)
	rig.seedSession(t, ids[1], "idle", base.Add(time.Hour))
	rig.seedSession(t, ids[2], "idle", base.Add(2*time.Hour))
	rig.seedSession(t, ids[3], "idle", base.Add(3*time.Hour))
	rig.seedSession(t, ids[4], "idle", base.Add(3*time.Hour))
	want := []string{ids[3], ids[4], ids[2], ids[1], ids[0]}

	var got []string
	cursor := ""
	for page := 0; page < 10; page++ {
		q := url.Values{"limit": {"2"}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		rows, next, rec := rig.listPage(t, q)
		if rec.Code != http.StatusOK {
			t.Fatalf("page %d = %d: %s", page, rec.Code, rec.Body)
		}
		if len(rows) > 2 {
			t.Fatalf("page %d has %d rows, want at most 2", page, len(rows))
		}
		got = append(got, rows...)
		if next == "" {
			break
		}
		cursor = next
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("paged rows = %v, want %v", got, want)
	}
}

// TestSessionListStatusFilter: status keeps only that stored status,
// before paging, so a page of failed rows is a page of failed rows; an
// unknown status is a 422 and never reaches the store.
func TestSessionListStatusFilter(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	base := time.Date(2026, 11, 14, 9, 0, 0, 0, time.UTC)
	seed := []struct{ id, status string }{
		{"10000000-0000-4000-8000-000000000001", "failed"},
		{"10000000-0000-4000-8000-000000000002", "idle"},
		{"10000000-0000-4000-8000-000000000003", "failed"},
		{"10000000-0000-4000-8000-000000000004", "running"},
		{"10000000-0000-4000-8000-000000000005", "failed"},
	}
	for i, s := range seed {
		rig.seedSession(t, s.id, s.status, base.Add(time.Duration(i)*time.Minute))
	}

	rows, next, rec := rig.listPage(t, url.Values{"status": {"failed"}, "limit": {"2"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("failed page = %d: %s", rec.Code, rec.Body)
	}
	if fmt.Sprint(rows) != fmt.Sprint([]string{seed[4].id, seed[2].id}) || next == "" {
		t.Errorf("first failed page = %v (cursor %q), want the two newest failed rows and a cursor", rows, next)
	}
	rows, next, _ = rig.listPage(t, url.Values{"status": {"failed"}, "limit": {"2"}, "cursor": {next}})
	if fmt.Sprint(rows) != fmt.Sprint([]string{seed[0].id}) || next != "" {
		t.Errorf("second failed page = %v (cursor %q), want the last failed row and no cursor", rows, next)
	}

	all, _, _ := rig.listPage(t, url.Values{"limit": {"50"}})
	if len(all) != len(seed) {
		t.Errorf("no status listed %d rows, want %d", len(all), len(seed))
	}
	if _, _, rec := rig.listPage(t, url.Values{"status": {"bogus"}}); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("unknown status = %d, want 422", rec.Code)
	}
}

// TestSessionListCursorBoundary: a cursor is the boundary of its page,
// not a position. Rows already served do not come back when a later row is
// updated, and a garbage cursor is a 422.
func TestSessionListCursorBoundary(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	base := time.Date(2026, 11, 14, 9, 0, 0, 0, time.UTC)
	a := "20000000-0000-4000-8000-00000000000a"
	b := "20000000-0000-4000-8000-00000000000b"
	c := "20000000-0000-4000-8000-00000000000c"
	rig.seedSession(t, a, "idle", base.Add(2*time.Hour))
	rig.seedSession(t, b, "idle", base.Add(time.Hour))
	rig.seedSession(t, c, "idle", base)

	first, next, _ := rig.listPage(t, url.Values{"limit": {"1"}})
	if fmt.Sprint(first) != fmt.Sprint([]string{a}) || next == "" {
		t.Fatalf("first page = %v (cursor %q), want a", first, next)
	}
	// a is updated after it was served: it moves to the front, but it has
	// been served and must not come back on the next page. Offset paging
	// would repeat it here.
	rig.seedSession(t, a, "running", base.Add(5*time.Hour))
	second, next, _ := rig.listPage(t, url.Values{"limit": {"1"}, "cursor": {next}})
	if fmt.Sprint(second) != fmt.Sprint([]string{b}) || next == "" {
		t.Errorf("second page = %v (cursor %q), want b", second, next)
	}
	third, next, _ := rig.listPage(t, url.Values{"limit": {"1"}, "cursor": {next}})
	if fmt.Sprint(third) != fmt.Sprint([]string{c}) || next != "" {
		t.Errorf("third page = %v (cursor %q), want c and no cursor", third, next)
	}

	if _, _, rec := rig.listPage(t, url.Values{"cursor": {"not-a-cursor"}}); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("garbage cursor = %d, want 422", rec.Code)
	}
	// offset and cursor together are refused, so a client cannot mix the two
	// walks; offset on its own still pages.
	live := encodeSessionCursor(base.Add(time.Hour), mustUUID(t, b))
	if _, _, rec := rig.listPage(t, url.Values{"cursor": {live}, "offset": {"1"}}); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("offset with cursor = %d, want 422", rec.Code)
	}
	if rows, _, rec := rig.listPage(t, url.Values{"offset": {"1"}, "limit": {"1"}}); rec.Code != http.StatusOK || fmt.Sprint(rows) != fmt.Sprint([]string{b}) {
		t.Errorf("offset alone = %d %v, want 200 and b", rec.Code, rows)
	}
}
