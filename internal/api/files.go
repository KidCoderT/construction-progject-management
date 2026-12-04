package api

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode"

	"fieldline/internal/db"
	"fieldline/internal/store"
)

const svgType = "image/svg+xml"

// uploadFile streams one multipart file to disk. The permission check runs
// before any bytes are read; the type comes from the content, not the client.
func (s *server) uploadFile(parentType string) userHandler {
	return func(w http.ResponseWriter, r *http.Request, u *store.User) error {
		parentID, err := pathID(r, "id")
		if err != nil {
			return err
		}
		projectID, err := s.Store.UploadTarget(r.Context(), u.ID, parentType, parentID)
		if err != nil {
			return err
		}
		r.Body = http.MaxBytesReader(w, r.Body, s.FilesMaxBytes+1<<20) // file plus form overhead
		parts, err := r.MultipartReader()
		if err != nil {
			return &store.Error{Status: 400, Msg: "Upload the file as multipart/form-data"}
		}
		var a *store.Attachment
		for {
			part, err := parts.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				s.discard(a)
				return uploadErr(err)
			}
			if part.FormName() != "file" || part.FileName() == "" {
				continue
			}
			if a != nil {
				s.discard(a)
				return &store.Error{Status: 400, Msg: "Only one file can be uploaded at a time"}
			}
			if a, err = s.saveUpload(part); err != nil {
				return err
			}
		}
		if a == nil {
			return &store.Error{Status: 400, Msg: "No file uploaded"}
		}
		a.ProjectID, a.ParentType, a.ParentID = projectID, parentType, parentID
		if err := s.Store.AddAttachment(r.Context(), u.ID, a); err != nil {
			s.discard(a)
			return err
		}
		return writeJSON(w, 201, a)
	}
}

func (s *server) saveUpload(p *multipart.Part) (*store.Attachment, error) {
	head := make([]byte, 512)
	n, err := io.ReadFull(p, head)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return nil, uploadErr(err)
	}
	head = head[:n]
	mimeType, ok := detectType(head)
	if !ok {
		return nil, &store.Error{Status: 400, Msg: "Only images and PDF files can be uploaded"}
	}
	a := &store.Attachment{ID: db.NewID(), OriginalName: cleanName(p.FileName()), MimeType: mimeType}
	f, err := os.Create(s.Store.FilePath(a.ID))
	if err != nil {
		return nil, err
	}
	a.SizeBytes, err = io.Copy(f, io.LimitReader(io.MultiReader(bytes.NewReader(head), p), s.FilesMaxBytes+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	switch {
	case err != nil:
		s.discard(a)
		return nil, uploadErr(err)
	case a.SizeBytes > s.FilesMaxBytes:
		s.discard(a)
		return nil, &store.Error{Status: 413, Msg: fmt.Sprintf("File is too large (max %s)", humanBytes(s.FilesMaxBytes))}
	}
	return a, nil
}

func (s *server) discard(a *store.Attachment) {
	if a != nil {
		os.Remove(s.Store.FilePath(a.ID))
	}
}

func uploadErr(err error) error {
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		return &store.Error{Status: 413, Msg: "File is too large"}
	}
	return &store.Error{Status: 400, Msg: "The upload was interrupted or malformed"}
}

// detectType sniffs the first bytes. SVG has no binary signature, so it is
// recognised by its root element.
func detectType(head []byte) (string, bool) {
	switch t := http.DetectContentType(head); t {
	case "image/jpeg", "image/png", "image/gif", "image/webp", "application/pdf":
		return t, true
	default:
		if (strings.HasPrefix(t, "text/xml") || strings.HasPrefix(t, "text/plain")) && bytes.Contains(bytes.ToLower(head), []byte("<svg")) {
			return svgType, true
		}
		return "", false
	}
}

func cleanName(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '"' || r == '\\' {
			return -1
		}
		return r
	}, filepath.Base(strings.ReplaceAll(name, "\\", "/")))
	if runes := []rune(strings.TrimSpace(name)); len(runes) > 200 {
		name = string(runes[:200])
	}
	if name = strings.TrimSpace(name); name == "" || name == "." || name == "/" {
		return "file"
	}
	return name
}

func humanBytes(n int64) string {
	if n >= 1<<20 {
		return fmt.Sprintf("%d MB", n>>20)
	}
	return fmt.Sprintf("%d KB", max(1, n>>10))
}

func (s *server) downloadFile(w http.ResponseWriter, r *http.Request, u *store.User) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	a, err := s.Store.Attachment(r.Context(), u.ID, id)
	if err != nil {
		return err
	}
	f, err := os.Open(s.Store.FilePath(a.ID))
	if errors.Is(err, fs.ErrNotExist) {
		return &store.Error{Status: 404, Msg: "File is missing from storage"}
	}
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	// Images (except SVG) and PDFs open in the browser; everything else downloads.
	// SVG can carry script, so it always downloads and is sandboxed if opened.
	// <img> tags still render it.
	svg := a.MimeType == svgType
	inline := (strings.HasPrefix(a.MimeType, "image/") && !svg) || a.MimeType == "application/pdf"
	if d := r.URL.Query().Get("download"); d == "1" || d == "true" {
		inline = false
	}
	disposition := "attachment"
	if inline {
		disposition = "inline"
	}
	h := w.Header()
	h.Set("Content-Type", a.MimeType)
	h.Set("Content-Disposition", cmp.Or(mime.FormatMediaType(disposition, map[string]string{"filename": a.OriginalName}), disposition))
	h.Set("Cache-Control", "private, max-age=3600")
	if svg {
		h.Set("Content-Security-Policy", "sandbox; default-src 'none'; style-src 'unsafe-inline'")
	}
	http.ServeContent(w, r, "", info.ModTime(), f)
	return nil
}

func (s *server) deleteFile(w http.ResponseWriter, r *http.Request, u *store.User) error {
	return remove(w, r, u, s.Store.DeleteAttachment)
}

// --- the single-page app ----------------------------------------------------------

const appCSP = "default-src 'self'; img-src 'self' data: blob:; style-src 'self' 'unsafe-inline'; frame-src 'self'; " +
	"object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

// spa serves the built frontend under /projects/. Hashed assets are cached
// forever; every other path gets index.html so client routes reload.
func (s *server) spa() http.Handler {
	files := http.FileServerFS(s.Web)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/projects/")
		if info, err := fs.Stat(s.Web, name); name != "" && name != "index.html" && err == nil && !info.IsDir() {
			if strings.HasPrefix(name, "assets/") {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			}
			r2 := r.Clone(r.Context())
			r2.URL.Path = "/" + name
			files.ServeHTTP(w, r2)
			return
		}
		if name != "index.html" && path.Ext(name) != "" { // a missing asset must not come back as HTML with a 200
			http.NotFound(w, r)
			return
		}
		index, err := fs.ReadFile(s.Web, "index.html")
		if err != nil {
			http.Error(w, "Frontend not built. Run: npm run build", http.StatusServiceUnavailable)
			return
		}
		h := w.Header()
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Cache-Control", "no-cache")
		h.Set("Content-Security-Policy", appCSP)
		w.Write(index)
	})
}
