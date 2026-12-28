package main

import (
	"bytes"
	"database/sql"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setup(t *testing.T, max int64) *app {
	t.Helper()
	a, err := newApp(t.TempDir(), "192.168.1.42", 8081, max)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.db.Close() })
	return a
}
func uploadRequest(t *testing.T, title, filename string, pdf []byte) *http.Request {
	t.Helper()
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	if err := w.WriteField("title", title); err != nil {
		t.Fatal(err)
	}
	f, err := w.CreateFormFile("pdf", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(pdf); err != nil {
		t.Fatal(err)
	}
	w.Close()
	r := httptest.NewRequest("POST", "/upload", &body)
	r.Header.Set("Content-Type", w.FormDataContentType())
	r.Header.Set("Origin", "http://example.com")
	return r
}
func TestUploadAndDownload(t *testing.T) {
	a := setup(t, 1024)
	pdf := []byte("%PDF-1.4\n1 0 obj<</Type/Catalog>>endobj\n%%EOF\n")
	w := httptest.NewRecorder()
	a.teacherHandler().ServeHTTP(w, uploadRequest(t, "Fractions", "notes.pdf", pdf))
	if w.Code != http.StatusSeeOther {
		t.Fatalf("upload: %d %s", w.Code, w.Body.String())
	}
	path := w.Header().Get("Location")
	id := strings.TrimPrefix(path, "/lesson/")
	if len(id) != 48 {
		t.Fatalf("share ID: %q", id)
	}
	for _, tc := range []struct {
		handler http.Handler
		path    string
		code    int
	}{{a.teacherHandler(), path, 200}, {a.studentHandler(), "/l/" + id, 200}, {a.studentHandler(), "/l/" + id + "/download", 200}, {a.studentHandler(), "/l/" + id + "/qr.png", 200}} {
		x := httptest.NewRecorder()
		tc.handler.ServeHTTP(x, httptest.NewRequest("GET", tc.path, nil))
		if x.Code != tc.code {
			t.Errorf("%s: %d %s", tc.path, x.Code, x.Body.String())
		}
		if strings.HasSuffix(tc.path, "/download") && !bytes.Equal(x.Body.Bytes(), pdf) {
			t.Error("download bytes differ")
		}
		if strings.HasSuffix(tc.path, "/qr.png") && !bytes.HasPrefix(x.Body.Bytes(), []byte("\x89PNG")) {
			t.Error("QR is not PNG")
		}
	}
	a.db.Close()
	reopened, err := newApp(a.dataDir, a.lanIP, a.studentPort, a.maxUpload)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.db.Close()
	x := httptest.NewRecorder()
	reopened.studentHandler().ServeHTTP(x, httptest.NewRequest("GET", "/l/"+id+"/download", nil))
	if x.Code != 200 {
		t.Fatalf("restart download: %d", x.Code)
	}
}
func TestInvalidAndOversized(t *testing.T) {
	a := setup(t, 64)
	for _, tc := range []struct {
		name string
		data []byte
		code int
	}{{"invalid", []byte("not a pdf"), 400}, {"oversized", append([]byte("%PDF-"), bytes.Repeat([]byte("a"), 100)...), 413}} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			a.teacherHandler().ServeHTTP(w, uploadRequest(t, "Test", "file.pdf", tc.data))
			if w.Code != tc.code {
				t.Fatalf("got %d: %s", w.Code, w.Body.String())
			}
		})
	}
}
func TestUnknownAndRouteSeparation(t *testing.T) {
	a := setup(t, 1024)
	for _, tc := range []struct {
		h      http.Handler
		path   string
		method string
	}{{a.studentHandler(), "/l/missing", "GET"}, {a.studentHandler(), "/l/missing/download", "GET"}, {a.teacherHandler(), "/l/missing", "GET"}, {a.studentHandler(), "/upload", "POST"}, {a.studentHandler(), "/lesson/missing", "GET"}} {
		t.Run(fmt.Sprint(tc.method, tc.path), func(t *testing.T) {
			w := httptest.NewRecorder()
			tc.h.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, io.NopCloser(strings.NewReader(""))))
			if w.Code != 404 {
				t.Fatalf("got %d", w.Code)
			}
		})
	}
}
func TestRejectLoopbackIP(t *testing.T) {
	for _, ip := range []string{"127.0.0.1", "0.0.0.0", "::1", "bad"} {
		if validateLANIP(ip) == nil {
			t.Errorf("accepted %s", ip)
		}
	}
}

func uploadedID(t *testing.T, a *app, title string) string {
	t.Helper()
	pdf := []byte("%PDF-1.4\n1 0 obj<</Type/Catalog>>endobj\n%%EOF\n")
	w := httptest.NewRecorder()
	a.teacherHandler().ServeHTTP(w, uploadRequest(t, title, "notes.pdf", pdf))
	if w.Code != http.StatusSeeOther {
		t.Fatalf("upload: %d %s", w.Code, w.Body.String())
	}
	return strings.TrimPrefix(w.Header().Get("Location"), "/lesson/")
}

func request(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if method == "POST" {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", "http://example.com")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestManageLessonAndRevoke(t *testing.T) {
	a := setup(t, 1024)
	id := uploadedID(t, a, "Original")
	teacher, student := a.teacherHandler(), a.studentHandler()
	if w := request(t, student, "POST", "/lesson/"+id+"/revoke", ""); w.Code != 404 {
		t.Fatalf("student reached management route: %d", w.Code)
	}
	if w := request(t, teacher, "POST", "/lesson/"+id+"/edit", "title=Fractions+Notes"); w.Code != 303 {
		t.Fatalf("edit: %d", w.Code)
	}
	w := request(t, student, "GET", "/l/"+id+"/download", "")
	if w.Code != 200 || !strings.Contains(w.Header().Get("Content-Disposition"), "Fractions Notes.pdf") {
		t.Fatalf("download filename: %d %q", w.Code, w.Header().Get("Content-Disposition"))
	}
	if w := request(t, teacher, "GET", "/?q=Fractions", ""); w.Code != 200 || !strings.Contains(w.Body.String(), "Fractions Notes") {
		t.Fatalf("search did not find lesson")
	}
	if w := request(t, teacher, "GET", "/?q=Missing", ""); w.Code != 200 || strings.Contains(w.Body.String(), "Fractions Notes") {
		t.Fatalf("search returned unrelated lesson")
	}
	if w := request(t, teacher, "POST", "/lesson/"+id+"/revoke", ""); w.Code != 303 {
		t.Fatalf("revoke: %d", w.Code)
	}
	for _, path := range []string{"/l/" + id, "/l/" + id + "/download", "/l/" + id + "/qr.png"} {
		if w := request(t, student, "GET", path, ""); w.Code != 404 {
			t.Errorf("revoked path %s: %d", path, w.Code)
		}
	}
	if w := request(t, teacher, "GET", "/lesson/"+id, ""); w.Code != 200 {
		t.Fatalf("teacher lost revoked lesson: %d", w.Code)
	}
	if w := request(t, teacher, "POST", "/lesson/"+id+"/revoke", ""); w.Code != 303 {
		t.Fatalf("restore: %d", w.Code)
	}
	if w := request(t, student, "GET", "/l/"+id, ""); w.Code != 200 {
		t.Fatalf("restored page: %d", w.Code)
	}
	l, err := a.getLesson(id)
	if err != nil {
		t.Fatal(err)
	}
	if w := request(t, teacher, "POST", "/lesson/"+id+"/delete", ""); w.Code != 303 {
		t.Fatalf("delete: %d", w.Code)
	}
	if w := request(t, student, "GET", "/l/"+id+"/download", ""); w.Code != 404 {
		t.Fatalf("deleted download: %d", w.Code)
	}
	if _, err := os.Stat(filepath.Join(a.dataDir, "pdfs", l.Filename)); !os.IsNotExist(err) {
		t.Fatalf("PDF still present: %v", err)
	}
}

func TestPDFValidation(t *testing.T) {
	a := setup(t, 1024)
	for _, tc := range []struct {
		name, filename string
		content        []byte
		want           int
	}{
		{"wrong extension", "notes.txt", []byte("%PDF-1.4\n%%EOF"), 400},
		{"missing EOF", "notes.pdf", []byte("%PDF-1.4\nnot complete"), 400},
		{"fake header", "notes.pdf", []byte("%PDF-x.y\n%%EOF"), 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			a.teacherHandler().ServeHTTP(w, uploadRequest(t, "Lesson", tc.filename, tc.content))
			if w.Code != tc.want {
				t.Fatalf("got %d: %s", w.Code, w.Body.String())
			}
		})
	}
}

func TestUpgradeOldDatabase(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "lessons.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE lessons (id TEXT PRIMARY KEY, title TEXT NOT NULL, filename TEXT NOT NULL, created TEXT NOT NULL)`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec("INSERT INTO lessons(id,title,filename,created) VALUES('old','Old lesson','old.pdf','2026-01-01')")
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	a, err := newApp(dir, "192.168.1.42", 8081, 1024)
	if err != nil {
		t.Fatal(err)
	}
	defer a.db.Close()
	l, err := a.getLesson("old")
	if err != nil || l.Title != "Old lesson" || l.Revoked {
		t.Fatalf("old lesson not migrated: %+v %v", l, err)
	}
}

func TestRejectCrossSiteTeacherMutation(t *testing.T) {
	a := setup(t, 1024)
	r := uploadRequest(t, "Cross site", "notes.pdf", []byte("%PDF-1.4\n%%EOF"))
	r.Header.Set("Origin", "https://attacker.example")
	w := httptest.NewRecorder()
	a.teacherHandler().ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatalf("cross-site upload accepted: %d", w.Code)
	}
}

func TestCombinedPublicHandler(t *testing.T) {
	a := setup(t, 4*1024*1024)
	a.publicHost = true
	h := a.combinedHandler()

	page := httptest.NewRecorder()
	h.ServeHTTP(page, httptest.NewRequest("GET", "https://lesson-relay.vercel.app/", nil))
	if page.Code != 200 || !strings.Contains(page.Body.String(), "Share lessons online") {
		t.Fatalf("public dashboard: %d %s", page.Code, page.Body.String())
	}

	pdf := []byte("%PDF-1.4\n1 0 obj<</Type/Catalog>>endobj\n%%EOF\n")
	upload := uploadRequest(t, "Fractions", "notes.pdf", pdf)
	upload.Header.Set("Origin", "https://lesson-relay.vercel.app")
	upload.Host = "lesson-relay.vercel.app"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, upload)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("public upload: %d %s", w.Code, w.Body.String())
	}
	id := strings.TrimPrefix(w.Header().Get("Location"), "/lesson/")
	share := httptest.NewRecorder()
	h.ServeHTTP(share, httptest.NewRequest("GET", "https://lesson-relay.vercel.app/lesson/"+id, nil))
	if share.Code != 200 || !strings.Contains(share.Body.String(), "https://lesson-relay.vercel.app/l/"+id) {
		t.Fatalf("public share page: %d %s", share.Code, share.Body.String())
	}
	student := httptest.NewRecorder()
	h.ServeHTTP(student, httptest.NewRequest("GET", "https://lesson-relay.vercel.app/l/"+id, nil))
	if student.Code != 200 {
		t.Fatalf("public student page: %d %s", student.Code, student.Body.String())
	}
}

func TestSearchTreatsWildcardsAsText(t *testing.T) {
	a := setup(t, 1024)
	uploadedID(t, a, "100% complete")
	uploadedID(t, a, "Ordinary lesson")
	w := request(t, a.teacherHandler(), "GET", "/?q=%25", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "100% complete") || strings.Contains(w.Body.String(), "Ordinary lesson") {
		t.Fatalf("literal percent search failed: %d %s", w.Code, w.Body.String())
	}
}
