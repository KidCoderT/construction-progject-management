package api_test

import (
	"bufio"
	"bytes"
	"fmt"
	"mime/multipart"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"fieldline/internal/api"
	"fieldline/internal/store"
)

// The installable app: the service worker and the manifest need their own
// content types, and nothing without a hash in its name may be cached for long,
// or a new version would not reach people.
func TestStaticFiles(t *testing.T) {
	web := fstest.MapFS{
		"index.html":           {Data: []byte("<!doctype html>")},
		"sw.js":                {Data: []byte("self.addEventListener('fetch', () => {});")},
		"manifest.webmanifest": {Data: []byte(`{"name":"Fieldline"}`)},
		"icon-192.png":         {Data: []byte("\x89PNG\r\n\x1a\n")},
		"assets/index-abc.js":  {Data: []byte("console.log(1)")},
	}
	handler := api.New(api.Options{Origin: "http://example.test", Web: web})
	for _, c := range []struct{ path, contentType, cache string }{
		{"/projects/", "text/html; charset=utf-8", "no-cache"},
		{"/projects/tasks/1", "text/html; charset=utf-8", "no-cache"},
		{"/projects/sw.js", "text/javascript; charset=utf-8", "no-cache"},
		{"/projects/manifest.webmanifest", "application/manifest+json", "no-cache"},
		{"/projects/icon-192.png", "image/png", "no-cache"},
		{"/projects/assets/index-abc.js", "text/javascript; charset=utf-8", "public, max-age=31536000, immutable"},
	} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("GET", c.path, nil))
		check(t, w.Code == 200, "%s: status %d", c.path, w.Code)
		check(t, w.Header().Get("Content-Type") == c.contentType, "%s: Content-Type %q", c.path, w.Header().Get("Content-Type"))
		check(t, w.Header().Get("Cache-Control") == c.cache, "%s: Cache-Control %q", c.path, w.Header().Get("Cache-Control"))
	}
}

// rawUpload sends an upload of n bytes the way a browser does: the whole body
// first, then it reads the answer. A server that closes the connection early
// makes this fail the way a browser reports a dropped connection.
func (h *harness) rawUpload(path, cookie string, n int) (string, error) {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, _ := form.CreateFormFile("file", "big.png")
	part.Write(pngOf(n))
	form.Close()
	host := strings.TrimPrefix(h.origin, "http://")
	conn, err := net.Dial("tcp", host)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	fmt.Fprintf(conn, "POST /projects/api%s HTTP/1.1\r\nHost: %s\r\nOrigin: %s\r\nCookie: %s\r\nContent-Type: %s\r\nContent-Length: %d\r\n\r\n",
		path, host, h.origin, cookie, form.FormDataContentType(), body.Len())
	// Past the 1 MB the server reads before refusing a file that is too large,
	// then the rest a moment later, as on a slow link: by then a server
	// that answered early has closed the connection.
	half := 1300000
	if _, err := conn.Write(body.Bytes()[:half]); err != nil {
		return "", err
	}
	time.Sleep(300 * time.Millisecond)
	if _, err := conn.Write(body.Bytes()[half:]); err != nil {
		return "", err
	}
	status, err := bufio.NewReader(conn).ReadString('\n')
	return strings.TrimSpace(status), err
}

// A refused upload is answered, not cut off: the app retries only dropped
// connections, so a refusal that looked like one would be retried.
func TestRefusedUploadIsAnswered(t *testing.T) {
	h := newHarness(t) // files are capped at 2048 bytes
	owner := h.newPerson(store.Member)
	h.workspace(owner.Email, "Upload Co", 1, 100)
	p := h.project(owner, "Depot", nil)
	m := str(h.expect(201, "POST", "/milestones", J{"projectId": p, "name": "Frame", "due": "2026-06-01"}, owner.cookie).body, "id")
	task := str(h.expect(201, "POST", "/tasks", J{"projectId": p, "milestoneId": m, "name": "Walls", "due": "2026-05-01"}, owner.cookie).body, "id")
	path := "/tasks/" + task + "/files"
	const big = 2500000

	status, err := h.rawUpload(path, owner.cookie, big)
	check(t, err == nil && strings.Contains(status, " 413 "), "too large: %q %v", status, err)
	h.expect(201, "POST", "/tasks/"+task+"/notes", J{"body": "still connected"}, owner.cookie)

	h.upload(path, "fill.png", pngOf(100), owner.cookie) // the 100 bytes of storage are used
	status, err = h.rawUpload(path, owner.cookie, big)
	check(t, err == nil && strings.Contains(status, " 402 "), "storage full: %q %v", status, err)

	status, err = h.rawUpload(path, "", big)
	check(t, err == nil && strings.Contains(status, " 401 "), "signed out: %q %v", status, err)
}
