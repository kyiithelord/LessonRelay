package main

import (
 "bytes"
 "fmt"
 "io"
 "mime/multipart"
 "net/http"
 "net/http/httptest"
 "strings"
 "testing"
)

func setup(t *testing.T, max int64) *app {t.Helper();a,err:=newApp(t.TempDir(),"192.168.1.42",8081,max);if err!=nil{t.Fatal(err)};t.Cleanup(func(){a.db.Close()});return a}
func uploadRequest(t *testing.T,title,filename string,pdf []byte)*http.Request{t.Helper();var body bytes.Buffer;w:=multipart.NewWriter(&body);if err:=w.WriteField("title",title);err!=nil{t.Fatal(err)};f,err:=w.CreateFormFile("pdf",filename);if err!=nil{t.Fatal(err)};if _,err:=f.Write(pdf);err!=nil{t.Fatal(err)};w.Close();r:=httptest.NewRequest("POST","/upload",&body);r.Header.Set("Content-Type",w.FormDataContentType());return r}
func TestUploadAndDownload(t *testing.T){a:=setup(t,1024);pdf:=[]byte("%PDF-1.4\n1 0 obj<</Type/Catalog>>endobj\n%%EOF\n");w:=httptest.NewRecorder();a.teacherHandler().ServeHTTP(w,uploadRequest(t,"Fractions","notes.pdf",pdf));if w.Code!=http.StatusSeeOther{t.Fatalf("upload: %d %s",w.Code,w.Body.String())};path:=w.Header().Get("Location");id:=strings.TrimPrefix(path,"/lesson/");if len(id)!=48{t.Fatalf("share ID: %q",id)}
 for _,tc:=range []struct{handler http.Handler; path string; code int}{{a.teacherHandler(),path,200},{a.studentHandler(),"/l/"+id,200},{a.studentHandler(),"/l/"+id+"/download",200},{a.studentHandler(),"/l/"+id+"/qr.png",200}}{x:=httptest.NewRecorder();tc.handler.ServeHTTP(x,httptest.NewRequest("GET",tc.path,nil));if x.Code!=tc.code{t.Errorf("%s: %d %s",tc.path,x.Code,x.Body.String())};if strings.HasSuffix(tc.path,"/download")&&!bytes.Equal(x.Body.Bytes(),pdf){t.Error("download bytes differ")};if strings.HasSuffix(tc.path,"/qr.png")&&!bytes.HasPrefix(x.Body.Bytes(),[]byte("\x89PNG")){t.Error("QR is not PNG")}}
 a.db.Close();reopened,err:=newApp(a.dataDir,a.lanIP,a.studentPort,a.maxUpload);if err!=nil{t.Fatal(err)};defer reopened.db.Close();x:=httptest.NewRecorder();reopened.studentHandler().ServeHTTP(x,httptest.NewRequest("GET","/l/"+id+"/download",nil));if x.Code!=200{t.Fatalf("restart download: %d",x.Code)}
}
func TestInvalidAndOversized(t *testing.T){a:=setup(t,64);for _,tc:=range []struct{name string; data []byte; code int}{{"invalid",[]byte("not a pdf"),400},{"oversized",append([]byte("%PDF-"),bytes.Repeat([]byte("a"),100)...),413}}{t.Run(tc.name,func(t *testing.T){w:=httptest.NewRecorder();a.teacherHandler().ServeHTTP(w,uploadRequest(t,"Test","file.pdf",tc.data));if w.Code!=tc.code{t.Fatalf("got %d: %s",w.Code,w.Body.String())}})}}
func TestUnknownAndRouteSeparation(t *testing.T){a:=setup(t,1024);for _,tc:=range []struct{h http.Handler; path string; method string}{{a.studentHandler(),"/l/missing","GET"},{a.studentHandler(),"/l/missing/download","GET"},{a.teacherHandler(),"/l/missing","GET"},{a.studentHandler(),"/upload","POST"},{a.studentHandler(),"/lesson/missing","GET"}}{t.Run(fmt.Sprint(tc.method,tc.path),func(t *testing.T){w:=httptest.NewRecorder();tc.h.ServeHTTP(w,httptest.NewRequest(tc.method,tc.path,io.NopCloser(strings.NewReader(""))));if w.Code!=404{t.Fatalf("got %d",w.Code)}})}}
func TestRejectLoopbackIP(t *testing.T){for _,ip:=range []string{"127.0.0.1","0.0.0.0","::1","bad"}{if validateLANIP(ip)==nil{t.Errorf("accepted %s",ip)}}}
