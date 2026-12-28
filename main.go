package main

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"embed"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"html/template"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	qrcode "github.com/skip2/go-qrcode"
	_ "modernc.org/sqlite"
)

//go:embed templates/*.html static/*
var assets embed.FS

var pages = template.Must(template.ParseFS(assets, "templates/*.html"))

type lesson struct {
	ID, Title, Filename, Created string
	SizeBytes                    int64
	Revoked                      bool
}

type app struct {
	db          *sql.DB
	dataDir     string
	lanIP       string
	studentPort int
	maxUpload   int64
	// publicHost is set in serverless deployments (e.g. Vercel), where there
	// is no LAN address: share URLs are built from the request host instead.
	publicHost bool
}

func main() {
	teacherPort := flag.Int("teacher-port", 8080, "localhost teacher port")
	studentPort := flag.Int("student-port", 8081, "LAN student port")
	dataDir := flag.String("data-dir", "./data", "local data directory")
	lanIP := flag.String("lan-ip", "", "reachable LAN IPv4 address override")
	maxMB := flag.Int64("max-mb", 25, "maximum PDF size in MiB")
	flag.Parse()
	if *teacherPort < 1 || *teacherPort > 65535 || *studentPort < 1 || *studentPort > 65535 || *maxMB < 1 || *maxMB > 1024 {
		log.Fatal("invalid port or upload size")
	}
	// Serverless mode (Vercel Go preset sets PORT and runs this binary):
	// one server on $PORT serves teacher and student routes, data lives in
	// /tmp because the deployment filesystem is read-only, and share URLs
	// use the request host instead of a LAN IP. Note /tmp is ephemeral —
	// lessons may disappear when the instance is recycled. Uploads are
	// capped at 4 MiB by default because Vercel Functions reject larger
	// request bodies; override with LESSONRELAY_MAX_MB.
	if portEnv := os.Getenv("PORT"); portEnv != "" {
		port, err := strconv.Atoi(portEnv)
		if err != nil || port < 1 || port > 65535 {
			log.Fatalf("invalid PORT %q", portEnv)
		}
		dataDir := os.Getenv("LESSONRELAY_DATA_DIR")
		if dataDir == "" {
			dataDir = "/tmp/lessonrelay-data"
		}
		maxMBValue := int64(4)
		if v := os.Getenv("LESSONRELAY_MAX_MB"); v != "" {
			if parsed, err := strconv.ParseInt(v, 10, 64); err == nil && parsed >= 1 && parsed <= 1024 {
				maxMBValue = parsed
			}
		}
		a, err := newApp(dataDir, "", 0, maxMBValue*1024*1024)
		if err != nil {
			log.Fatal(err)
		}
		a.publicHost = true
		server := &http.Server{Addr: ":" + portEnv, Handler: a.combinedHandler(), ReadHeaderTimeout: 10 * time.Second}
		log.Printf("LessonRelay (serverless): listening on port %d, data dir %s", port, dataDir)
		log.Fatal(server.ListenAndServe())
	}
	ip := *lanIP
	if ip == "" {
		var err error
		ip, err = detectLANIP()
		if err != nil {
			log.Fatalf("LAN IP: %v; set -lan-ip", err)
		}
	}
	if err := validateLANIP(ip); err != nil {
		log.Fatal(err)
	}
	a, err := newApp(*dataDir, ip, *studentPort, *maxMB*1024*1024)
	if err != nil {
		log.Fatal(err)
	}
	defer a.db.Close()
	teacher := &http.Server{Addr: net.JoinHostPort("127.0.0.1", strconv.Itoa(*teacherPort)), Handler: a.teacherHandler(), ReadHeaderTimeout: 10 * time.Second}
	student := &http.Server{Addr: net.JoinHostPort("0.0.0.0", strconv.Itoa(*studentPort)), Handler: a.studentHandler(), ReadHeaderTimeout: 10 * time.Second}
	errorsCh := make(chan error, 2)
	go func() { errorsCh <- teacher.ListenAndServe() }()
	go func() { errorsCh <- student.ListenAndServe() }()
	log.Printf("Teacher: http://localhost:%d/", *teacherPort)
	log.Printf("Student share address: http://%s:%d/", ip, *studentPort)
	log.Fatal(<-errorsCh)
}

func newApp(dir, ip string, port int, max int64) (*app, error) {
	if err := os.MkdirAll(filepath.Join(dir, "pdfs"), 0700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "lessons.db"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err = db.Exec(`CREATE TABLE IF NOT EXISTS lessons (
		id TEXT PRIMARY KEY, title TEXT NOT NULL, filename TEXT NOT NULL,
		created TEXT NOT NULL, size_bytes INTEGER NOT NULL DEFAULT 0,
		revoked INTEGER NOT NULL DEFAULT 0
	)`); err != nil {
		db.Close()
		return nil, err
	}
	// Keep lessons created by v0.1 available after upgrading.
	for _, column := range []struct{ name, definition string }{
		{"size_bytes", "INTEGER NOT NULL DEFAULT 0"},
		{"revoked", "INTEGER NOT NULL DEFAULT 0"},
	} {
		if err := addColumnIfMissing(db, column.name, column.definition); err != nil {
			db.Close()
			return nil, err
		}
	}
	return &app{db: db, dataDir: dir, lanIP: ip, studentPort: port, maxUpload: max}, nil
}

func addColumnIfMissing(db *sql.DB, name, definition string) error {
	rows, err := db.Query("PRAGMA table_info(lessons)")
	if err != nil {
		return err
	}
	found := false
	for rows.Next() {
		var cid, notnull, pk int
		var columnName, kind string
		var defaultValue sql.NullString
		if err := rows.Scan(&cid, &columnName, &kind, &notnull, &defaultValue, &pk); err != nil {
			rows.Close()
			return err
		}
		if columnName == name {
			found = true
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if found {
		return nil
	}
	_, err = db.Exec("ALTER TABLE lessons ADD COLUMN " + name + " " + definition)
	return err
}

func validateLANIP(s string) error {
	ip := net.ParseIP(s)
	if ip == nil || ip.To4() == nil || ip.IsLoopback() || ip.IsUnspecified() || ip.IsMulticast() {
		return fmt.Errorf("LAN IP must be a reachable, non-loopback IPv4 address: %q", s)
	}
	return nil
}

func detectLANIP() (string, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return "", err
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := iface.Addrs()
		for _, addr := range addrs {
			var ip net.IP
			switch x := addr.(type) {
			case *net.IPNet:
				ip = x.IP
			case *net.IPAddr:
				ip = x.IP
			}
			if ip != nil && ip.To4() != nil && !ip.IsLinkLocalUnicast() && !ip.IsLoopback() {
				return ip.String(), nil
			}
		}
	}
	return "", errors.New("no active LAN IPv4 address found")
}

func (a *app) shareURL(r *http.Request, id string) string {
	if a.publicHost && r != nil && r.Host != "" {
		scheme := "https"
		if proto := r.Header.Get("X-Forwarded-Proto"); proto != "" {
			scheme = proto
		} else if r.TLS == nil {
			scheme = "http"
		}
		return scheme + "://" + r.Host + "/l/" + url.PathEscape(id)
	}
	return "http://" + net.JoinHostPort(a.lanIP, strconv.Itoa(a.studentPort)) + "/l/" + url.PathEscape(id)
}

func (a *app) teacherHandler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /{$}", a.dashboard)
	m.HandleFunc("POST /upload", a.upload)
	m.HandleFunc("GET /lesson/{id}", a.teacherLesson)
	m.HandleFunc("POST /lesson/{id}/edit", a.editLesson)
	m.HandleFunc("POST /lesson/{id}/revoke", a.revokeLesson)
	m.HandleFunc("POST /lesson/{id}/delete", a.deleteLesson)
	m.Handle("GET /static/", http.FileServer(http.FS(assets)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			origin := r.Header.Get("Origin")
			if origin == "" {
				origin = r.Header.Get("Referer")
			}
			u, err := url.Parse(origin)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host != r.Host {
				http.Error(w, "Request must come from the teacher page", http.StatusForbidden)
				return
			}
		}
		m.ServeHTTP(w, r)
	})
}

func (a *app) studentHandler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /l/{id}", a.studentLesson)
	m.HandleFunc("GET /l/{id}/download", a.download)
	m.HandleFunc("GET /l/{id}/qr.png", a.qr)
	m.Handle("GET /static/", http.FileServer(http.FS(assets)))
	return m
}

// combinedHandler serves teacher and student routes from one server, for
// deployments that expose a single port (Vercel sets PORT).
func (a *app) combinedHandler() http.Handler {
	teacher, student := a.teacherHandler(), a.studentHandler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/l/") {
			student.ServeHTTP(w, r)
			return
		}
		teacher.ServeHTTP(w, r)
	})
}

func render(w http.ResponseWriter, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := pages.ExecuteTemplate(w, name, data); err != nil {
		log.Print(err)
	}
}

func validTitle(s string) bool { return s != "" && len([]rune(s)) <= 200 }

func (a *app) dashboard(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if len([]rune(q)) > 200 {
		http.Error(w, "Search is too long", 400)
		return
	}
	query := "SELECT id,title,filename,created,size_bytes,revoked FROM lessons"
	var args []any
	if q != "" {
		query += ` WHERE title LIKE ? ESCAPE '\'`
		escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q)
		args = append(args, "%"+escaped+"%")
	}
	query += " ORDER BY created DESC"
	rows, err := a.db.Query(query, args...)
	if err != nil {
		http.Error(w, "Database unavailable", 500)
		return
	}
	defer rows.Close()
	var list []lesson
	for rows.Next() {
		var l lesson
		if err := rows.Scan(&l.ID, &l.Title, &l.Filename, &l.Created, &l.SizeBytes, &l.Revoked); err != nil {
			http.Error(w, "Database unavailable", 500)
			return
		}
		list = append(list, l)
	}
	if err := rows.Err(); err != nil {
		http.Error(w, "Database unavailable", 500)
		return
	}
	displayIP, displayPort := a.lanIP, strconv.Itoa(a.studentPort)
	if a.publicHost {
		displayIP, displayPort = r.Host, ""
	}
	render(w, "dashboard.html", struct {
		Lessons   []lesson
		IP, Query string
		Port      string
		MaxMB     int64
		Public    bool
	}{list, displayIP, q, displayPort, a.maxUpload / (1024 * 1024), a.publicHost})
}

func validatePDF(f io.ReadSeeker, size int64) error {
	if size < 14 {
		return errors.New("PDF is too small")
	}
	head := make([]byte, 8)
	if _, err := io.ReadFull(f, head); err != nil || !bytes.HasPrefix(head, []byte("%PDF-")) || head[5] < '1' || head[5] > '2' || head[6] != '.' || head[7] < '0' || head[7] > '9' {
		return errors.New("file does not have a PDF header")
	}
	start := size - 1024
	if start < 0 {
		start = 0
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return err
	}
	tail, err := io.ReadAll(io.LimitReader(f, 1024))
	if err != nil {
		return err
	}
	if !bytes.Contains(tail, []byte("%%EOF")) {
		return errors.New("PDF end marker is missing")
	}
	_, err = f.Seek(0, io.SeekStart)
	return err
}

func (a *app) upload(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, a.maxUpload+1024*1024)
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		http.Error(w, "Upload is too large or invalid", http.StatusRequestEntityTooLarge)
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	title := strings.TrimSpace(r.FormValue("title"))
	if !validTitle(title) {
		http.Error(w, "Enter a lesson title (up to 200 characters)", 400)
		return
	}
	f, h, err := r.FormFile("pdf")
	if err != nil {
		http.Error(w, "Choose a PDF file", 400)
		return
	}
	defer f.Close()
	if h.Size <= 0 || h.Size > a.maxUpload {
		http.Error(w, "PDF is empty or exceeds upload limit", http.StatusRequestEntityTooLarge)
		return
	}
	if !strings.EqualFold(filepath.Ext(h.Filename), ".pdf") {
		http.Error(w, "Choose a .pdf file", 400)
		return
	}
	if err := validatePDF(f, h.Size); err != nil {
		http.Error(w, "File is not a valid PDF: "+err.Error(), 400)
		return
	}
	id, err := randomHex(24)
	if err != nil {
		http.Error(w, "Cannot create lesson", 500)
		return
	}
	filename, err := randomHex(24)
	if err != nil {
		http.Error(w, "Cannot create lesson", 500)
		return
	}
	filename += ".pdf"
	path := filepath.Join(a.dataDir, "pdfs", filename)
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		http.Error(w, "Cannot save PDF", 500)
		return
	}
	n, copyErr := io.Copy(out, io.LimitReader(f, a.maxUpload+1))
	closeErr := out.Close()
	if copyErr != nil || closeErr != nil || n > a.maxUpload {
		os.Remove(path)
		http.Error(w, "PDF exceeds upload limit or could not be saved", http.StatusRequestEntityTooLarge)
		return
	}
	_, err = a.db.Exec("INSERT INTO lessons(id,title,filename,created,size_bytes) VALUES(?,?,?,?,?)", id, title, filename, time.Now().Format(time.RFC3339), n)
	if err != nil {
		os.Remove(path)
		http.Error(w, "Cannot save lesson", 500)
		return
	}
	http.Redirect(w, r, "/lesson/"+id, http.StatusSeeOther)
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func (a *app) getLesson(id string) (lesson, error) {
	var l lesson
	err := a.db.QueryRow("SELECT id,title,filename,created,size_bytes,revoked FROM lessons WHERE id=?", id).Scan(&l.ID, &l.Title, &l.Filename, &l.Created, &l.SizeBytes, &l.Revoked)
	return l, err
}

func (a *app) teacherLesson(w http.ResponseWriter, r *http.Request) {
	l, err := a.getLesson(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	displayIP := a.lanIP
	if a.publicHost {
		displayIP = r.Host
	}
	render(w, "share.html", struct {
		Lesson  lesson
		URL, IP string
		Public  bool
	}{l, a.shareURL(r, l.ID), displayIP, a.publicHost})
}

func (a *app) editLesson(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form", 400)
		return
	}
	title := strings.TrimSpace(r.FormValue("title"))
	if !validTitle(title) {
		http.Error(w, "Enter a lesson title (up to 200 characters)", 400)
		return
	}
	id := r.PathValue("id")
	result, err := a.db.Exec("UPDATE lessons SET title=? WHERE id=?", title, id)
	if err != nil {
		http.Error(w, "Cannot update lesson", 500)
		return
	}
	n, _ := result.RowsAffected()
	if n == 0 {
		http.NotFound(w, r)
		return
	}
	http.Redirect(w, r, "/lesson/"+id, http.StatusSeeOther)
}

func (a *app) revokeLesson(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	result, err := a.db.Exec("UPDATE lessons SET revoked=CASE revoked WHEN 0 THEN 1 ELSE 0 END WHERE id=?", id)
	if err != nil {
		http.Error(w, "Cannot change sharing", 500)
		return
	}
	n, _ := result.RowsAffected()
	if n == 0 {
		http.NotFound(w, r)
		return
	}
	http.Redirect(w, r, "/lesson/"+id, http.StatusSeeOther)
}

func (a *app) deleteLesson(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	l, err := a.getLesson(id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	path := filepath.Join(a.dataDir, "pdfs", l.Filename)
	trash := path + ".deleting"
	if err := os.Rename(path, trash); err != nil && !os.IsNotExist(err) {
		http.Error(w, "Cannot remove PDF", 500)
		return
	}
	result, err := a.db.Exec("DELETE FROM lessons WHERE id=?", id)
	if err != nil {
		os.Rename(trash, path)
		http.Error(w, "Cannot delete lesson", 500)
		return
	}
	n, _ := result.RowsAffected()
	if n == 0 {
		os.Rename(trash, path)
		http.NotFound(w, r)
		return
	}
	if err := os.Remove(trash); err != nil && !os.IsNotExist(err) {
		log.Printf("remove deleted PDF: %v", err)
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *app) publicLesson(w http.ResponseWriter, r *http.Request) (lesson, bool) {
	l, err := a.getLesson(r.PathValue("id"))
	if err != nil || l.Revoked {
		http.NotFound(w, r)
		return lesson{}, false
	}
	return l, true
}

func (a *app) studentLesson(w http.ResponseWriter, r *http.Request) {
	l, ok := a.publicLesson(w, r)
	if !ok {
		return
	}
	if _, err := os.Stat(filepath.Join(a.dataDir, "pdfs", l.Filename)); err != nil {
		http.Error(w, "Lesson PDF is unavailable", 404)
		return
	}
	render(w, "student.html", l)
}

func safeDownloadName(title string) string {
	var b strings.Builder
	for _, r := range title {
		if b.Len() >= 100 {
			break
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == ' ' || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteRune('-')
		}
	}
	name := strings.Trim(b.String(), " -_.")
	if name == "" {
		name = "lesson"
	}
	return name + ".pdf"
}

func (a *app) download(w http.ResponseWriter, r *http.Request) {
	l, ok := a.publicLesson(w, r)
	if !ok {
		return
	}
	f, err := os.Open(filepath.Join(a.dataDir, "pdfs", l.Filename))
	if err != nil {
		http.Error(w, "Lesson PDF is unavailable", 404)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		http.Error(w, "Lesson PDF is unavailable", 404)
		return
	}
	name := safeDownloadName(l.Title)
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, name, st.ModTime(), f)
}

func (a *app) qr(w http.ResponseWriter, r *http.Request) {
	l, ok := a.publicLesson(w, r)
	if !ok {
		return
	}
	png, err := qrcode.Encode(a.shareURL(r, l.ID), qrcode.Medium, 256)
	if err != nil {
		http.Error(w, "QR unavailable", 500)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Write(png)
}
