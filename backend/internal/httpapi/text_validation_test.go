package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"phoebe/internal/ai/fake"
	"phoebe/internal/apperr"
	"phoebe/internal/auth"
	"phoebe/internal/documents"
	"phoebe/internal/ids"
	"phoebe/internal/meetings"
	"phoebe/internal/testutil"
	"phoebe/internal/transcripts"
	"phoebe/internal/usage"
	"phoebe/internal/users"
)

// Indonesian, emoji (ZWJ sequence), newline, tab, RTL (Arabic, Hebrew), combining accent.
const legitText = "Rapat anggaran — sepakat ✅ 👩‍💻\nbaris dua\tkolom مرحبا שלום Café"

func newTextServer(t *testing.T) (*httptest.Server, *pgxpool.Pool) {
	t.Helper()
	pool := testutil.DB(t)
	cfg := testutil.Config(t)
	log := testutil.DiscardLogger()
	store := testutil.Storage(t)
	a := auth.NewService(pool, cfg, log, nil)
	ms := meetings.New(pool, cfg, store, log)
	us := usage.New(pool, cfg, log)
	srv := httptest.NewServer(New(Deps{Config: cfg, Log: log, DB: pool, Storage: store, Sessions: a, Auth: a,
		Users: users.New(pool, cfg, store, nil, log), Meetings: ms, FoldersTags: ms,
		Documents:   documents.New(pool, cfg, us, &fake.LLM{}, log),
		Transcripts: transcripts.New(pool, cfg, store, us, &fake.STT{}, log)}))
	t.Cleanup(srv.Close)
	return srv, pool
}

func js(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// wantInvalid asserts 422 with reason invalid at the field (validation_failed) or JSON
// pointer (invalid_content).
func wantInvalid(t *testing.T, label string, st int, body map[string]any, code apperr.Code, where string) {
	t.Helper()
	d, _ := body["error"].(map[string]any)["details"].(map[string]any)
	if st != 422 || errCode(body) != string(code) {
		t.Errorf("%s: %d %v", label, st, body)
		return
	}
	if code == apperr.InvalidContent {
		if d["path"] != where || d["reason"] != apperr.ReasonInvalid {
			t.Errorf("%s: %v", label, d)
		}
		return
	}
	fs, _ := d["fields"].([]any)
	if len(fs) != 1 || fs[0].(map[string]any)["field"] != where || fs[0].(map[string]any)["reason"] != apperr.ReasonInvalid {
		t.Errorf("%s: %v", label, d)
	}
}

const nul = "a\x00b"

func TestTextValidationMeetingsFoldersTags(t *testing.T) {
	srv, pool := newTextServer(t)
	u := testutil.CreateUser(t, pool, 0)

	st, body := call(t, srv, "POST", "/v1/meetings", u.Token, js(map[string]any{
		"title": legitText, "timezone": "Asia/Jakarta", "participants": []string{"Sari ✨ مرحبا", "Búdi"}}))
	m, _ := body["meeting"].(map[string]any)
	if st != 201 || m["title"] != legitText || js(m["participants"]) != js([]string{"Sari ✨ مرحبا", "Búdi"}) {
		t.Fatal(st, body)
	}
	id := m["id"].(string)

	for label, c := range map[string]struct {
		method, path string
		body         any
		field        string
	}{
		"create title":        {"POST", "/v1/meetings", map[string]any{"title": nul, "timezone": "UTC"}, "title"},
		"create participants": {"POST", "/v1/meetings", map[string]any{"timezone": "UTC", "participants": []string{"ok", nul}}, "participants"},
		"create timezone":     {"POST", "/v1/meetings", map[string]any{"timezone": "Asia/Jakarta\x00"}, "timezone"},
		"patch title":         {"PATCH", "/v1/meetings/" + id, map[string]any{"title": nul}, "title"},
		"patch participants":  {"PATCH", "/v1/meetings/" + id, map[string]any{"participants": []string{nul}}, "participants"},
		"patch timezone":      {"PATCH", "/v1/meetings/" + id, map[string]any{"timezone": "UTC\x00"}, "timezone"},
		"create folder":       {"POST", "/v1/folders", map[string]any{"name": nul}, "name"},
		"create tag":          {"POST", "/v1/tags", map[string]any{"name": nul}, "name"},
	} {
		st, body := call(t, srv, c.method, c.path, u.Token, js(c.body))
		wantInvalid(t, label, st, body, apperr.ValidationFailed, c.field)
	}

	st, body = call(t, srv, "POST", "/v1/folders", u.Token, js(map[string]any{"name": "Klien 🚀 مرحبا"}))
	if st != 201 || body["folder"].(map[string]any)["name"] != "Klien 🚀 مرحبا" {
		t.Fatal(st, body)
	}
	fid := body["folder"].(map[string]any)["id"].(string)
	st, body = call(t, srv, "PATCH", "/v1/folders/"+fid, u.Token, js(map[string]any{"name": nul}))
	wantInvalid(t, "rename folder", st, body, apperr.ValidationFailed, "name")
	_, body = call(t, srv, "POST", "/v1/tags", u.Token, js(map[string]any{"name": "Budget"}))
	tid := body["tag"].(map[string]any)["id"].(string)
	st, body = call(t, srv, "PATCH", "/v1/tags/"+tid, u.Token, js(map[string]any{"name": nul}))
	wantInvalid(t, "rename tag", st, body, apperr.ValidationFailed, "name")

	// Invalid UTF-8 inside a JSON string is replaced by the decoder (U+FFFD), so it never reaches Postgres.
	if st, body = call(t, srv, "POST", "/v1/meetings", u.Token, "{\"title\":\"a\xffb\",\"timezone\":\"UTC\"}"); st >= 500 {
		t.Fatal(st, body)
	}

	for _, q := range []string{"%00", "a%00b", "%FF", "a%C3%28b"} {
		st, body := call(t, srv, "GET", "/v1/meetings?q="+q, u.Token, "")
		wantInvalid(t, "q="+q, st, body, apperr.ValidationFailed, "q")
	}
	st, body = call(t, srv, "GET", "/v1/meetings?q="+url.QueryEscape("مرحبا"), u.Token, "")
	if items, _ := body["items"].([]any); st != 200 || len(items) != 1 || items[0].(map[string]any)["id"] != id {
		t.Fatal(st, body)
	}
}

func TestTextValidationUsers(t *testing.T) {
	srv, pool := newTextServer(t)
	u := testutil.CreateUser(t, pool, 0)
	st, body := call(t, srv, "PATCH", "/v1/me", u.Token, js(map[string]any{"display_name": nul}))
	wantInvalid(t, "display_name", st, body, apperr.ValidationFailed, "display_name")
	st, body = call(t, srv, "PATCH", "/v1/me", u.Token, js(map[string]any{"timezone": "Asia/Jakarta\x00"}))
	wantInvalid(t, "timezone", st, body, apperr.ValidationFailed, "timezone")
	st, body = call(t, srv, "PATCH", "/v1/me", u.Token, js(map[string]any{"display_name": "Sari ✨ مرحبا Café"}))
	if st != 200 || body["user"].(map[string]any)["display_name"] != "Sari ✨ مرحبا Café" {
		t.Fatal(st, body)
	}
}

func momWith(participant, point, pic string) map[string]any {
	item := func(id, text string) map[string]any {
		return map[string]any{"id": id, "text": text, "origin": "human", "edited": false, "sources": []any{}}
	}
	return map[string]any{
		"schema_version": 1, "language": "id",
		"meeting_info": map[string]any{"title": "Rapat", "started_at": nil, "timezone": "Asia/Jakarta",
			"participants": []string{participant}, "agenda": []any{}},
		"sections": []any{
			map[string]any{"id": "summary", "type": "summary", "heading": "Ringkasan", "style": "paragraph", "items": []any{item("it_1", legitText)}},
			map[string]any{"id": "discussion", "type": "discussion", "heading": "Pembahasan", "style": "bullet", "items": []any{
				map[string]any{"id": "it_2", "title": "Topik", "origin": "human", "edited": false, "sources": []any{},
					"points": []any{item("it_3", point)}}}},
			map[string]any{"id": "action_items", "type": "action_items", "heading": "Action items", "style": nil, "items": []any{
				map[string]any{"id": "it_4", "description": "Siapkan laporan", "pic": pic, "deadline": nil, "deadline_phrase": nil,
					"origin": "human", "edited": false, "sources": []any{}}}},
		},
	}
}

func TestTextValidationDocumentsAndTranscript(t *testing.T) {
	srv, pool := newTextServer(t)
	u := testutil.CreateUser(t, pool, 0)
	mid := seedTranscribedMeeting(t, pool, u.ID)
	base := "/v1/meetings/" + mid

	put := func(kind string, content any) (int, map[string]any) {
		return call(t, srv, "PUT", base+"/documents/"+kind, u.Token,
			js(map[string]any{"expected_revision": 0, "mutation_id": ids.New(), "content": content}))
	}
	for label, c := range map[string]struct {
		kind    string
		content any
		path    string
	}{
		"mom point":       {"mom", momWith("Sari", nul, "Budi"), "/sections/1/items/0/points/0/text"},
		"mom pic":         {"mom", momWith("Sari", "ok", nul), "/sections/2/items/0/pic"},
		"mom participant": {"mom", momWith(nul, "ok", "Budi"), "/meeting_info/participants/0"},
		"manual note": {"manual_notes", map[string]any{"schema_version": 1, "items": []any{
			map[string]any{"id": "n1", "text": nul, "at_ms": nil}}}, "/items/0/text"},
	} {
		st, body := put(c.kind, c.content)
		wantInvalid(t, label, st, body, apperr.InvalidContent, c.path)
	}
	st, body := put("mom", momWith("Sari ✨", legitText, "Búdi"))
	if st != 201 || !strings.Contains(js(body), js(legitText)) {
		t.Fatal(st, body)
	}

	corr := func(text string) (int, map[string]any) {
		return call(t, srv, "POST", base+"/transcript/revisions", u.Token, js(map[string]any{
			"expected_revision": 1, "mutation_id": ids.New(), "edits": []any{map[string]any{"segment_id": "s1", "text": text}}}))
	}
	st, body = corr(nul)
	wantInvalid(t, "transcript edit", st, body, apperr.InvalidContent, "/edits/0/text")
	st, body = corr(legitText)
	if st != 201 || body["revision"].(map[string]any)["segments"].([]any)[0].(map[string]any)["text"] != legitText {
		t.Fatal(st, body)
	}
}

func TestPgTextErrorBackstop(t *testing.T) {
	s, logs := newTestServer(t, true)
	route := func(sql string, arg any) Route {
		return Route{Method: "GET", Path: "/q", Public: true, Handle: func(_ http.ResponseWriter, r *http.Request) error {
			var out any
			if arg == nil {
				return s.DB.QueryRow(r.Context(), sql).Scan(&out)
			}
			return s.DB.QueryRow(r.Context(), sql, arg).Scan(&out)
		}}
	}
	for label, rt := range map[string]Route{
		"text NUL (22021)":      route(`SELECT $1::text`, "secret\x00value"),
		"text bad UTF-8":        route(`SELECT $1::text`, "secret\xffvalue"),
		"jsonb \\u0000 (22P05)": route(`SELECT $1::jsonb`, `{"a":"secret\u0000value"}`),
	} {
		rec := serve(s, rt, httptest.NewRequest("GET", "/q", nil))
		e := decodeErr(t, rec)
		if rec.Code != 422 || e.Code != apperr.ValidationFailed || !strings.Contains(rec.Body.String(), `"details":{"fields":[]}`) {
			t.Errorf("%s: %d %s", label, rec.Code, rec.Body)
		}
	}
	if !strings.Contains(logs.String(), "http.unvalidated_text") || strings.Contains(logs.String(), "secret") {
		t.Fatal(logs.String())
	}
	rec := serve(s, route(`SELECT 1/0`, nil), httptest.NewRequest("GET", "/q", nil))
	if rec.Code != 500 || decodeErr(t, rec).Code != apperr.Internal {
		t.Fatal("unrelated pg error must stay 500", rec.Code, rec.Body)
	}
}
