package api

import (
	"cmp"
	"errors"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"strings"

	"fieldline/internal/store"
)

const svgType = "image/svg+xml"

// uploadFile streams one multipart file to disk. The permission and storage
// checks run before any bytes are read; the type comes from the content, not
// the client.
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
				return store.ReadError(err)
			}
			if part.FormName() != "file" || part.FileName() == "" {
				continue
			}
			if a != nil {
				s.discard(a)
				return &store.Error{Status: 400, Msg: "Only one file can be uploaded at a time"}
			}
			if a, err = s.Store.SaveFile(part, part.FileName(), s.FilesMaxBytes); err != nil {
				return err
			}
		}
		if a == nil {
			return &store.Error{Status: 400, Msg: "No file uploaded"}
		}
		a.ProjectID, a.ParentType, a.ParentID = projectID, parentType, parentID
		if err := s.Store.AddAttachment(r.Context(), u.ID, a, ""); err != nil {
			s.discard(a)
			return err
		}
		return writeJSON(w, 201, a)
	}
}

// drained reads what is left of an upload before the answer goes out. A
// refusal (signed out, storage full, too large) comes before the whole body
// is read; net/http would then close the connection, the browser would see a
// dropped connection instead of the answer, and the app would retry it.
// ponytail: draining stops at 2 x FILES_MAX_BYTES + 2 MB, so a far larger file still ends in a reset.
func (s *server) drained(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h(drainFirst{w, io.LimitReader(r.Body, 2*s.FilesMaxBytes+2<<20)}, r)
	}
}

type drainFirst struct {
	http.ResponseWriter
	rest io.Reader
}

func (d drainFirst) WriteHeader(status int) {
	io.Copy(io.Discard, d.rest)
	d.ResponseWriter.WriteHeader(status)
}

func (s *server) discard(a *store.Attachment) {
	if a != nil {
		os.Remove(s.Store.FilePath(a.ID))
	}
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

func (s *server) restoreFile(w http.ResponseWriter, r *http.Request, u *store.User) error {
	return remove(w, r, u, s.Store.RestoreAttachment)
}

// --- the single-page app ----------------------------------------------------------

const appCSP = "default-src 'self'; img-src 'self' data: blob:; style-src 'self' 'unsafe-inline'; frame-src 'self'; " +
	"object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

// spa serves the built frontend under /projects/. Hashed assets are cached
// forever. Everything else (index.html, the service worker, the manifest,
// icons) is revalidated on every load, so a new build reaches people at once.
// Paths without a file get index.html so client routes reload.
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
			cache := "no-cache"
			if strings.HasPrefix(name, "assets/") {
				cache = "public, max-age=31536000, immutable"
			}
			w.Header().Set("Cache-Control", cache)
			// Set here, not left to the mime table: Go's has no .webmanifest, and
			// on Windows the registry can change .js, which a service worker can't have.
			switch path.Ext(name) {
			case ".js":
				w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
			case ".webmanifest":
				w.Header().Set("Content-Type", "application/manifest+json")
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
