package main

import (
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
 "net"
 "net/http"
 "net/url"
 "os"
 "path/filepath"
 "strconv"
 "strings"
 "time"

 qrcode "github.com/skip2/go-qrcode"
 _ "modernc.org/sqlite"
)

//go:embed templates/*.html static/*
var assets embed.FS

var pages = template.Must(template.ParseFS(assets, "templates/*.html"))

type lesson struct { ID, Title, Filename string; Created string }
type app struct { db *sql.DB; dataDir, lanIP string; studentPort int; maxUpload int64 }

func main() {
 teacherPort := flag.Int("teacher-port", 8080, "localhost teacher port")
 studentPort := flag.Int("student-port", 8081, "LAN student port")
 dataDir := flag.String("data-dir", "./data", "local data directory")
 lanIP := flag.String("lan-ip", "", "reachable LAN IPv4 address override")
 maxMB := flag.Int64("max-mb", 25, "maximum PDF size in MiB")
 flag.Parse()
 if *teacherPort < 1 || *teacherPort > 65535 || *studentPort < 1 || *studentPort > 65535 || *maxMB < 1 { log.Fatal("invalid port or upload size") }
 ip := *lanIP
 if ip == "" { var err error; ip, err = detectLANIP(); if err != nil { log.Fatalf("LAN IP: %v; set -lan-ip", err) } }
 if err := validateLANIP(ip); err != nil { log.Fatal(err) }
 a, err := newApp(*dataDir, ip, *studentPort, *maxMB*1024*1024)
 if err != nil { log.Fatal(err) }
 defer a.db.Close()
 teacher := &http.Server{Addr: net.JoinHostPort("127.0.0.1", strconv.Itoa(*teacherPort)), Handler: a.teacherHandler(), ReadHeaderTimeout: 10*time.Second}
 student := &http.Server{Addr: net.JoinHostPort("0.0.0.0", strconv.Itoa(*studentPort)), Handler: a.studentHandler(), ReadHeaderTimeout: 10*time.Second}
 errorsCh := make(chan error, 2)
 go func(){ errorsCh <- teacher.ListenAndServe() }()
 go func(){ errorsCh <- student.ListenAndServe() }()
 log.Printf("Teacher: http://localhost:%d/", *teacherPort)
 log.Printf("Student share address: http://%s:%d/", ip, *studentPort)
 log.Fatal(<-errorsCh)
}

func newApp(dir, ip string, port int, max int64) (*app,error) {
 if err:=os.MkdirAll(filepath.Join(dir,"pdfs"),0700); err!=nil{return nil,err}
 db,err:=sql.Open("sqlite",filepath.Join(dir,"lessons.db")); if err!=nil{return nil,err}
 db.SetMaxOpenConns(1)
 if _,err=db.Exec(`CREATE TABLE IF NOT EXISTS lessons (id TEXT PRIMARY KEY, title TEXT NOT NULL, filename TEXT NOT NULL, created TEXT NOT NULL)`);err!=nil {db.Close();return nil,err}
 return &app{db:db,dataDir:dir,lanIP:ip,studentPort:port,maxUpload:max},nil
}
func validateLANIP(s string) error { ip:=net.ParseIP(s); if ip==nil || ip.To4()==nil || ip.IsLoopback() || ip.IsUnspecified() || ip.IsMulticast() {return fmt.Errorf("LAN IP must be a reachable, non-loopback IPv4 address: %q",s)};return nil }
func detectLANIP()(string,error){
 ifaces,err:=net.Interfaces();if err!=nil{return "",err}
 for _,iface:=range ifaces {if iface.Flags&net.FlagUp==0 || iface.Flags&net.FlagLoopback!=0 {continue}; addrs,_:=iface.Addrs();for _,addr:=range addrs {var ip net.IP;switch x:=addr.(type){case *net.IPNet:ip=x.IP;case *net.IPAddr:ip=x.IP};if ip!=nil && ip.To4()!=nil && !ip.IsLinkLocalUnicast() && !ip.IsLoopback(){return ip.String(),nil}}}
 return "",errors.New("no active LAN IPv4 address found")
}
func (a *app) shareURL(id string) string {return "http://"+net.JoinHostPort(a.lanIP,strconv.Itoa(a.studentPort))+"/l/"+url.PathEscape(id)}
func (a *app) teacherHandler() http.Handler {m:=http.NewServeMux();m.HandleFunc("GET /{$}",a.dashboard);m.HandleFunc("POST /upload",a.upload);m.HandleFunc("GET /lesson/{id}",a.teacherLesson);m.Handle("GET /static/",http.FileServer(http.FS(assets)));return m}
func (a *app) studentHandler() http.Handler {m:=http.NewServeMux();m.HandleFunc("GET /l/{id}",a.studentLesson);m.HandleFunc("GET /l/{id}/download",a.download);m.HandleFunc("GET /l/{id}/qr.png",a.qr);m.Handle("GET /static/",http.FileServer(http.FS(assets)));return m}
func render(w http.ResponseWriter,name string,data any){w.Header().Set("Content-Type","text/html; charset=utf-8");if err:=pages.ExecuteTemplate(w,name,data);err!=nil{log.Print(err)}}
func (a *app) dashboard(w http.ResponseWriter,r *http.Request){rows,err:=a.db.Query("SELECT id,title,created FROM lessons ORDER BY created DESC");if err!=nil{http.Error(w,"Database unavailable",500);return};defer rows.Close();type item struct {ID,Title,Created string};var list []item;for rows.Next(){var x item;if err:=rows.Scan(&x.ID,&x.Title,&x.Created);err!=nil{http.Error(w,"Database unavailable",500);return};list=append(list,x)};render(w,"dashboard.html",struct{Lessons []item; IP string; Port int; MaxMB int64}{list,a.lanIP,a.studentPort,a.maxUpload/(1024*1024)})}
func (a *app) upload(w http.ResponseWriter,r *http.Request){
 r.Body=http.MaxBytesReader(w,r.Body,a.maxUpload+1024*1024)
 if err:=r.ParseMultipartForm(1<<20);err!=nil{http.Error(w,"Upload is too large or invalid",http.StatusRequestEntityTooLarge);return}
 title:=strings.TrimSpace(r.FormValue("title"));if title=="" || len(title)>200 {http.Error(w,"Enter a lesson title (up to 200 characters)",400);return}
 f,h,err:=r.FormFile("pdf");if err!=nil{http.Error(w,"Choose a PDF file",400);return};defer f.Close()
 if h.Size<=0 || h.Size>a.maxUpload {http.Error(w,"PDF is empty or exceeds upload limit",http.StatusRequestEntityTooLarge);return}
 head:=make([]byte,5);if _,err:=io.ReadFull(f,head);err!=nil || string(head)!="%PDF-" {http.Error(w,"File is not a PDF",400);return}
 if _,err:=f.Seek(0,io.SeekStart);err!=nil{http.Error(w,"Cannot read PDF",400);return}
 id,err:=randomHex(24);if err!=nil{http.Error(w,"Cannot create lesson",500);return};filename,err:=randomHex(24);if err!=nil{http.Error(w,"Cannot create lesson",500);return};filename+=".pdf"
 path:=filepath.Join(a.dataDir,"pdfs",filename);out,err:=os.OpenFile(path,os.O_WRONLY|os.O_CREATE|os.O_EXCL,0600);if err!=nil{http.Error(w,"Cannot save PDF",500);return}
 n,copyErr:=io.Copy(out,io.LimitReader(f,a.maxUpload+1));closeErr:=out.Close();if copyErr!=nil || closeErr!=nil || n>a.maxUpload {os.Remove(path);http.Error(w,"PDF exceeds upload limit or could not be saved",http.StatusRequestEntityTooLarge);return}
 _,err=a.db.Exec("INSERT INTO lessons(id,title,filename,created) VALUES(?,?,?,?)",id,title,filename,time.Now().Format(time.RFC3339));if err!=nil{os.Remove(path);http.Error(w,"Cannot save lesson",500);return}
 http.Redirect(w,r,"/lesson/"+id,http.StatusSeeOther)
}
func randomHex(n int)(string,error){b:=make([]byte,n);if _,err:=rand.Read(b);err!=nil{return "",err};return hex.EncodeToString(b),nil}
func (a *app) getLesson(id string)(lesson,error){var l lesson;err:=a.db.QueryRow("SELECT id,title,filename,created FROM lessons WHERE id=?",id).Scan(&l.ID,&l.Title,&l.Filename,&l.Created);return l,err}
func (a *app) teacherLesson(w http.ResponseWriter,r *http.Request){l,err:=a.getLesson(r.PathValue("id"));if err!=nil{http.NotFound(w,r);return};render(w,"share.html",struct{Lesson lesson; URL string; IP string}{l,a.shareURL(l.ID),a.lanIP})}
func (a *app) studentLesson(w http.ResponseWriter,r *http.Request){l,err:=a.getLesson(r.PathValue("id"));if err!=nil{http.NotFound(w,r);return};if _,err:=os.Stat(filepath.Join(a.dataDir,"pdfs",l.Filename));err!=nil{http.Error(w,"Lesson PDF is unavailable",404);return};render(w,"student.html",l)}
func (a *app) download(w http.ResponseWriter,r *http.Request){l,err:=a.getLesson(r.PathValue("id"));if err!=nil{http.NotFound(w,r);return};f,err:=os.Open(filepath.Join(a.dataDir,"pdfs",l.Filename));if err!=nil{http.Error(w,"Lesson PDF is unavailable",404);return};defer f.Close();st,err:=f.Stat();if err!=nil{http.Error(w,"Lesson PDF is unavailable",404);return};w.Header().Set("Content-Type","application/pdf");w.Header().Set("Content-Disposition",`attachment; filename="lesson.pdf"`);w.Header().Set("X-Content-Type-Options","nosniff");http.ServeContent(w,r,"lesson.pdf",st.ModTime(),f)}
func (a *app) qr(w http.ResponseWriter,r *http.Request){l,err:=a.getLesson(r.PathValue("id"));if err!=nil{http.NotFound(w,r);return};png,err:=qrcode.Encode(a.shareURL(l.ID),qrcode.Medium,256);if err!=nil{http.Error(w,"QR unavailable",500);return};w.Header().Set("Content-Type","image/png");w.Write(png)}
